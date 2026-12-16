// Package auth 提供 HMAC 请求签名与恒定时间比较。
//
// 为什么不用单纯的 Bearer：token 会在每个请求的明文头里反复出现，
// 一旦某个中间层（反向代理日志、HF 的请求日志）记录了头，就等于泄露。
// 因此实际校验的是 HMAC(token, v2|ts|nonce|method|path|query|bodyhash)，
// token 本身从不离开两端内存。
//
// 为什么要带 nonce 与 query：v1 只签 ts|method|path|bodyhash，
// query 完全不参与校验，而 /v1/session 的 argv/cwd、/v1/fs/* 的路径全在 query 里——
// 任何能改写请求的中间层都能把一条合法签名改成任意命令；
// 同时时间戳窗口只限制签名年龄，同一份签名在 300s 内可以无限重放。
// v2 把规范化后的 query 和一次性 nonce 一起纳入签名，并在服务端记录用过的 nonce。
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// MaxSkew 允许的时钟偏差。
const MaxSkew = 300 * time.Second

// SigVersion 是当前签名格式版本。v1 只覆盖 ts|method|path|bodyhash，
// 无法防篡改 query，也无法防重放，已不再接受。
const SigVersion = "2"

// Header 名称集中定义，避免客户端/服务端拼写漂移。
const (
	HeaderAuth  = "Authorization"
	HeaderTs    = "X-Bridge-Ts"
	HeaderSig   = "X-Bridge-Sig"
	HeaderNonce = "X-Bridge-Nonce"
	HeaderVer   = "X-Bridge-V"
)

// Placement parameters are signed, unlike routing hints. Domain separation
// makes old executors reject these requests rather than ignore the binding.
const (
	QueryPlacementBackend = "placement_backend"
	QueryPlacementLease   = "placement_lease"
)

func PlacementPath(path string) string { return "placement:" + path }

// ErrNoToken / ErrSkew / ErrSig / ErrNoNonce 便于上层区分失败原因（不要回显给调用方）。
var (
	ErrNoToken = errors.New("auth: no token")
	ErrSkew    = errors.New("auth: timestamp out of window")
	ErrSig     = errors.New("auth: bad signature")
	ErrNoNonce = errors.New("auth: no nonce")
)

// NewNonce 生成一个 128 位随机 nonce（十六进制）。
func NewNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// CanonicalQuery 把 query 规范化成与键序/转义无关的形式。
// 客户端用 url.Values.Encode() 生成，服务端用同一函数再规范化一次，
// 这样反向代理重排参数或改写转义不会导致签名失配。
func CanonicalQuery(raw string) string {
	if raw == "" {
		return ""
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		// 解析不了的 query 原样参与签名：攻击者无法借此绕过校验。
		return raw
	}
	return v.Encode()
}

// BodyHash 返回 body 的 sha256 十六进制摘要。
func BodyHash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Sign 计算签名。query 会被规范化后纳入，nonce 必须是每条请求唯一的值。
func Sign(token, ts, nonce, method, path, query, bodyHash string) string {
	mac := hmac.New(sha256.New, []byte(token))
	for _, f := range []string{SigVersion, ts, nonce, method, path, CanonicalQuery(query), bodyHash} {
		mac.Write([]byte(f))
		mac.Write([]byte{'\n'})
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify 校验签名与时间窗。nonce 的唯一性由 ReplayCache 保证。
func Verify(token, ts, nonce, method, path, query, bodyHash, sig string, now time.Time) error {
	if token == "" {
		return ErrNoToken
	}
	if nonce == "" {
		return ErrNoNonce
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return ErrSkew
	}
	d := now.Sub(time.Unix(sec, 0))
	if d < 0 {
		d = -d
	}
	if d > MaxSkew {
		return ErrSkew
	}
	want := Sign(token, ts, nonce, method, path, query, bodyHash)
	if subtle.ConstantTimeCompare([]byte(want), []byte(sig)) != 1 {
		return ErrSig
	}
	return nil
}

// maxReplayEntries 是重放缓存的硬上界。
//
// 条目在 MaxSkew 后过期只是时间上界，不是空间上界：一个合法密钥持有者
// 可以在一秒内发几十万个不同 nonce，把 map 撑到窗口结束。超过上限时
// 先清扫过期项，仍满就拒绝新 nonce（fail-closed）——宁可短暂拒绝合法请求，
// 也不让一个缓存把执行端内存吃光。用 var 便于单测把阈值调小。
var maxReplayEntries = 200000

// ReplayCache 记录时间窗内用过的 nonce，拒绝同一签名的再次提交。
//
// 只缓存校验通过的 nonce：未认证的一方无法污染缓存。条目在 MaxSkew 后过期，
// 规模由窗口内的合法请求数和 maxReplayEntries 共同决定。
type ReplayCache struct {
	mu        sync.Mutex
	seen      map[string]time.Time
	lastSweep time.Time
}

// NewReplayCache 构造重放缓存。
func NewReplayCache() *ReplayCache {
	return &ReplayCache{seen: make(map[string]time.Time)}
}

// Accept 在窗口内首次见到 nonce 时返回 true 并记下它；重复出现返回 false。
func (c *ReplayCache) Accept(nonce string, now time.Time) bool {
	if nonce == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if exp, ok := c.seen[nonce]; ok && now.Before(exp) {
		return false
	}
	// 定期清扫过期条目，避免长时间运行时 map 只增不减；到达容量上限时
	// 不等周期也先扫一遍，扫完仍满则拒绝，绝不继续增长。
	if len(c.seen) >= maxReplayEntries || now.Sub(c.lastSweep) > MaxSkew {
		c.sweepLocked(now)
		if len(c.seen) >= maxReplayEntries {
			return false
		}
	}
	c.seen[nonce] = now.Add(MaxSkew)
	return true
}

// sweepLocked 删除已过期 nonce；调用方必须持有 c.mu。
func (c *ReplayCache) sweepLocked(now time.Time) {
	for k, exp := range c.seen {
		if !now.Before(exp) {
			delete(c.seen, k)
		}
	}
	c.lastSweep = now
}

// TokenEqual 恒定时间比较两个字符串，避免计时侧信道。
func TokenEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
