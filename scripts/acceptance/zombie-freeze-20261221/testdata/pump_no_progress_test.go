package sessionclient

// 先失败验收 B：执行端读循环还在回应用层心跳、但数据面（stdout/更新）已经
// 不再产出时，泵必须有“无数据进展上限”，超限后主动重连去走 resume/thaw，
// 而不是靠心跳应答无限续命。
//
// 现在执行端的心跳应答由 serve() 的读循环直接写回（internal/server/session.go），
// 不经过 writeLoop/输出环；客户端 alive() 又对“任何帧”续期。于是一个被
// SIGSTOP 的 agent 或卡死的输出路径可以永远看起来在线：不重连、不迁移、
// 不结算。
//
// 修复引入 BRIDGE_ACP_MAX_SILENCE（默认值见报告）。本测试把它设成 300ms，
// 用只回心跳、不发数据的 fakeSessionServer 验证会重连。
// 当前代码忽略该环境变量，所以本测试现在失败。

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestPumpNoProgressCapReconnectsDespiteHeartbeatReplies(t *testing.T) {
	t.Setenv("BRIDGE_ACP_MAX_SILENCE", "300ms")
	wsURL := fakeSessionServer(t, true) // 心跳有应答，但永远没有数据
	var dials atomic.Int32
	var lg logSink
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go Run(ctx, Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			dials.Add(1)
			c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			return c, err
		},
		Resume: true, Input: NewInput(1 << 20), Stdout: io.Discard, Stderr: io.Discard,
		PingEvery:   50 * time.Millisecond,
		BaseDelay:   10 * time.Millisecond,
		MaxDelay:    50 * time.Millisecond,
		MaxAttempts: 1000, MaxTotalWait: time.Minute, Logf: lg.logf,
	})
	waitFor(t, 2*time.Second, "无数据进展时即使心跳有应答也应重连", func() bool {
		return dials.Load() >= 2
	})
}
