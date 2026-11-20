package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathmap"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sessionfile"
)

// cmdShim 是 codeg 侧 PI_ACP_PI_COMMAND 的落点。
//
// 铁律：绝不向 stdout 写任何非协议内容。
// 任何日志错误都会污染 pi 的 RPC 流，导致 codeg 侧解析失败。
func cmdShim(args []string) {
	// 允许 `shim -- --mode rpc` 这种写法，去掉可选分隔符。
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	logf := newLogger()
	defer logf.Close()
	// 让路由层复用同一份日志，避免写 stderr 污染 RPC 流。
	router.Logf = logf.Printf

	// stdin 必须从第一毫秒就开始读：codeg 拉起进程后立刻就会写第一条 prompt，
	// 而这里还要探测/推目录、同步会话文件（可能几十秒）。没人读 stdin 时
	// 内核管道只有 64KB，写满后对端 write 阻塞 —— 用户看到的就是"消息发不出去"。
	stdinBuf := newStdinBuffer(8 << 20)
	go stdinBuf.readFrom(os.Stdin)

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "/"
	}
	remoteBin := envOr("BRIDGE_REMOTE_BIN", "pi")
	localBin := envOr("BRIDGE_LOCAL_BIN", "/usr/local/bin/pi")
	cfgPath := envOr("BRIDGE_CONFIG", defaultConfigPath())
	fallback := envOr("BRIDGE_FALLBACK", "1") == "1"

	logf.Printf("SHIM-IN cwd=%s argv=%v cfg=%s", cwd, args, cfgPath)

	rt, err := router.Load(cfgPath)
	if err != nil {
		logf.Printf("CONFIG-ERR %v", err)
		if fallback {
			execLocal(logf, localBin, args, stdinBuf)
		}
		os.Exit(127)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 本地兜底也要有标记，否则 guard 会误判无活跃会话。
	markRelease := markActive(logf)
	defer markRelease()

	baseArgv := append([]string{remoteBin}, args...)
	cfg := rt.Config()
	remoteCwd := pathmap.Map(cwd, cfg.PathMap)
	if remoteCwd != cwd {
		logf.Printf("PATH-MAP %s -> %s", cwd, remoteCwd)
	}

	// 会话文件同步计划。pi-acp 恢复会话时传的 --session 可能是执行端路径
	// （/tmp/.pi/...），直接透传会让执行端找不到文件、新建只有 header 的空会话，
	// 前端表现就是「当前会话暂无消息」。这里解析出本地文件与远端路径，
	// 转发前推送、结束后拉回。
	sessPlan, sessOK := sessionfile.Resolve(args, cwd)
	if sessOK && sessPlan.Active() {
		logf.Printf("SESSION-PLAN kind=%d local=%q has_local=%v expected_id=%s",
			sessPlan.Kind, sessPlan.LocalPath, sessPlan.HasLocal, sessPlan.ExpectedID)
	}

	cands := rt.Candidates(ctx, true)
	// 空载语义：没有任何远端（执行端挂载）候选时，分流整体不生效，
	// 会话直接回落本地 agent——不做任何唤醒/启停，也不等待。
	logf.Printf("CANDIDATES %d remote=%v", len(cands), hasRemote(cands))

	for _, b := range cands {
		if b.Local {
			continue
		}
		c := client.New(b)
		// 远端（沙箱/临时磁盘）工作目录可能为空，先探测再按需推送，
		// 避免每次都白传几十 MB。
		if cfg.AutoPush {
			pushStart := time.Now()
			if st, serr := c.Stat(ctx, remoteCwd); serr != nil {
				logf.Printf("AUTOPUSH-SKIP backend=%s stat_err=%v", b.Name, serr)
			} else if !st.Exists || st.Entries == 0 {
				limitMB := atoiOr(envOr("BRIDGE_AUTOPUSH_MAX_MB", "200"), 200)
				if size, tooBig := dirSizeExceeds(cwd, int64(limitMB)<<20); tooBig {
					logf.Printf("AUTOPUSH-SKIP too_large size>%dMB cwd=%s", limitMB, cwd)
					continue
				} else {
					logf.Printf("AUTOPUSH backend=%s %s -> %s size=%.1fMB", b.Name, cwd, remoteCwd, float64(size)/(1<<20))
				}
				if n, perr := c.PushDir(ctx, cwd, remoteCwd); perr != nil {
					logf.Printf("AUTOPUSH-ERR %v", perr)
				} else {
					logf.Printf("AUTOPUSH-OK bytes=%d ms=%d", n, time.Since(pushStart).Milliseconds())
				}
			}
		}
		if cfg.SyncPiAuth {
			ensurePiAuth(ctx, c, logf)
		}
		start := time.Now()
		argv := append([]string(nil), baseArgv...)
		sessionRemotePath := ""
		if sessOK && sessPlan.Active() {
			if rp, ok := prepareSession(ctx, c, sessPlan, cwd, remoteCwd, logf); ok {
				sessionRemotePath = rp
				argv = append([]string{remoteBin}, sessPlan.RemoteArgv(args, rp)...)
			}
		}
		// 断联韧性（R1）：BRIDGE_SHIM_RESUME=1 时用带 Hello 握手 + full-jitter
		// 重连的 resilient pump；否则保持原 pump，字节级兼容旧行为。
		if envOr("BRIDGE_SHIM_RESUME", "0") == "1" {
			rp := &resilientPump{
				dial: func(ctx context.Context) (*websocket.Conn, error) {
					return c.SessionResumable(ctx, remoteCwd, argv)
				},
				stdinBuf: stdinBuf,
				emit: func(kind byte, data []byte) {
					if kind == proto.TypeStderr {
						os.Stderr.Write(data)
					} else {
						os.Stdout.Write(data)
					}
				},
				logf: logf.Printf,
				cfg:  resilientConfigFromEnv(),
			}
			// 重连成功后触发文件增量同步（可选，默认关闭保守）。
			if envOr("BRIDGE_SESSION_INCREMENTAL", "0") == "1" && sessionRemotePath != "" {
				rp.onReconnect = func() {
					rc, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer rcancel()
					reconcileSessionIncremental(rc, c, sessPlan, cwd, remoteCwd, sessionRemotePath, logf)
				}
			}
			logf.Printf("FORWARD-RESILIENT backend=%s url=%s dial_ms=%d", b.Name, b.URL, time.Since(start).Milliseconds())
			res := rp.run(ctx)
			if sessionRemotePath != "" {
				pullCtx, pullCancel := context.WithTimeout(context.Background(), 60*time.Second)
				finishSession(pullCtx, c, sessPlan, cwd, remoteCwd, sessionRemotePath, logf)
				pullCancel()
			}
			logf.Printf("SHIM-OUT backend=%s code=%d fallback=%v total_ms=%d", b.Name, res.Code, res.Fallback, time.Since(start).Milliseconds())
			if res.Fallback && fallback {
				// 网络不可恢复且此前无输出：安全回落本地，不会重复输出。
				execLocal(logf, localBin, args, stdinBuf)
			}
			os.Exit(res.Code)
		}

		conn, err := c.Session(ctx, remoteCwd, argv)
		if err != nil {
			logf.Printf("DIAL-FAIL backend=%s err=%v", b.Name, err)
			rt.Invalidate(b.Name)
			continue
		}
		logf.Printf("FORWARD backend=%s url=%s dial_ms=%d", b.Name, b.URL, time.Since(start).Milliseconds())
		code := pump(conn, stdinBuf, logf)
		if sessionRemotePath != "" {
			pullCtx, pullCancel := context.WithTimeout(context.Background(), 60*time.Second)
			finishSession(pullCtx, c, sessPlan, cwd, remoteCwd, sessionRemotePath, logf)
			pullCancel()
		}
		logf.Printf("SHIM-OUT backend=%s code=%d total_ms=%d", b.Name, code, time.Since(start).Milliseconds())
		os.Exit(code)
	}

	// 零执行器（no-executor）：没有任何远端候选时，分流整体不生效，
	// 会话直接回落本地 agent——这是「未分流」的正常语义，不是故障。
	// 不唤醒、不启停、不等待（与 design §7.1 一致）。
	logf.Printf("NO-BACKEND no_executor=true not_offloaded=true fallback=%v", fallback)
	if fallback {
		execLocal(logf, localBin, args, stdinBuf)
	}
	os.Exit(1)
}

