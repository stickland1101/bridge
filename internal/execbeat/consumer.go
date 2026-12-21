// Package execbeat 是执行端心跳遥测的控制面消费者：连到执行端的
// /v1/executor/telemetry 长连，收帧、推进带滞回的状态机，并写入
// bridge.db 的 executor_heartbeat_state（期 1 shadow：只记录，不切换
// routing 读侧、不停止生产派发）。
package execbeat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/execmodel"
)

// Sink 是状态持久化接口。bridgedb.Store 实现它；DB 不可用时命令传
// 一个 no-op sink（缺 DB = 空态，不报错）。
type Sink interface {
	GetExecutorHeartbeat(ctx context.Context, executor string) (bridgedb.ExecutorHeartbeatRecord, error)
	UpsertExecutorHeartbeat(ctx context.Context, rec bridgedb.ExecutorHeartbeatRecord) error
}

// Options 配置一条消费者。
type Options struct {
	URL    string // 执行端基地址：http(s):// 或 ws(s)://，可带路径前缀
	Token  string // 执行端 HMAC token（与 relay 注册同源）
	Name   string // 执行端名字；用于从 DB 恢复上次状态机（可空）
	Config execmodel.Config
	Dialer *websocket.Dialer
	Now    func() time.Time
	Logf   func(format string, args ...any)
}

// Consumer 消费一条执行端的遥测长连。
type Consumer struct {
	opts Options
}

// New 构造消费者。
func New(opts Options) *Consumer { return &Consumer{opts: opts} }

func (c *Consumer) now() time.Time {
	if c.opts.Now != nil {
		return c.opts.Now()
	}
	return time.Now()
}

func (c *Consumer) logf(format string, args ...any) {
	if c.opts.Logf != nil {
		c.opts.Logf(format, args...)
	}
}

