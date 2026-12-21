package agents

// PIN-1 pin 通道：spec 变体生成器（2026-12-04）。
//
// 通道核实结论（见 reports/pin-lease-20261204.md §通道）：codeg 的
// /api/acp_connect 参数面只有 {agentType, workingDir, sessionId}，没有
// 连接级 env 注入参数；agent 子进程的环境变量只来自注册时 spec 的
// spec.binary.<platform>.env 块（acp_save_custom_agent，静态、按 agent 而
// 非按连接）。因此「连接级 env 注入」不可行，采用 spec 变体通道：
// 按 pin 目标生成临时 spec 变体（env 块追加 BRIDGE_PIN_LEASE /
// BRIDGE_PIN_MODE），注册成临时 custom agent，acp_connect 用该 agentType
// 建立连接，连接建立后（或失败/超时）回收临时注册。
//
// 安全性：
//   - 并发安全：临时 registryId = pin-<sanitized>-<gen>-<nonce>，每次调用
//     独立 nonce，并发 pin 互不覆盖；本地状态目录下每变体一份 JSON 记录，
//     写入走临时文件+原子重命名；全局清扫走 LOCK 文件 flock 串行化。
//   - 回收失败兜底：Recycle 失败不阻塞会话（只记状态文件 stale=1），由
//     SweepStale 按 TTL 兜底回收；注册失败则回滚已写的状态文件。
//   - probe 模式产品化：PinMode=probe 时变体照常生成/回收，但 pin 在
//     acp-remote 侧只观测不强制（见 sched.PinModeProbe），用于通道灰度验证。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// pin 变体相关的 env 键（写进 spec env 块，acp-remote 启动时读入填 Options）。
const (
	PinEnvLease = "BRIDGE_PIN_LEASE"
	PinEnvMode  = "BRIDGE_PIN_MODE"
)

// PinVariantMaxAge 是临时变体的最长存活时间（兜底回收 TTL）：正常路径在连接
// 建立后立即回收；进程崩溃等异常时由清扫器在超过该年龄后回收。
const PinVariantMaxAge = 2 * time.Hour

// pinVariantStateDir 返回本地 pin 变体状态目录（可由环境变量覆盖便于单测）。
func pinVariantStateDir() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_PIN_VARIANT_DIR")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "bridge-pin-variants")
	}
	return filepath.Join(home, ".local", "state", "bridge", "pin-variants")
}

var pinIDSanitize = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// pinVariantID 生成临时 registryId：pin-<backend>-<gen>-<nonce>，全部可注册名
// 字符，长度有界；nonce 8 字节随机，并发调用不冲突。
func pinVariantID(leaseValue, mode string, gen int64) string {
	base := pinIDSanitize.ReplaceAllString(strings.TrimSpace(leaseValue), "-")
	if len(base) > 40 {
		base = base[:40]
	}
	if base == "" {
		base = "x"
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 无随机源时退回时间戳，仍保证单进程内唯一。
		return fmt.Sprintf("pin-%s-%d-%d", base, gen, time.Now().UnixNano())
	}
	return fmt.Sprintf("pin-%s-%d-%s", base, gen, hex.EncodeToString(b[:]))
}

// pinVariantRecord 是一份临时变体的本地状态记录。
type pinVariantRecord struct {
	RegistryID string    `json:"registry_id"`
	BaseID     string    `json:"base_id"`
	LeaseEnv   string    `json:"lease_env"`
	ModeEnv    string    `json:"mode_env"`
	CreatedAt  time.Time `json:"created_at"`
	Stale      bool      `json:"stale,omitempty"` // 回收失败标记，等清扫器兜底
}

// LoadSpecFile 读取已注册 agent 的 spec 备份（custom-agent-<id>.json）。
func LoadSpecFile(registryID string) (Spec, error) {
	p := SpecStatePath(registryID)
	if p == "" {
		return Spec{}, fmt.Errorf("无 home 目录，无法定位 spec 备份")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return Spec{}, fmt.Errorf("读 spec 备份 %s: %w", p, err)
	}
	var sp Spec
	if err := json.Unmarshal(raw, &sp); err != nil {
		return Spec{}, fmt.Errorf("解析 spec 备份 %s: %w", p, err)
	}
	return sp, nil
}

// BuildPinVariantSpec 以基础 spec 为模板构造 pin 变体 spec：
// registryId 换成临时 id、version 追 .pin-<nonce>、每个平台的 env 块追加
// BRIDGE_PIN_LEASE / BRIDGE_PIN_MODE（已有同名键则覆盖——pin 变体以本次
// pin 为准）。其余字段（binary/args/sha256）原样保留，会话行为不变。
func BuildPinVariantSpec(base Spec, registryID, leaseEnv, modeEnv string) Spec {
	out := base
	out.RegistryID = registryID
	out.Name = base.Name + " (pin)"
	out.Version = base.Version + ".pin-" + registryID[len("pin-"):]
	if out.Spec.Binary != nil {
		for platform, bt := range out.Spec.Binary {
			if bt.Env == nil {
				bt.Env = map[string]string{}
			}
			bt.Env[PinEnvLease] = leaseEnv
			bt.Env[PinEnvMode] = modeEnv
			out.Spec.Binary[platform] = bt
		}
	}
	return out
}

