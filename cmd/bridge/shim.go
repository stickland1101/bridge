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
	"github.com/stickland1101/bridge/internal/sessionlog"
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

	// 会话生命周期事件：默认写到 ~/.local/state/bridge/sessions.jsonl，
	// 供 dash 的"失败事件"与"会话可视化"两个视图消费。BRIDGE_SESSIONS_FILE=0
	// 可显式关闭。cwd 只记 basename 之外的完整路径不含命令正文，避免泄密。
	sessPath := sessionlog.DefaultPath()
	if os.Getenv("BRIDGE_SESSIONS_FILE") == "0" {
		sessPath = ""
	} else if p := os.Getenv("BRIDGE_SESSIONS_FILE"); p != "" && p != "1" {
		sessPath = p
	}
	logf.sess = sessionlog.NewWriter(sessPath, sessionlog.NewSessionID(), "")
	logf.event(sessionlog.KindStart, "", "", 0, false)

	// stdin 必须从第一毫秒就开始读：codeg 拉起进程后立刻就会写第一条 prompt，
	// 而这里还要探测/推目录、同步会话文件（可能几十秒）。没人读 stdin 时
	// 内核管道只有 64KB，写满后对端 write 阻塞 —— 用户看到的就是"消息发不出去"。
	stdinBuf := newStdinBuffer(8 << 20)
	go stdinBuf.readFrom(os.Stdin)

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "/"
	}
	if logf.sess != nil {
		logf.sess.SetCwd(cwd)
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
		if !ensureRemoteDisk(ctx, c, b.Name, logf) {
			rt.Invalidate(b.Name)
			continue
		}
		start := time.Now()
		argv := append([]string(nil), baseArgv...)
		sessionRemotePath := ""
		if sessOK && sessPlan.Active() {
			res := prepareSession(ctx, c, sessPlan, cwd, remoteCwd, logf)
			switch {
			case res.abandon:
				// 会话文件已损坏且无法修复：丢掉恢复参数让 pi 新建会话。
				// 继续把坏文件传给 pi，它会直接 code=1 退出并打断 ACP 流。
				argv = append([]string{remoteBin}, sessionfile.StripSessionArgs(args)...)
			case res.remotePath != "":
				sessionRemotePath = res.remotePath
				argv = append([]string{remoteBin}, sessPlan.RemoteArgv(args, res.remotePath)...)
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
				event: func(kind, reason string, fail bool) {
					logf.event(kind, "", reason, 0, fail)
				},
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
			logf.event(sessionlog.KindRoute, b.Name, "", 0, false)
			logf.event(sessionlog.KindConnect, b.Name, "", 0, false)
			res := rp.run(ctx)
			if sessionRemotePath != "" {
				pullCtx, pullCancel := context.WithTimeout(context.Background(), 60*time.Second)
				finishSession(pullCtx, c, sessPlan, cwd, remoteCwd, sessionRemotePath, logf)
				pullCancel()
			}
			logf.Printf("SHIM-OUT backend=%s code=%d fallback=%v total_ms=%d", b.Name, res.Code, res.Fallback, time.Since(start).Milliseconds())
			if res.Fallback && fallback {
				// 网络不可恢复且此前无输出：安全回落本地，不会重复输出。
				logf.event(sessionlog.KindFallback, b.Name, "resume giveup", 0, true)
				execLocal(logf, localBin, args, stdinBuf)
			}
			if res.Fallback {
				logf.event(sessionlog.KindFallback, b.Name, "resume giveup (no local fallback)", 0, true)
			}
			logf.event(sessionlog.KindEnd, b.Name, "", res.Code, res.Code != 0)
			os.Exit(res.Code)
		}

		conn, err := c.Session(ctx, remoteCwd, argv)
		if err != nil {
			logf.Printf("DIAL-FAIL backend=%s err=%v", b.Name, err)
			logf.event(sessionlog.KindDisconnect, b.Name, "dial failed: "+err.Error(), 0, true)
			rt.Invalidate(b.Name)
			continue
		}
		logf.Printf("FORWARD backend=%s url=%s dial_ms=%d", b.Name, b.URL, time.Since(start).Milliseconds())
		logf.event(sessionlog.KindRoute, b.Name, "", 0, false)
		logf.event(sessionlog.KindConnect, b.Name, "", 0, false)
		code := pump(conn, stdinBuf, logf)
		if sessionRemotePath != "" {
			pullCtx, pullCancel := context.WithTimeout(context.Background(), 60*time.Second)
			finishSession(pullCtx, c, sessPlan, cwd, remoteCwd, sessionRemotePath, logf)
			pullCancel()
		}
		logf.Printf("SHIM-OUT backend=%s code=%d total_ms=%d", b.Name, code, time.Since(start).Milliseconds())
		logf.event(sessionlog.KindEnd, b.Name, "", code, code != 0)
		os.Exit(code)
	}

	// 零执行器（no-executor）：没有任何远端候选时，分流整体不生效，
	// 会话直接回落本地 agent——这是「未分流」的正常语义，不是故障。
	// 不唤醒、不启停、不等待（与 design §7.1 一致）。
	logf.Printf("NO-BACKEND no_executor=true not_offloaded=true fallback=%v", fallback)
	logf.event(sessionlog.KindFallback, "", "no executor", 0, false)
	if fallback {
		execLocal(logf, localBin, args, stdinBuf)
	}
	os.Exit(1)
}