// prepareSession 在转发前对齐本地与执行端的会话文件，返回执行端路径。
//
// 顺序：先看执行端是否已有更完整的版本（有则拉回本地），再把本地版本推上去。
// 任何一步失败都只记日志、不阻断会话——最差退化成原来的行为。
func prepareSession(ctx context.Context, c *client.Client, plan sessionfile.Plan, cwd, remoteCwd string, logf *logger) (string, bool) {
	remotePath := plan.RemotePath(remoteCwd)
	if remotePath == "" {
		return "", false
	}

	// JSONL 是追加写，行数比字节数更能反映"谁更新"（本地 cwd 路径通常更长）。
	var localData []byte
	if plan.HasLocal && plan.LocalPath != "" {
		if data, err := os.ReadFile(plan.LocalPath); err == nil {
			localData = data
		}
	}
	localLines := bytes.Count(localData, []byte("\n"))

	remoteLines := 0
	remote, rerr := c.GetFile(ctx, remotePath)
	if rerr == nil && len(remote) > 0 {
		if h, ok := sessionfile.ReadHeader(remote); ok {
			if plan.ExpectedID == "" || h.ID == plan.ExpectedID {
				remoteLines = bytes.Count(remote, []byte("\n"))
				// 1) 执行端更完整：先拉回本地，避免用旧副本覆盖。
				if remoteLines > localLines {
					target := plan.LocalTarget(cwd, remotePath)
					data := remote
					if rewritten, ok := sessionfile.RewriteHeaderCwd(remote, cwd); ok {
						data = rewritten
					}
					if werr := sessionfile.WriteLocal(target, data); werr != nil {
						logf.Printf("SESSION-PULL-PRE-ERR %v", werr)
					} else {
						logf.Printf("SESSION-PULL-PRE ok lines=%d -> %s", remoteLines, target)
						localData = data
						localLines = remoteLines
					}
				}
			}
		}
	}

	// 2) 本地更完整或执行端缺失：推上去。
	if len(localData) > 0 && remoteLines < localLines {
		payload := localData
		if rewritten, ok := sessionfile.RewriteHeaderCwd(localData, remoteCwd); ok {
			payload = rewritten
		}
		dir := filepath.Dir(remotePath)
		if perr := c.PutFile(ctx, dir, filepath.Base(remotePath), payload, 0o644); perr != nil {
			logf.Printf("SESSION-PUSH-ERR %v", perr)
		} else {
			logf.Printf("SESSION-PUSH ok bytes=%d lines=%d -> %s", len(payload), localLines, remotePath)
		}
	} else if len(localData) > 0 {
		logf.Printf("SESSION-PUSH-SKIP remote_not_older remote_lines=%d local_lines=%d", remoteLines, localLines)
	}
	return remotePath, true
}