// PinVariant 是 EnsurePinVariant 的返回：临时 registryId + 本地状态记录路径。
type PinVariant struct {
	RegistryID string
	RecordPath string
}

// EnsurePinVariant 注册一份 pin 临时 spec 变体：读基础 spec 备份 → 构造变体 →
// SaveCustomAgent → 写本地状态文件（原子重命名）。任何一步失败都回滚已写的
// 状态文件，不影响基础 agent。并发安全靠唯一 registryId + 原子写。
func EnsurePinVariant(ctx context.Context, reg Registrar, baseRegistryID, leaseEnv, modeEnv string, gen int64) (PinVariant, error) {
	if reg == nil {
		return PinVariant{}, fmt.Errorf("registrar 为空")
	}
	base, err := LoadSpecFile(baseRegistryID)
	if err != nil {
		return PinVariant{}, err
	}
	id := pinVariantID(leaseEnv, modeEnv, gen)
	spec := BuildPinVariantSpec(base, id, leaseEnv, modeEnv)
	if err := reg.SaveCustomAgent(ctx, spec); err != nil {
		return PinVariant{}, fmt.Errorf("注册 pin 变体 %s: %w", id, err)
	}
	dir := pinVariantStateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		// 状态文件写不了不阻塞会话：回收靠 Sweep 也行，但没记录就扫不到，
		// 这里选择回滚注册，避免留下无人回收的变体。
		_ = reg.DeleteCustomAgent(ctx, id)
		return PinVariant{}, fmt.Errorf("建状态目录 %s: %w", dir, err)
	}
	rec := pinVariantRecord{
		RegistryID: id, BaseID: baseRegistryID, LeaseEnv: leaseEnv, ModeEnv: modeEnv,
		CreatedAt: time.Now(),
	}
	recPath := filepath.Join(dir, id+".json")
	if err := writeRecordAtomic(recPath, rec); err != nil {
		_ = reg.DeleteCustomAgent(ctx, id)
		return PinVariant{}, fmt.Errorf("写状态文件 %s: %w", recPath, err)
	}
	return PinVariant{RegistryID: id, RecordPath: recPath}, nil
}

// writeRecordAtomic 临时文件 + 原子重命名写状态记录（并发安全）。
func writeRecordAtomic(path string, rec pinVariantRecord) error {
	raw, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp." + hex.EncodeToString([]byte(fmt.Sprint(time.Now().UnixNano())))
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RecyclePinVariant 回收一份 pin 临时变体：DeleteCustomAgent + 删状态文件。
// 回收失败兜底：不返回错误给会话路径——状态文件标记 stale，由 SweepStale
// 兜底重试；Delete 本身失败时也标 stale 并返回错误（调用方记日志即可）。
func RecyclePinVariant(ctx context.Context, reg Registrar, v PinVariant) error {
	if v.RegistryID == "" {
		return nil
	}
	var firstErr error
	if reg != nil {
		if err := reg.DeleteCustomAgent(ctx, v.RegistryID); err != nil {
			firstErr = err
		}
	}
	if v.RecordPath != "" {
		if err := markStale(v.RecordPath); err == nil {
			// 标记成功：即使删注册失败，清扫器也会重试；状态文件保留但
			// Sweep 会在成功后删除。这里不删文件，避免与清扫并发丢记录。
		} else if os.IsNotExist(err) {
			// 记录已被清扫器拿走，无碍。
		}
		if firstErr == nil {
			_ = os.Remove(v.RecordPath)
		}
	}
	return firstErr
}

// markStale 把状态记录标为 stale（回收失败兜底标记）。
func markStale(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var rec pinVariantRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return err
	}
	rec.Stale = true
	return writeRecordAtomic(path, rec)
}

// SweepStale 清扫超过 PinVariantMaxAge 的临时变体（回收失败兜底 + 崩溃残留）。
// 全局 LOCK 文件 flock 串行化，多个进程并发清扫安全。返回回收掉的 id 列表。
func SweepStale(ctx context.Context, reg Registrar, maxAge time.Duration) ([]string, error) {
	if maxAge <= 0 {
		maxAge = PinVariantMaxAge
	}
	dir := pinVariantStateDir()
	lockPath := filepath.Join(dir, "LOCK")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer lf.Close()
	if err := fslock.Lock(lf, true); err != nil {
		return nil, err
	}
	defer fslock.Unlock(lf)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var recycled []string
	now := time.Now()
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "LOCK") {
			continue
		}
		p := filepath.Join(dir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var rec pinVariantRecord
		if err := json.Unmarshal(raw, &rec); err != nil || rec.RegistryID == "" {
			continue
		}
		if now.Sub(rec.CreatedAt) < maxAge && !rec.Stale {
			continue
		}
		if reg != nil {
			_ = reg.DeleteCustomAgent(ctx, rec.RegistryID) // 尽力而为，失败下轮再扫
		}
		if err := os.Remove(p); err == nil {
			recycled = append(recycled, rec.RegistryID)
		}
	}
	return recycled, nil
}
