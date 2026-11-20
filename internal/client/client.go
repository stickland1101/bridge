// Package client 是控制面侧的 bridge 客户端。
// 所有请求都带 HMAC 签名，token 不出现在请求头里。
package client

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/proto"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/auth"
)

// Backend 描述一个执行端。
//
// 唯一的挂载方式是 relay 反向隧道：URL 指向控制面本机 relay 的后端端口，
// 因此不需要证书钉扎，也不需要任何启停/唤醒命令。
type Backend struct {
	Name          string            `json:"name"`
	URL           string            `json:"url"`        // relay 后端地址，如 http://127.0.0.1:19001；本地后端留空
	Token         string            `json:"token"`      // 共享密钥（不建议写盘）
	TokenEnv      string            `json:"token_env"`  // 从环境变量读取密钥
	TokenFile     string            `json:"token_file"` // 从文件读取密钥（推荐，避免密钥进 DB/env）
	Priority      int               `json:"priority"`
	Session       bool              `json:"session"` // 是否支持长驻会话
	Exec          bool              `json:"exec"`    // 是否支持一次性任务
	MaxConcurrent int               `json:"max_concurrent"`
	Local         bool              `json:"local"`         // true 表示直接本机执行，不走网络
	Env           map[string]string `json:"env,omitempty"` // 下发到远端执行进程的环境变量（如 PATH）
}

// Client 绑定一个远端后端。
type Client struct {
	B  Backend
	hc *http.Client
}

// New 构造客户端。
func New(b Backend) *Client {
	tr := &http.Transport{
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Client{
		B: b,
		hc: &http.Client{
			Timeout:   0, // 流式接口需要长连接，超时由 ctx 控制
			Transport: tr,
		},
	}
}

// signPath 返回用于签名的路径：剥掉 base URL 里的路径前缀。
// 若 relay 后端挂在某个路径前缀下，代理会把前缀吃掉再转发，
// 服务端 r.URL.Path 只见到 /v1/xxx；客户端签名必须用同样的相对路径，否则失配。
func (c *Client) signPath(path string) string {
	u, err := url.Parse(c.B.URL)
	if err == nil && u.Path != "" && u.Path != "/" {
		prefix := strings.TrimRight(u.Path, "/")
		if strings.HasPrefix(path, prefix+"/") {
			return strings.TrimPrefix(path, prefix)
		}
	}
	return path
}

// signHeader 生成签名头。查询串一起入签：/v1/session 的 argv/cwd、/v1/fs/* 的路径都在 query 里，
// 只签 path 等于把执行内容暴露给任何能改写请求的中间层。nonce 保证同一签名只能用一次。
func (c *Client) signHeader(method, path, query, bodyHash string) (http.Header, error) {
	nonce, err := auth.NewNonce()
	if err != nil {
		return nil, err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig := auth.Sign(c.B.Token, ts, nonce, method, c.signPath(path), query, bodyHash)
	hdr := http.Header{}
	hdr.Set(auth.HeaderVer, auth.SigVersion)
	hdr.Set(auth.HeaderNonce, nonce)
	hdr.Set(auth.HeaderTs, ts)
	hdr.Set(auth.HeaderSig, sig)
	hdr.Set(auth.HeaderAuth, "Bridge "+c.B.Name)
	return hdr, nil
}

// sign 为请求加上版本、nonce、时间戳与签名。
func (c *Client) sign(req *http.Request, bodyHash string) error {
	hdr, err := c.signHeader(req.Method, req.URL.Path, req.URL.RawQuery, bodyHash)
	if err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	return nil
}

// Health 探测执行端。
type Health struct {
	OK           bool   `json:"ok"`
	Name         string `json:"name"`
	UptimeS      int    `json:"uptime_s"`
	Active       int64  `json:"active"`
	MaxJobs      int    `json:"max_jobs"`
	Sessions     int64  `json:"sessions"`
	MaxSessions  int    `json:"max_sessions"`
	SessionIdleS int    `json:"session_idle_s"` // 空闲会话回收阈值（秒）
	Session      bool   `json:"session"`
	// 会话韧性（R1/P2）可观测字段。
	SessionResume     bool   `json:"session_resume"`       // 是否启用可恢复会话
	SessionGraceS     int    `json:"session_grace_s"`      // detach 保活宽限期（秒）
	ResumableSessions int    `json:"resumable_sessions"`   // 当前存活的可恢复会话数
	SessionQueueWaitS int    `json:"session_queue_wait_s"` // 排队等待上限（秒）
	Host              string `json:"host"`
	ErrText           string `json:"-"`
	LatencyM          int64  `json:"-"`
}

// Health 发起健康检查（免签名，方便探针）。
func (c *Client) Health(ctx context.Context) Health {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.B.URL+"/v1/health", nil)
	if err != nil {
		return Health{ErrText: err.Error()}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return Health{ErrText: err.Error(), LatencyM: time.Since(start).Milliseconds()}
	}
	defer resp.Body.Close()
	// 代理/网关经常用非 200 的 JSON 或裸数字回包（如 gradio 的 404 文本、
	// 负载均衡的 `403`），直接解码只会得到「cannot unmarshal ... into client.Health」
	// 这种对排障毫无帮助的错误，先把状态码本身报出来。
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(body))
		if len(msg) > 120 {
			msg = msg[:120]
		}
		if msg == "" {
			msg = "empty body"
		}
		return Health{ErrText: fmt.Sprintf("http %d: %s", resp.StatusCode, msg), LatencyM: time.Since(start).Milliseconds()}
	}
	var h Health
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&h); err != nil {
		return Health{ErrText: err.Error()}
	}
	h.LatencyM = time.Since(start).Milliseconds()
	return h
}