// TelemetryURL 把执行端基地址规范成 websocket 端点地址。
func TelemetryURL(base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return "", errors.New("execbeat: empty executor URL")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("execbeat: parse %q: %w", base, err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("execbeat: unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/executor/telemetry"
	u.RawQuery = ""
	return u.String(), nil
}

// SignedHeaders 生成 v2 HMAC 头（签名覆盖 method/path/query）。
func SignedHeaders(token, method, path, query string, now time.Time) (http.Header, error) {
	nonce, err := auth.NewNonce()
	if err != nil {
		return nil, err
	}
	ts := fmt.Sprintf("%d", now.Unix())
	h := http.Header{}
	h.Set(auth.HeaderVer, auth.SigVersion)
	h.Set(auth.HeaderNonce, nonce)
	h.Set(auth.HeaderTs, ts)
	h.Set(auth.HeaderSig, auth.Sign(token, ts, nonce, method, path, query, ""))
	return h, nil
}

// Run 建立长连并消费，直到 ctx 取消或流断开。流断开时先把状态推进到
// DEAD（有遥测史时）再返回错误，保证 DB 不会停在 HEALTHY。
func (c *Consumer) Run(ctx context.Context, sink Sink) error {
	if sink == nil {
		sink = NoopSink{}
	}
	wsURL, err := TelemetryURL(c.opts.URL)
	if err != nil {
		return err
	}
	u, err := url.Parse(wsURL)
	if err != nil {
		return err
	}
	hdr, err := SignedHeaders(c.opts.Token, http.MethodGet, u.Path, u.RawQuery, c.now())
	if err != nil {
		return fmt.Errorf("execbeat: sign: %w", err)
	}
	dialer := c.opts.Dialer
	if dialer == nil {
		dialer = websocket.DefaultDialer
	}
	conn, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return fmt.Errorf("execbeat: dial %s (http %d): %w", wsURL, code, err)
	}
	defer conn.Close()

	cfg := c.opts.Config.Normalized()
	if err := conn.WriteJSON(cfg); err != nil {
		return fmt.Errorf("execbeat: send config: %w", err)
	}

	// 从 DB 恢复上次状态机：进程重启不能把 DEAD 洗成 UNKNOWN，也不能靠
	// 一帧复活。名字未知（Name 为空）时等首帧再确定。
	// 注意 LastSeq 是“每条生产者连接”内单调的：serve 重连后从 1 重新计数，
	// 所以新的流必须把 LastSeq 归零（保留 State/LastFrameAt 的滞回历史），
	// 否则重连后的前 N 帧会被当成迟到帧丢掉。
	name := strings.TrimSpace(c.opts.Name)
	rec := bridgedb.ExecutorHeartbeatRecord{State: execmodel.StateUnknown, Reason: "no_telemetry"}
	if name != "" {
		if prev, err := sink.GetExecutorHeartbeat(ctx, name); err == nil {
			rec = prev
		} else if !errors.Is(err, bridgedb.ErrNotFound) {
			c.logf("execbeat: load %s: %v", name, err)
		}
	}

	rec.LastSeq = 0
	frames := make(chan execmodel.Frame, 8)
	readErr := make(chan error, 1)
	go func() {
		for {
			var f execmodel.Frame
			if err := conn.ReadJSON(&f); err != nil {
				readErr <- err
				return
			}
			f = f.Normalize()
			select {
			case frames <- f:
			default: // 慢消费者丢最旧帧；状态机只看序号与最新画像
				select {
				case <-frames:
				default:
				}
				frames <- f
			}
		}
	}()

	persist := func(r bridgedb.ExecutorHeartbeatRecord) {
		if err := sink.UpsertExecutorHeartbeat(ctx, r); err != nil {
			c.logf("execbeat: persist %s: %v", r.Descriptor.Name, err)
		}
	}
	// tick 用于在没有新帧时也推进 stale/suspect 与隧道断开，周期取间隔一半，
	// 夹在 [100ms, 5s]。
	tickEvery := time.Duration(cfg.IntervalMS/2) * time.Millisecond
	if tickEvery < 100*time.Millisecond {
		tickEvery = 100 * time.Millisecond
	}
	if tickEvery > 5*time.Second {
		tickEvery = 5 * time.Second
	}
	ticker := time.NewTicker(tickEvery)
	defer ticker.Stop()

	advance := func(in execmodel.Input) {
		in.Now = c.now()
		in.Config = cfg
		next := execmodel.Evaluate(execmodel.Record{
			State: rec.State, Reason: rec.Reason, LastSeq: rec.LastSeq,
			LastFrameAtMS: rec.LastFrameAtMS, ConsecutiveHealthy: rec.ConsecutiveHealthy,
			HealthySinceMS: rec.HealthySinceMS, UpdatedAtMS: rec.UpdatedAtMS,
		}, in)
		changed := next.State != rec.State || next.Reason != rec.Reason
		rec.State, rec.Reason, rec.LastSeq = next.State, next.Reason, next.LastSeq
		rec.LastFrameAtMS = next.LastFrameAtMS
		rec.ConsecutiveHealthy = next.ConsecutiveHealthy
		rec.HealthySinceMS = next.HealthySinceMS
		rec.UpdatedAtMS = next.UpdatedAtMS
		if changed || in.Frame != nil {
			persist(rec)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case f := <-frames:
			if name == "" {
				name = f.Executor.Name
				if name != "" {
					if prev, err := sink.GetExecutorHeartbeat(ctx, name); err == nil {
						rec = prev
					}
				}
			}
			if name != "" && f.Executor.Name != "" && f.Executor.Name != name {
				// 同一连接换了身份：按新执行端重新开始，绝不把 A 的历史
				// 记到 B 头上。
				name = f.Executor.Name
				rec = bridgedb.ExecutorHeartbeatRecord{State: execmodel.StateUnknown, Reason: "no_telemetry"}
			}
			if f.Seq > 0 && rec.LastSeq > 0 && f.Seq <= rec.LastSeq {
				continue // 同一连接内的迟到/重复帧
			}
			rec.Descriptor = f.Executor
			advance(execmodel.Input{Frame: &f, HasTelemetry: true})
		case <-ticker.C:
			advance(execmodel.Input{HasTelemetry: rec.LastFrameAtMS > 0})
		case err := <-readErr:
			advance(execmodel.Input{TunnelDown: true, HasTelemetry: rec.LastFrameAtMS > 0})
			return fmt.Errorf("execbeat: stream closed: %w", err)
		}
	}
}

// NoopSink 在 DB 不可用时使用：缺 DB = 空态，不报错、不阻塞遥测。
type NoopSink struct{}

func (NoopSink) GetExecutorHeartbeat(context.Context, string) (bridgedb.ExecutorHeartbeatRecord, error) {
	return bridgedb.ExecutorHeartbeatRecord{}, bridgedb.ErrNotFound
}
func (NoopSink) UpsertExecutorHeartbeat(context.Context, bridgedb.ExecutorHeartbeatRecord) error {
	return nil
}