// finishSession 在会话结束后把执行端的最新文件拉回本地。
//
// header 里的 session id 与预期不符时放弃，防止把别的会话内容覆盖到已有历史上。
func finishSession(ctx context.Context, c *client.Client, plan sessionfile.Plan, cwd, remoteCwd, remotePath string, logf *logger) {
	if remotePath == "" {
		return
	}
	data, err := c.GetFile(ctx, remotePath)
	if err != nil {
		logf.Printf("SESSION-PULL-SKIP %v", err)
		return
	}
	if len(data) == 0 {
		return
	}
	if h, ok := sessionfile.ReadHeader(data); ok && plan.ExpectedID != "" && h.ID != plan.ExpectedID {
		logf.Printf("SESSION-PULL-SKIP id_mismatch got=%s want=%s", h.ID, plan.ExpectedID)
		return
	}
	target := plan.LocalTarget(cwd, remotePath)
	payload := data
	if rewritten, ok := sessionfile.RewriteHeaderCwd(data, cwd); ok {
		payload = rewritten
	}
	if werr := sessionfile.WriteLocal(target, payload); werr != nil {
		logf.Printf("SESSION-PULL-ERR %v", werr)
	} else {
		logf.Printf("SESSION-PULL ok bytes=%d -> %s", len(payload), target)
	}

}