// sessionSync 是 prepareSession 的结论。
type sessionSync struct {
	remotePath string // 可用的执行端会话路径；空表示沿用原始参数
	abandon    bool   // 会话文件已损坏且无法修复，必须丢弃恢复参数
}

// prepareSession 在转发前对齐本地与执行端的会话文件。
//
// 顺序：先看执行端是否已有更完整的版本（有则拉回本地），再把本地版本推上去。
// 两侧内容都要先过 sessionfile.Sanitize：pi 遇到非法会话文件会直接 code=1
// 退出（不是返回 RPC 错误），把坏文件递给它等于把会话打死。
func prepareSession(ctx context.Context, c *client.Client, plan sessionfile.Plan, cwd, remoteCwd string, logf *logger) sessionSync {
	remotePath := plan.RemotePath(remoteCwd)
	if remotePath == "" {
		return sessionSync{}
	}

	// JSONL 是追加写，行数比字节数更能反映"谁更新"（本地 cwd 路径通常更长）。
	// 只统计「合法行」，否则执行端的半截尾行会让它显得更完整。
	var localData []byte
	localOK := false
	localHadBytes := false
	localLines := 0
	if plan.HasLocal && plan.LocalPath != "" {
		if raw, err := os.ReadFile(plan.LocalPath); err == nil && len(raw) > 0 {
			localHadBytes = true
			if fixed, repaired, ok := sessionfile.Sanitize(raw); ok {
				localData, localOK = fixed, true
				if repaired {
					logf.Printf("SESSION-REPAIR-LOCAL bytes=%d->%d path=%s", len(raw), len(fixed), plan.LocalPath)
					if werr := sessionfile.WriteLocal(plan.LocalPath, fixed); werr != nil {
						logf.Printf("SESSION-REPAIR-LOCAL-ERR %v", werr)
					}
				}
			} else {
				logf.Printf("SESSION-LOCAL-INVALID bytes=%d path=%s", len(raw), plan.LocalPath)
			}
		}
	}
	if localOK {
		localLines = sessionfile.LineCount(localData)
	}

	// 执行端：只有 header 匹配预期 id 的内容才认。
	var remoteData []byte
	remoteOK := false
	remoteLines := 0
	remote, rerr := c.GetFile(ctx, remotePath)
	remoteHadBytes := rerr == nil && len(remote) > 0
	if remoteHadBytes {
		if h, ok := sessionfile.ReadHeader(remote); !ok {
			logf.Printf("SESSION-REMOTE-INVALID bytes=%d no_header path=%s", len(remote), remotePath)
		} else if plan.ExpectedID != "" && h.ID != plan.ExpectedID {
			logf.Printf("SESSION-REMOTE-ID-MISMATCH got=%s want=%s", h.ID, plan.ExpectedID)
		} else if fixed, repaired, ok := sessionfile.Sanitize(remote); ok {
			remoteData, remoteOK = fixed, true
			remoteLines = sessionfile.LineCount(fixed)
			if repaired {
				logf.Printf("SESSION-REMOTE-REPAIR bytes=%d->%d path=%s", len(remote), len(fixed), remotePath)
			}
		}
	}

	// 1) 执行端更完整：先拉回本地，避免用旧副本覆盖。
	if remoteOK && remoteLines > localLines {
		target := plan.LocalTarget(cwd, remotePath)
		data := remoteData
		if rewritten, ok := sessionfile.RewriteHeaderCwd(remoteData, cwd); ok {
			data = rewritten
		}
		if werr := sessionfile.WriteLocal(target, data); werr != nil {
			logf.Printf("SESSION-PULL-PRE-ERR %v", werr)
		} else {
			logf.Printf("SESSION-PULL-PRE ok lines=%d -> %s", remoteLines, target)
			localData, localOK, localLines = data, true, remoteLines
		}
	}

	// 2) 本地可用且不落后（或执行端根本没有/不可用）：推上去。
	if localOK && (!remoteOK || localLines > remoteLines) {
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
		return sessionSync{remotePath: remotePath}
	}
	if localOK && remoteOK {
		logf.Printf("SESSION-PUSH-SKIP in_sync lines=%d", localLines)
		return sessionSync{remotePath: remotePath}
	}
	if remoteOK {
		// 本地没有内容但执行端有：直接用执行端的，结束时会拉回。
		return sessionSync{remotePath: remotePath}
	}

	// 3) 两侧都没有内容：把路径交给 pi，它会就地新建（保持原行为）。
	if !localHadBytes && !remoteHadBytes {
		return sessionSync{remotePath: remotePath}
	}

	// 4) 有内容但都不可用：交给 pi 只会 code=1 退出，改为新建会话并隔离残骸。
	logf.Printf("SESSION-ABANDON no_usable_file remote=%s local=%q", remotePath, plan.LocalPath)
	quarantineSessionFile(plan.LocalPath, logf)
	return sessionSync{abandon: true}
}