// SysInfo 是执行端主机画像（定义在 proto，与 server 共用）。
type SysInfo = proto.SysInfo

// Procs 是执行端进程快照（定义在 proto，与 server 共用）。
type Procs = proto.Procs

// killReq 与 server.killReq 对应。
type killReq struct {
	PID    int    `json:"pid"`
	Signal string `json:"signal"`
}

// SysInfo 拉取执行端主机画像。失败时 ErrText 非空、其余字段为零值。
func (c *Client) SysInfo(ctx context.Context) SysInfo {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.B.URL+"/v1/sysinfo", nil)
	if err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	if err := c.sign(req, ""); err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return SysInfo{ErrText: fmt.Sprintf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}
	}
	var si SysInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&si); err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	return si
}

// Procs 拉取执行端进程快照（面板进程表）。
func (c *Client) Procs(ctx context.Context, limit int) Procs {
	u := c.B.URL + "/v1/procs"
	if limit > 0 {
		u += "?limit=" + strconv.Itoa(limit)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Procs{ErrText: err.Error()}
	}
	if err := c.sign(req, ""); err != nil {
		return Procs{ErrText: err.Error()}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return Procs{ErrText: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Procs{ErrText: fmt.Sprintf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}
	}
	var pr Procs
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&pr); err != nil {
		return Procs{ErrText: err.Error()}
	}
	return pr
}

// Kill 让执行端终止一个进程。signal 为空时用 TERM。
//
// 走专门端点而不是 `exec kill`：exec 会占任务槽、写日志、还要解 NDJSON，
// 而"停一个吃满内存的进程"本身是毫秒级操作，不该排队等并发槽。
func (c *Client) Kill(ctx context.Context, pid int, signal string) error {
	if signal == "" {
		signal = "TERM"
	}
	body, err := json.Marshal(killReq{PID: pid, Signal: signal})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.B.URL+"/v1/kill", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.sign(req, auth.BodyHash(body)); err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// Event 与 server.execEvent 对应。
type Event struct {
	T         string `json:"t"`
	PID       int    `json:"pid"`
	Cwd       string `json:"cwd"`
	D         string `json:"d"`
	Code      int    `json:"code"`
	DurMS     int64  `json:"dur_ms"`
	Truncated bool   `json:"truncated"`
	Err       string `json:"error"`
}

// Bytes 解码 base64 负载。
func (e Event) Bytes() []byte {
	b, _ := base64.StdEncoding.DecodeString(e.D)
	return b
}

// ExecReq 提交请求。
type ExecReq struct {
	Argv     []string          `json:"argv"`
	Cwd      string            `json:"cwd"`
	Env      map[string]string `json:"env,omitempty"`
	TimeoutS int               `json:"timeout_s,omitempty"`
	Stdin    string            `json:"stdin,omitempty"`
}

// Exec 提交一次性任务并逐条回调事件；返回退出码。
func (c *Client) Exec(ctx context.Context, r ExecReq, onEvent func(Event)) (int, error) {
	// 合并后端声明的环境变量；请求里显式给的 env 优先级更高。
	if len(c.B.Env) > 0 {
		merged := make(map[string]string, len(c.B.Env)+len(r.Env))
		for k, v := range c.B.Env {
			merged[k] = v
		}
		for k, v := range r.Env {
			merged[k] = v
		}
		r.Env = merged
	}
	body, _ := json.Marshal(r)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.B.URL+"/v1/exec", strings.NewReader(string(body)))
	if err != nil {
		return -1, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.sign(req, auth.BodyHash(body)); err != nil {
		return -1, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return -1, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return -1, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	code := -1
	for sc.Scan() {
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue
		}
		if onEvent != nil {
			onEvent(ev)
		}
		if ev.T == "exit" {
			code = ev.Code
		}
	}
	return code, sc.Err()
}

// Session 建立双工会话，返回已连接的 WS。
func (c *Client) Session(ctx context.Context, cwd string, argv []string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, nil)
}