// reconcileSessionIncremental 在断线重连成功后做一次「基于 cursor 的增量对齐」。
//
// 与 prepareSession（会话开始前）/finishSession（结束后）不同，它在会话进行中、
// 每次成功 attach 后调用，让断开期间执行端追加的内容被合并回本地，
// 实现「连通后同步、文件与连接解耦」（设计文档 §5）。
// 真分叉时把两侧追加写到 .conflict 文件告警，绝不静默丢数据。
func reconcileSessionIncremental(ctx context.Context, c *client.Client, plan sessionfile.Plan, cwd, remoteCwd, remotePath string, logf *logger) {
	if remotePath == "" || !plan.Active() || plan.LocalPath == "" {
		return
	}
	remote, err := c.GetFile(ctx, remotePath)
	if err != nil || len(remote) == 0 {
		logf.Printf("SESSION-RECONCILE-SKIP %v", err)
		return
	}
	if h, ok := sessionfile.ReadHeader(remote); ok && plan.ExpectedID != "" && h.ID != plan.ExpectedID {
		logf.Printf("SESSION-RECONCILE-SKIP id_mismatch got=%s want=%s", h.ID, plan.ExpectedID)
		return
	}
	local, lerr := os.ReadFile(plan.LocalPath)
	if lerr != nil {
		local = nil
	}
	curLocal, curRemote := sessionfile.ComputeCursor(local), sessionfile.ComputeCursor(remote)
	m := sessionfile.MergeJSONL(local, remote)
	logf.Printf("SESSION-RECONCILE action=%s local_lines=%d/%s remote_lines=%d/%s",
		m.Action, curLocal.Lines, curLocal.Hash[:8], curRemote.Lines, curRemote.Hash[:8])

	switch m.Action {
	case sessionfile.MergeEqual, sessionfile.MergeRemoteNewer:
		// 远端更完整：拉回本地（header cwd 改回本地）。
		payload := remote
		if rewritten, ok := sessionfile.RewriteHeaderCwd(remote, cwd); ok {
			payload = rewritten
		}
		if werr := sessionfile.WriteLocal(plan.LocalPath, payload); werr != nil {
			logf.Printf("SESSION-RECONCILE-WRITE-ERR %v", werr)
		}
	case sessionfile.MergeLocalNewer:
		// 本地更完整：推到远端（header cwd 改成远端）。
		payload := local
		if rewritten, ok := sessionfile.RewriteHeaderCwd(local, remoteCwd); ok {
			payload = rewritten
		}
		dir := filepath.Dir(remotePath)
		if perr := c.PutFile(ctx, dir, filepath.Base(remotePath), payload, 0o644); perr != nil {
			logf.Printf("SESSION-RECONCILE-PUSH-ERR %v", perr)
		}
	case sessionfile.MergeDiverged:
		// 真并发：写合并结果到本地 + 落 .conflict 供审计告警。
		payload := m.Merged
		if rewritten, ok := sessionfile.RewriteHeaderCwd(m.Merged, cwd); ok {
			payload = rewritten
		}
		if werr := sessionfile.WriteLocal(plan.LocalPath, payload); werr != nil {
			logf.Printf("SESSION-RECONCILE-WRITE-ERR %v", werr)
		}
		conflictPath := plan.LocalPath + ".conflict"
		var cb bytes.Buffer
		cb.WriteString("=== session file diverged; both tails preserved ===\n")
		cb.WriteString("--- local tail ---\n")
		cb.Write(m.LocalTail)
		cb.WriteString("\n--- remote tail ---\n")
		cb.Write(m.RemoteTail)
		if werr := sessionfile.WriteLocal(conflictPath, cb.Bytes()); werr == nil {
			logf.Printf("SESSION-RECONCILE-CONFLICT wrote %s", conflictPath)
		}
	case sessionfile.MergeConflict:
		logf.Printf("SESSION-RECONCILE-CONFLICT different session ids, skipped")
	}
}