// 磁盘阈值：低于 warn 先尝试回收，低于 hard 直接拒绝在该后端开会话。
const (
	diskWarnMB = 128
	diskHardMB = 32
)

// ensureRemoteDisk 在开会话前确认执行端「会话 HOME 分区」还有空间。
//
// 容器里 HOME=/tmp 是 tmpfs，pi 的会话文件就写在那里。写满时 pi 会以
// ENOSPC 退出（code=1），codeg 侧只表现为「空回复」——2026-11-19 那次
// 连点 8 次合并全部失败就是这个原因，排查成本极高。
// 这里先回收可再生内容，仍然不足就跳过该后端：宁可降级到本地/下一个后端，
// 也不要产出空回复。
func ensureRemoteDisk(ctx context.Context, c *client.Client, backend string, logf *logger) bool {
	si := c.SysInfo(ctx)
	if !si.OK || si.HomeTotal == 0 {
		return true // 拿不到画像就不拦，保持原行为
	}
	if si.HomeFree >= diskWarnMB {
		return true
	}
	logf.Printf("DISK-LOW backend=%s path=%s free=%dMB used=%.1f%%", backend, si.HomePath, si.HomeFree, si.HomeUsedP)
	cleanupRemoteDisk(ctx, c, logf)
	si = c.SysInfo(ctx)
	if !si.OK || si.HomeTotal == 0 {
		return true
	}
	if si.HomeFree < diskHardMB {
		logf.Printf("SESSION-REFUSE-DISK backend=%s path=%s free=%dMB (<%dMB)", backend, si.HomePath, si.HomeFree, diskHardMB)
		return false
	}
	logf.Printf("DISK-RECLAIMED backend=%s free=%dMB", backend, si.HomeFree)
	return true
}