// SessionResumable 建立一条启用可恢复会话（R1）的 WS。
// 老的 server 会忽略 resume 参数并走旧路径；新 server 启用 grace 后走解耦路径。
func (c *Client) SessionResumable(ctx context.Context, cwd string, argv []string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, map[string]string{"resume": "1"})
}

// sessionWithQuery 是 Session 的实现，extra 用于附加额外 query（如 resume=1）。
func (c *Client) sessionWithQuery(ctx context.Context, cwd string, argv []string, extra map[string]string) (*websocket.Conn, error) {
	u, err := url.Parse(c.B.URL)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	// 保留 base URL 的路径前缀（如 /gradio），WS 才能经反向代理到达服务端。
	// 签名仍用剥掉前缀的 /v1/session —— 与服务端 r.URL.Path 一致。
	prefix := strings.TrimRight(u.Path, "/")
	u.Path = prefix + "/v1/session"
	q := u.Query()
	q.Set("cwd", cwd)
	for _, a := range argv {
		q.Add("arg", a)
	}
	for k, v := range extra {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()

	hdr, err := c.signHeader(http.MethodGet, "/v1/session", u.RawQuery, "")
	if err != nil {
		return nil, err
	}

	d := websocket.Dialer{
		HandshakeTimeout: 20 * time.Second,
		ReadBufferSize:   32 << 10,
		WriteBufferSize:  32 << 10,
	}
	conn, resp, err := d.DialContext(ctx, u.String(), hdr)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("dial %s: %w (http %d)", u.Host, err, resp.StatusCode)
		}
		return nil, err
	}
	return conn, nil
}

// PutTar 上传 tar.gz 到 dest。
func (c *Client) PutTar(ctx context.Context, dest string, r io.Reader) error {
	u := c.B.URL + "/v1/fs/put?dest=" + url.QueryEscape(dest)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/gzip")
	if err := c.sign(req, ""); err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// GetTar 下载 src 的 tar.gz。
func (c *Client) GetTar(ctx context.Context, src string) (io.ReadCloser, error) {
	u := c.B.URL + "/v1/fs/get?src=" + url.QueryEscape(src)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if err := c.sign(req, ""); err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return resp.Body, nil
}

// ErrNoBackend 表示没有可用后端。
var ErrNoBackend = errors.New("no available backend")

// StatResp 是远端路径探测结果。
type StatResp struct {
	Exists  bool   `json:"exists"`
	IsDir   bool   `json:"is_dir"`
	Entries int    `json:"entries"`
	Path    string `json:"path"`
}

// Stat 探测远端路径是否存在/是否为空。
func (c *Client) Stat(ctx context.Context, p string) (StatResp, error) {
	u := c.B.URL + "/v1/fs/stat?path=" + url.QueryEscape(p)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return StatResp{}, err
	}
	if err := c.sign(req, ""); err != nil {
		return StatResp{}, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return StatResp{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return StatResp{}, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var out StatResp
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out)
	return out, err
}

// countingReader 统计实际传输字节。
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// PushDir 把本地目录以 tar.gz 推到远端；返回压缩后字节数。
func (c *Client) PushDir(ctx context.Context, localDir, remoteDir string) (int64, error) {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(archive.TarGz(pw, localDir, archive.Options{MaxFileSize: 256 << 20}))
	}()
	cr := &countingReader{r: pr}
	err := c.PutTar(ctx, remoteDir, cr)
	return cr.n, err
}

// PullDir 从远端拉取目录并解压到本地；返回文件数。
func (c *Client) PullDir(ctx context.Context, remoteDir, localDir string) (int, error) {
	body, err := c.GetTar(ctx, remoteDir)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	return archive.ExtractTarGz(body, localDir)
}

// PutFile 以 tar 单文件形式上传一个小文件，用于同步认证配置等。
// GetFile 读取执行端单个文件的内容。
//
// 执行端的 /v1/fs/get 只接受目录，所以这里拉取父目录的 tar.gz，
// 再从中取出文件名匹配的常规文件。会话目录通常只有 1~3 个文件，代价可控。
func (c *Client) GetFile(ctx context.Context, path string) ([]byte, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

	body, err := c.GetTar(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer body.Close()

	gz, err := gzip.NewReader(body)
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if filepath.Base(hdr.Name) != base {
			continue
		}
		return io.ReadAll(io.LimitReader(tr, 64<<20))
	}
	return nil, fmt.Errorf("file %s not found in %s", base, dir)
}

func (c *Client) PutFile(ctx context.Context, remoteDir, name string, data []byte, mode int64) error {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Mode:     mode,
		Size:     int64(len(data)),
	}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return c.PutTar(ctx, remoteDir, &buf)
}