// pump 在本地 stdio 与 WS 之间双向搬运，返回远端退出码。
func pump(conn *websocket.Conn, stdinBuf *stdinBuffer, logf *logger) int {
	defer conn.Close()

	// 边缘代理 / LB 常会掐掉长时间静默的 WS。
	// pi 的 RPC 在思考阶段可能几十秒没有帧，因此定时 ping 保活。
	// WriteControl 与 WriteMessage 并发安全，不用抢 wmu。
	pingStop := make(chan struct{})
	defer close(pingStop)
	go func() {
		iv := time.Duration(atoiOr(envOr("BRIDGE_WS_PING", "25"), 25)) * time.Second
		if iv <= 0 {
			return
		}
		t := time.NewTicker(iv)
		defer t.Stop()
		for {
			select {
			case <-pingStop:
				return
			case <-t.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
					return
				}
			}
		}
	}()

	var wmu sync.Mutex
	write := func(b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return conn.WriteMessage(websocket.BinaryMessage, b)
	}

	// stdin -> 远端。
	// 数据来自 stdinBuf：连上 WS 之前到的输入已经在缓冲里，既不丢也不会卡住对端。
	go func() {
		for {
			chunk, ok := stdinBuf.next()
			if !ok {
				// 半关闭：告诉远端不会再有输入，让 pi 自己收尾。
				_ = write(proto.CtrlFrame(proto.Ctrl{EOF: true}))
				return
			}
			if write(proto.New(proto.TypeStdin, chunk)) != nil {
				return
			}
		}
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			logf.Printf("WS-READ-ERR %v", err)
			return 255
		}
		f, err := proto.Parse(data)
		if err != nil {
			continue
		}
		switch f.Type {
		case proto.TypeStdout:
			os.Stdout.Write(f.Data)
		case proto.TypeStderr:
			os.Stderr.Write(f.Data)
		case proto.TypeMeta:
			logf.Printf("REMOTE-META %s", string(f.Data))
		case proto.TypeExit:
			code, ok := proto.ParseExit(f.Data)
			if !ok {
				return 1
			}
			return code
		}
	}
}

// execLocal 直接在本机拉起真二进制，保证"分流失败也不中断用户会话"。
// execLocal 直接在本机拉起真二进制，保证"分流失败也不中断用户会话"。
//
// stdin 必须走 stdinBuf：分流决策（探测、推目录）期间已经收到的输入在缓冲里，
// 直接把 os.Stdin 交给子进程会把这部分字节吞掉 —— 表现为"本地兜底后第一句话丢失"。
func execLocal(logf *logger, bin string, args []string, stdinBuf *stdinBuffer) {
	logf.Printf("FALLBACK-LOCAL bin=%s", bin)
	cmd := exec.Command(bin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if stdinBuf == nil {
		cmd.Stdin = os.Stdin
	} else {
		pr, pw := io.Pipe()
		cmd.Stdin = pr
		go func() {
			defer pw.Close()
			for {
				chunk, ok := stdinBuf.next()
				if !ok {
					return
				}
				if _, err := pw.Write(chunk); err != nil {
					return
				}
			}
		}()
	}
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		logf.Printf("LOCAL-ERR %v", err)
		os.Exit(127)
	}
	os.Exit(0)
}