// cleanupRemoteDisk 回收执行端 HOME 里可再生的内容（缓存/旧日志/0 字节会话残骸）。
func cleanupRemoteDisk(ctx context.Context, c *client.Client, logf *logger) {
	const script = `rm -rf /tmp/.cache/pip /tmp/.cache/node-gyp /tmp/.npm/_cacache 2>/dev/null
find /tmp -maxdepth 1 -name 'pi-bash-*.log' -mmin +30 -delete 2>/dev/null
find /tmp/.pi/agent/sessions -name '*.jsonl' -size 0 -delete 2>/dev/null
true`
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Cwd 必须落在后端允许的根目录内，否则服务端直接 403。
	code, err := c.Exec(cctx, client.ExecReq{Argv: []string{"sh", "-c", script}, Cwd: "/tmp", TimeoutS: 25}, nil)
	if err != nil {
		logf.Printf("DISK-CLEANUP-FAIL err=%v", err)
		return
	}
	logf.Printf("DISK-CLEANUP ok code=%d", code)
}

// quarantineSessionFile 把不可用的本地会话文件挪出 sessions 目录。
//
// 留在原地会被 --continue / 按 id 查找再次选中，形成「坏文件 → 崩溃 →
// 又生成坏文件」的循环，所以必须移走，而不是只记日志。
func quarantineSessionFile(path string, logf *logger) {
	if path == "" {
		return
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return
	}
	home := os.Getenv("HOME")
	if home == "" {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	if home == "" {
		return
	}
	dir := filepath.Join(home, ".local", "state", "bridge", "quarantine")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		logf.Printf("SESSION-QUARANTINE-ERR %v", err)
		return
	}
	dst := filepath.Join(dir, fmt.Sprintf("%s.%d", filepath.Base(path), time.Now().Unix()))
	if err := os.Rename(path, dst); err != nil {
		logf.Printf("SESSION-QUARANTINE-ERR %v", err)
		return
	}
	logf.Printf("SESSION-QUARANTINE -> %s", dst)
}

// finishSession 在会话结束后把执行端的最新文件拉回本地。
//
// header 里的 session id 与预期不符时放弃，防止把别的会话内容覆盖到已有历史上；
// 内容非法时同样放弃，避免把坏文件带回控制面。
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
	fixed, repaired, ok := sessionfile.Sanitize(data)
	if !ok {
		logf.Printf("SESSION-PULL-SKIP invalid bytes=%d", len(data))
		return
	}
	if repaired {
		logf.Printf("SESSION-PULL-REPAIR bytes=%d->%d", len(data), len(fixed))
	}
	target := plan.LocalTarget(cwd, remotePath)
	payload := fixed
	if rewritten, ok := sessionfile.RewriteHeaderCwd(fixed, cwd); ok {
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
			logf.event(sessionlog.KindDisconnect, "", "ws read: "+err.Error(), 0, true)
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
// ensurePiAuth 把控制面的 pi 配置（auth.json / models.json）同步到执行端。
//
// 判据必须是「内容是否一致」而不是「目录里条目够不够」：后者只在首次部署时
// 成立，之后控制面改了模型配置（例如补 compat 字段）执行端永远拿不到旧副本，
// 表现为配置改完不生效、只能手工 docker cp。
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
	remoteDir := envOr("BRIDGE_REMOTE_AGENT_DIR", "/tmp/.pi/agent")
	files := []string{"auth.json", "models.json"}

	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(home, ".pi", "agent", name))
		if err != nil {
			continue
		}
		if cur, gerr := c.GetFile(ctx, remoteDir+"/"+name); gerr == nil && bytes.Equal(cur, data) {
			continue
		}
		if err := c.PutFile(ctx, remoteDir, name, data, 0o600); err != nil {
			logf.Printf("AUTH-PUSH-ERR %s: %v", name, err)
			return
		}
		logf.Printf("AUTH-PUSH %s bytes=%d", name, len(data))
	}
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
type logger struct {
	f    *os.File
	sess *sessionlog.Writer // 会话事件写入器（可选，nil-safe）
}

// event 记一条会话生命周期事件。Writer 为 nil 时是 no-op。
func (l *logger) event(kind, backend, reason string, code int, fail bool) {
	if l == nil {
		return
	}
	l.sess.Emit(kind, backend, reason, code, fail)
}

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