// hasRemote 判断候选里是否有非本地后端。
func hasRemote(cands []client.Backend) bool {
	for _, b := range cands {
		if !b.Local {
			return true
		}
	}
	return false
}

// ensurePiAuth 把本机 pi 的认证文件同步到远端 HOME。
//
// 容器内 HOME=/tmp（tmpfs），重启即清空，所以每次会话前做一次存在性检查，
// 缺了才传——两个文件合计约 1.3KB，代价可以忽略。
func ensurePiAuth(ctx context.Context, c *client.Client, logf *logger) {
	home := os.Getenv("HOME")
	if home == "" {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	if home == "" {
		return
	}
	const remoteDir = "/tmp/.pi/agent"
	files := []string{"auth.json", "models.json"}

	st, err := c.Stat(ctx, remoteDir)
	if err == nil && st.Exists && st.Entries >= len(files) {
		return
	}
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(home, ".pi", "agent", name))
		if err != nil {
			continue
		}
		if err := c.PutFile(ctx, remoteDir, name, data, 0o600); err != nil {
			logf.Printf("AUTH-PUSH-ERR %s: %v", name, err)
			return
		}
	}
	logf.Printf("AUTH-PUSH ok -> %s", remoteDir)
}

// dirSizeExceeds 估算目录体积，超过 limit 立即返回，避免遍历巨大目录。
func dirSizeExceeds(dir string, limit int64) (int64, bool) {
	var total int64
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.IsDir() {
			switch info.Name() {
			case "node_modules", ".git", "dist", ".next", ".cache", "__pycache__", ".venv", "venv":
				return filepath.SkipDir
			}
			return nil
		}
		total += info.Size()
		if total > limit {
			return io.EOF // 提前终止
		}
		return nil
	})
	return total, total > limit
}

func atoiOr(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func defaultConfigPath() string {
	if v := os.Getenv("BRIDGE_CONFIG"); v != "" {
		return v
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return filepath.Join(u.HomeDir, ".config", "bridge", "backends.json")
	}
	return "/etc/bridge/backends.json"
}

func defaultLogPath() string {
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return filepath.Join(u.HomeDir, ".local", "state", "bridge", "shim.log")
	}
	return "/tmp/bridge-shim.log"
}

// logger 只写文件或 stderr，永不写 stdout。
type logger struct{ f *os.File }

func newLogger() *logger {
	path := envOr("BRIDGE_LOG", defaultLogPath())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return &logger{}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return &logger{}
	}
	return &logger{f: f}
}

func (l *logger) Printf(format string, a ...any) {
	line := fmt.Sprintf("%s ", time.Now().Format("15:04:05.000")) + fmt.Sprintf(format, a...)
	if l.f != nil {
		fmt.Fprintln(l.f, line)
		return
	}
	fmt.Fprintln(os.Stderr, line)
}

func (l *logger) Close() {
	if l.f != nil {
		l.f.Close()
	}
}

// markActive 写活跃标记供外部空闲控制器判断。
// 沿用旧格式 "pid ts"，保持与既有 guard 脚本兼容。
func markActive(logf *logger) func() {
	path := os.Getenv("BRIDGE_MARK")
	if path == "" {
		return func() {}
	}
	line := fmt.Sprintf("%d %d\n", os.Getpid(), time.Now().Unix())
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return func() {}
	}
	f.WriteString(line)
	f.Close()
	return func() {
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var keep []byte
		for _, l := range splitLines(data) {
			if len(l) == 0 {
				continue
			}
			if hasPrefixPID(l, os.Getpid()) {
				continue
			}
			keep = append(keep, l...)
			keep = append(keep, '\n')
		}
		os.WriteFile(path, keep, 0o644)
	}
}

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

func hasPrefixPID(line []byte, pid int) bool {
	want := []byte(fmt.Sprintf("%d ", pid))
	if len(line) < len(want) {
		return false
	}
	for i := range want {
		if line[i] != want[i] {
			return false
		}
	}
	return true
}
