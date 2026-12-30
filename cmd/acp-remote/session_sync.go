package main

// 会话状态持续同步（ROOTFIX-L3）。
//
// 背景：acp-remote 只是 codeg 与远端 pi-acp 之间的透明代理，会话的“真相”
// 一直只存在执行端的 JSONL 里。Colab 租约被回收时，那份 JSONL 随 runtime
// 一起消失，控制面没有完整副本，于是同一条 ACP 会话既无法迁移也无法恢复。
//
// 本文件做两件事：
//
//  1. 会话存活期间增量拉取远端 pi 会话文件（20s 一次 + 每个 turn_end 之后
//     + 每次断线接回之后），写入控制面会话仓（sessionfile.Puller）；
//  2. 同一周期抓一份 git 状态快照（HEAD + 未提交 diff），迁移时用它对齐
//     目标租约的工作区。
//
// 失败只记日志、下个周期重试：同步是旁路，绝不能因为它把会话弄死。

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/blobcaswire"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
	"github.com/stickland1101/bridge/internal/sessionfile"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/transcriptz"
)

// sessionSyncInterval 是存活期间的同步周期（spec：20s）。
const sessionSyncInterval = 20 * time.Second

// sessionSyncTimeout 是单次同步（拉文件 + git 快照）的超时。
const sessionSyncTimeout = 30 * time.Second

// remoteReader 把执行端 client 适配成 sessionfile.RemoteReader。
type remoteReader struct{ c *client.Client }

func (rr remoteReader) ReadFrom(ctx context.Context, path string, off int64) ([]byte, bool, error) {
	data, supported, err := rr.c.GetFileFrom(ctx, path, off)
	if !supported && err == nil {
		return nil, false, nil
	}
	return data, true, err
}

func (rr remoteReader) ReadAll(ctx context.Context, path string) ([]byte, error) {
	return rr.c.GetFile(ctx, path)
}

func (rr remoteReader) ReadFromSized(ctx context.Context, path string, off int64) ([]byte, int64, bool, error) {
	data, size, supported, err := rr.c.GetFileFromSized(ctx, path, off)
	if !supported && err == nil {
		return nil, -1, false, nil
	}
	return data, size, true, err
}

// transcriptIncrementalMode: BRIDGE_TRANSCRIPT_INCREMENTAL=off|shadow|on，
// 默认 shadow（只计量 would-save/轮转标记，拉取行为不变）；on 才落游标+
// 轮转回退。非法值按 shadow。
func transcriptIncrementalMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_TRANSCRIPT_INCREMENTAL"))) {
	case "off", "0", "false":
		return "off"
	case "on", "1", "true":
		return "on"
	default:
		return "shadow"
	}
}

// sessionSyncer 是一条 ACP 会话的持续同步器。
type sessionSyncer struct {
	r         *acpRunner
	sid       string
	localPath string

	mu     sync.Mutex
	puller *sessionfile.Puller
	// pullMu 串行化 Puller 的全部字段访问（Pull 在同步 worker 里跑，
	// rebind/push 在迁移/绑定路径上跑）。以前靠 s.mu 保护 puller 指针，
	// 但 s.mu 不覆盖 Pull 本身，于是 rebind 的 Reset 与 Pull 的 off/remote
	// 读写并发（-race 实测数据竞争）。doc: internal/sessionfile 也写明
	// 「并发调用由调用方串行化」，这里就是那个调用方。
	pullMu     sync.Mutex
	remotePath string
	root       string // 远端 sessions 根（来自执行端 health）
	lastGit    *gitSnapshot
	missing    bool // 远端文件还没出现（pi 尚未落盘），避免每轮都刷日志
	// lastTruncOut 是上次已记日志的截断输出字节数，避免每轮重复刷同一份累计值。
	lastTruncOut int64
	// 远端隔离目录快照的节流状态（默认 90s，BRIDGE_SESSION_GIT_INTERVAL 可调）。
	lastRemoteGitAt   time.Time
	remoteGitInterval time.Duration
	// 周期 checkpoint 自动推支节流（默认 10m，BRIDGE_CHECKPOINT_PUSH_INTERVAL 可调；0=关）。
	lastCheckpointPushAt   time.Time
	checkpointPushInterval time.Duration

	// runMu 序列化一轮同步。syncOnce 有三个触发源（ticker、turn_end 行、
	// 迁移后的立即同步），Puller 的增量偏移不是并发安全的：两条协程同时
	// Pull 会对 remote/off 读写竞态（-race 可稳定复现），也会把同一段字节
	// 合并两次。只在“一轮同步”粒度串行，不阻塞派发路径。
	runMu sync.Mutex

	stopOnce sync.Once
	stopc    chan struct{}
	wg       sync.WaitGroup
}

// startSessionSync 为一条会话启动持续同步（幂等：同一 sid 只启一次）。
// transcriptToolMax 返回工具结果落盘阈值及其来源。默认 0 = 不限：
// 代码里不写估算帽，只有运维显式给 env 才设正值（并带来源与复审触发）。
func transcriptToolMax() (int, string) {
	v := strings.TrimSpace(os.Getenv("BRIDGE_TRANSCRIPT_MAX_TOOL_BYTES"))
	if v == "" {
		return 0, "default:0=unlimited"
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, "default:0=unlimited (invalid BRIDGE_TRANSCRIPT_MAX_TOOL_BYTES ignored)"
	}
	return n, "env:BRIDGE_TRANSCRIPT_MAX_TOOL_BYTES"
}

// transcriptFullPullIntervalFromEnv 读全量 fallback 降频间隔：
// BRIDGE_TRANSCRIPT_FULL_PULL_INTERVAL（Go duration 或纯秒数；"0"=关
// 降频逃生；缺省/非法=0 交 Puller 用 DefaultFullPullInterval）。
func transcriptFullPullIntervalFromEnv(getenv func(string) string) time.Duration {
	v := strings.TrimSpace(getenv("BRIDGE_TRANSCRIPT_FULL_PULL_INTERVAL"))
	if v == "" {
		return 0
	}
	if v == "0" {
		return -1
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return 0
}

// transcriptToolBreaker 返回实测熔断阈值及其来源。默认 0 = 关：
// 熔断值必须来自实测/显式配置，不能由代码估算。
func transcriptToolBreaker() (int64, string) {
	v := strings.TrimSpace(os.Getenv("BRIDGE_TRANSCRIPT_TOOL_BREAKER_BYTES"))
	if v == "" {
		return 0, ""
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, ""
	}
	return n, "env:BRIDGE_TRANSCRIPT_TOOL_BREAKER_BYTES"
}

// termDisplayPolicyFromEnv 读取工具结果显示面的限流策略。
//
// 默认 0=不限/关；只有显式 env 才设正值，并记录来源与复审触发点。
// 代码里不写估算帽：BRIDGE_TOOL_RESULT_MAX_BYTES 由运维按实测给出，
// BRIDGE_TOOL_RESULT_BREAKER_BYTES 是实测熔断值。
func termDisplayPolicyFromEnv() *sessionclient.TermDisplayPolicy {
	pol := sessionclient.DefaultTermDisplayPolicy()
	if v := strings.TrimSpace(os.Getenv("BRIDGE_TOOL_RESULT_MAX_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			pol.MaxInjectBytes = sessionclient.ByteLimit{
				Bytes: n, Source: "env:BRIDGE_TOOL_RESULT_MAX_BYTES", ReviewAt: n,
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_TOOL_RESULT_BREAKER_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			pol.BreakerBytes = sessionclient.ByteLimit{
				Bytes: n, Source: "env:BRIDGE_TOOL_RESULT_BREAKER_BYTES", ReviewAt: n,
			}
		}
	}
	return &pol
}

func (r *acpRunner) startSessionSync(sid string) *sessionSyncer {
	if sid == "" {
		return nil
	}
	r.syncMu.Lock()
	if r.syncer != nil && r.syncer.sid == sid {
		s := r.syncer
		r.syncMu.Unlock()
		return s
	}
	old := r.syncer
	local := sessionfile.FindByID(sid, r.cfg.localCwd, "", true)
	if local == "" {
		// 控制面还没有副本：pi 的命名是 <ts>_<sid>.jsonl，先用时间戳占位，
		// 拉到内容后再按 header 对齐（header id 与 sid 一致，不会串会话）。
		local = filepath.Join(sessionfile.DefaultDir(r.cfg.localCwd),
			fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), sid))
	}
	puller := &sessionfile.Puller{LocalPath: local, LocalCwd: r.cfg.localCwd, MaxBytes: 32 << 20,
		FullPullInterval: transcriptFullPullIntervalFromEnv(os.Getenv), IncrementalMode: transcriptIncrementalMode()}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_TRANSCRIPT_ZSTD"))); v == "1" || v == "on" || v == "true" {
		puller.Zstd = true
		if v := strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_TRANSCRIPT_PLAINTEXT"))); !(v == "0" || v == "off" || v == "false") {
			puller.KeepPlaintext = true
		}
		maxTool, maxSource := transcriptToolMax()
		breaker, breakerSource := transcriptToolBreaker()
		// blob-cas 转录接线（BRIDGE_BLOB_CAS 默认 off；shadow/on 无 root
		// 时 FromEnv 报错——记日志并保持关闭，绝不静默抽到未知目录）。
		if bw, berr := blobcaswire.FromEnv(nil); berr != nil {
			r.logf("BLOB-CAS-CONFIG-ERR sid=%s err=%v (wiring stays off)", sid, berr)
		} else if bw.Mode() != blobcaswire.Off || bw.Root() != "" {
			puller.BlobCAS = bw
			r.logf("BLOB-CAS-WIRE sid=%s mode=%s root=%s", sid, bw.Mode(), bw.Root())
		}
		puller.Truncate = &transcriptz.TruncateConfig{
			MaxBytes: maxTool, MaxBytesSource: maxSource, ReviewAtBytes: int64(maxTool),
			BreakerBytes: breaker, BreakerSource: breakerSource,
			ArtifactDir: filepath.Join(filepath.Dir(local), "artifacts"),
			// 工具结果已在 acp-remote pump 出口做过结构化 cap（16KiB/8KiB/
			// read 64KiB），信封带自己的 artifact。这里把信封标记成 marker，
			// 避免转录持久化面对同一条结果再做一次不一致的 8KiB 截断。
			MarkerTokens: []string{"-DONE", "MARKER", "SMOKE", "bridge truncated"},
		}
	}
	s := &sessionSyncer{
		r: r, sid: sid, localPath: local,
		puller: puller,
		stopc:  make(chan struct{}),
	}
	r.syncer = s
	// 首回合内死亡（conv 1816）时执行端可能还没写出会话文件，20s 定时器
	// 也还没到点。会话一建立就落一份 header 副本，push-session 永远有文件
	// 可推；随后立刻拉一次，远端已经落盘的部分不必等第一个 tick。
	if created, err := s.ensureBootstrap(); err != nil {
		r.logf("SESSION-SYNC-BOOTSTRAP-ERR sid=%s err=%v", sid, err)
	} else if created {
		r.logf("SESSION-SYNC-BOOTSTRAP sid=%s local=%s（首回合死亡兜底）", sid, local)
	}
	s.wg.Add(1)
	go s.loop()
	go s.syncOnce("start")
	r.logf("SESSION-SYNC-START sid=%s local=%s interval=%s", sid, local, sessionSyncInterval)
	r.syncMu.Unlock()
	if old != nil {
		// 旧同步器的 loop 可能正卡在 syncOnce（runMu/pullMu）；stop 的
		// wg.Wait 不能放在 syncMu 内，否则换会话、session/load 与泵热路径
		// 的 currentSyncer 都会被这条无界等待串行拖死。异步收尾，stop 自身
		// 有超时兜底。
		go old.stop()
	}
	return s
}

// ensureBootstrap 保证控制面至少有一份 header 合法的会话文件。
// 返回 created=true 表示本次新建了空会话（不是从远端拉到的内容）。
func (s *sessionSyncer) ensureBootstrap() (bool, error) {
	s.mu.Lock()
	local := s.localPath
	s.mu.Unlock()
	if local == "" {
		return false, fmt.Errorf("empty local session path")
	}
	data, err := os.ReadFile(local)
	if err == nil && len(data) > 0 {
		if id := sessionfile.HeaderID(data); id != "" && id != s.sid {
			return false, fmt.Errorf("本地会话文件 header id=%s 与 sid=%s 不一致", id, s.sid)
		}
		return false, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	cwd := ""
	if s.r != nil && s.r.cfg != nil {
		cwd = s.r.cfg.remoteCwd
		if cwd == "" {
			cwd = s.r.cfg.localCwd
		}
	}
	if err := sessionfile.WriteLocal(local, sessionfile.HeaderLine(s.sid, cwd, time.Now())); err != nil {
		return false, err
	}
	return true, nil
}

// forceBootstrap 把同 sid 的空会话直接写到目标租约（session/load 降级兜底）。
//
// 与 ensureBootstrap 的区别：ensureBootstrap 只在控制面“没有副本”时补 header；
// 这里是有副本但目标端 load 不了（超时 / 参数错误 / adapter 错误），必须给
// 新 adapter 一份能立刻建会话的文件，再由 resume-inject 重放最后一条
// user prompt。header id 保持原 sid，codeg 侧 ACP 会话不断。
//
// 只写远端，**绝不覆写控制面本地副本**：那里是完整 transcript，pull 游标
// 也按它的长度算；覆写会把历史丢掉、还会把游标搞乱。
func (s *sessionSyncer) forceBootstrap(ctx context.Context, c *client.Client, remoteCwd string) (string, error) {
	if s.sid == "" {
		return "", fmt.Errorf("empty session id")
	}
	hdr := sessionfile.HeaderLine(s.sid, remoteCwd, time.Now())
	return s.pushData(ctx, c, remoteCwd, []byte(hdr))
}

func (r *acpRunner) stopSessionSync() {
	r.syncMu.Lock()
	s := r.syncer
	r.syncer = nil
	r.syncMu.Unlock()
	if s != nil {
		s.stop()
	}
}

const sessionSyncStopTimeout = 5 * time.Second

func (s *sessionSyncer) stop() {
	s.stopOnce.Do(func() { close(s.stopc) })
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(sessionSyncStopTimeout):
		if s.r != nil {
			s.r.logf("SESSION-SYNC-STOP-TIMEOUT sid=%s timeout=%s", s.sid, sessionSyncStopTimeout)
		}
	}
}

func (s *sessionSyncer) loop() {
	defer s.wg.Done()
	t := time.NewTicker(sessionSyncInterval)
	defer t.Stop()
	for {
		select {
		case <-s.stopc:
			return
		case <-t.C:
			s.syncOnce("tick")
		}
	}
}

// syncOnce 做一轮同步：拉会话文件 + git 快照。所有失败只记日志。
func (s *sessionSyncer) syncOnce(reason string) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	c := s.r.activeClient.Load()
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionSyncTimeout)
	defer cancel()
	s.pull(ctx, c, reason)
	s.gitSync(ctx, c, reason)
}

// pull 增量拉取远端会话文件并合并进控制面会话仓。
func (s *sessionSyncer) pull(ctx context.Context, c *client.Client, reason string) {
	if s.sid == "" {
		return
	}
	ctx = client.WithStreamKind(ctx, client.StreamKindSessionSync)
	remote := s.remotePathFor(ctx, c, false)
	if remote == "" {
		return
	}
	s.mu.Lock()
	p := s.puller
	s.mu.Unlock()
	if p == nil {
		return
	}
	s.pullMu.Lock()
	res, err := p.Pull(ctx, remoteReader{c}, remote)
	st := p.TruncateStats()
	logTrunc := st.OutBytes != s.lastTruncOut && (st.Truncated > 0 || st.Deduped > 0 || st.BreakerTrips > 0)
	s.lastTruncOut = st.OutBytes
	s.pullMu.Unlock()
	if err != nil {
		s.r.logf("SESSION-SYNC-ERR sid=%s reason=%s err=%v", s.sid, reason, err)
		return
	}
	if logTrunc {
		s.r.logf("SESSION-SYNC-TRUNC sid=%s reason=%s truncated=%d deduped=%d delta=%d breaker=%d omitted=%d tool_in=%d tool_out=%d saved=%d review_needed=%t",
			s.sid, reason, st.Truncated, st.Deduped, st.Delta, st.BreakerTrips, st.OmittedBytes,
			st.ToolInBytes, st.ToolOutBytes, st.SavedBytes(), st.ReviewNeeded)
	}
	if res.Fallback && !res.FallbackSkipped {
		// 全量 fallback 机器行：定型旧执行端是否在触发全量拉、降频
		// 跳过多少轮、全量实际传多少（full_bytes）vs 新增多少。
		s.r.logf("SESSION-SYNC-FALLBACK sid=%s reason=%s full_bytes=%d new_bytes=%d skipped=%d hash=%s wrote=%t",
			s.sid, reason, res.FullBytes, res.NewBytes, res.FallbackSkips, short12(res.FallbackHash), res.Wrote)
	}
	if res.FallbackFull || res.Rotated || res.CursorRestored {
		s.r.logf("SESSION-SYNC-METER sid=%s reason=%s transferred=%d remote_size=%d saved=%d fallback_full=%t rotated=%t cursor_restored=%t mode=%s",
			s.sid, reason, res.TransferredBytes, res.RemoteSize, res.SavedBytes, res.FallbackFull, res.Rotated, res.CursorRestored, transcriptIncrementalMode())
	}
	if !res.Wrote {
		return
	}
	s.r.logf("SESSION-SYNC sid=%s reason=%s lines=%d new_bytes=%d action=%s offset=%d transferred=%d saved=%d",
		s.sid, reason, res.Lines, res.NewBytes, res.Action, res.Offset, res.TransferredBytes, res.SavedBytes)
	s.r.sessionEvent(sessionlog.KindHeartbeat, fmt.Sprintf("sync reason=%s lines=%d", reason, res.Lines), false)
}

// remotePathFor 解析（并缓存）远端会话文件路径。
//
// pi 由自己决定文件名（<ts>_<sid>.jsonl），所以只能先在远端 sessions 根下
// 找一遍；找到后缓存，后续同步直接用 offset 增量拉。force=true 时重找
// （迁移到新租约、或远端文件被轮换）。
func (s *sessionSyncer) remotePathFor(ctx context.Context, c *client.Client, force bool) string {
	s.mu.Lock()
	if !force && s.remotePath != "" {
		p := s.remotePath
		s.mu.Unlock()
		return p
	}
	root := s.root
	missing := s.missing
	s.mu.Unlock()

	if root == "" || force {
		root = remoteSessionsRoot(ctx, c)
	}
	if root == "" {
		return ""
	}
	script := `d="$1"; id="$2"; [ -d "$d" ] || exit 0
find "$d" -maxdepth 3 -type f \( -name "*_$id.jsonl" -o -name "$id.jsonl" \) -print 2>/dev/null | head -n 1`
	var out strings.Builder
	ectx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	code, err := c.Exec(ectx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", script, "sh", root, s.sid}, Cwd: "/tmp", TimeoutS: 20,
	}, func(ev client.Event) {
		if ev.T == "out" {
			out.Write(ev.Bytes())
		}
	})
	if err != nil || code != 0 {
		s.r.logf("SESSION-SYNC-FIND-ERR sid=%s root=%s code=%d err=%v", s.sid, root, code, err)
		return ""
	}
	p := strings.TrimSpace(out.String())
	if i := strings.IndexByte(p, '\n'); i >= 0 {
		p = strings.TrimSpace(p[:i])
	}
	s.mu.Lock()
	s.root = root
	if p != "" {
		s.remotePath, s.missing = p, false
	} else if !missing {
		s.missing = true
		s.r.logf("SESSION-SYNC-PENDING sid=%s root=%s（远端会话文件尚未出现）", s.sid, root)
	}
	s.mu.Unlock()
	return p
}

// pushSession 把控制面会话文件写到目标租约，返回远端路径。
//
// 迁移前调用：新租约上的 pi 用 session/load 恢复这条会话，文件必须落在
// 它的 sessions 根下、header id 必须等于 ACP sessionId。
func (s *sessionSyncer) pushSession(ctx context.Context, c *client.Client, remoteCwd string) (string, bool, error) {
	return s.pushSessionForLoad(ctx, c, remoteCwd, false)
}

func (s *sessionSyncer) pushSessionForLoad(ctx context.Context, c *client.Client, remoteCwd string, requireSaved bool) (string, bool, error) {
	s.mu.Lock()
	p := s.puller
	s.mu.Unlock()
	if p == nil {
		return "", false, fmt.Errorf("no puller")
	}
	s.pullMu.Lock()
	defer s.pullMu.Unlock()
	degraded := false
	data, ok := p.ForPush(remoteCwd)
	if !ok {
		if requireSaved {
			return "", false, fmt.Errorf("stdin offset gap requires a saved session")
		}
		// conv 1816：首回合内死亡，控制面没有副本。不能直接 budget_exhausted
		// -> cancelled；先补一份空会话（同 sid），迁移后由调用方重放/继续
		// 那个被打断的 prompt。
		created, err := s.ensureBootstrap()
		if err != nil {
			return "", false, fmt.Errorf("控制面没有可用的会话文件: %w", err)
		}
		degraded = created
		if data, ok = p.ForPush(remoteCwd); !ok {
			return "", false, fmt.Errorf("控制面没有可用的会话文件")
		}
	}
	root := remoteSessionsRoot(ctx, c)
	if root == "" {
		root = sessionfile.RemoteSessionsRoot()
	}
	remote, err := s.putSessionFile(ctx, c, remoteCwd, root, data)
	if err != nil {
		return "", degraded, err
	}
	return remote, degraded, nil
}

// putSessionFile 把 data 写到目标租约的 sessions 根下（文件名沿用本地名）。
//
// 写完重置拉取游标并缓存远端路径：新租约上这是一份新文件。
// 调用方须持 s.pullMu（pushSession / pushData 已持）。
func (s *sessionSyncer) putSessionFile(ctx context.Context, c *client.Client, remoteCwd, root string, data []byte) (string, error) {
	ctx = client.WithStreamKind(ctx, client.StreamKindPush)
	dir := filepath.Join(root, sessionfile.EncodeCwd(remoteCwd))
	name := filepath.Base(s.localPath)
	if name == "." || name == "/" || name == "" {
		name = fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), s.sid)
	}
	if err := ensureRemoteDir(ctx, c, dir); err != nil {
		return "", err
	}
	if err := c.PutFile(ctx, dir, name, data, 0o644); err != nil {
		return "", err
	}
	remote := filepath.Join(dir, name)
	s.mu.Lock()
	s.remotePath, s.root, s.missing = remote, root, false
	if s.puller != nil {
		s.puller.Reset()
	}
	s.mu.Unlock()
	return remote, nil
}

// pushData 把指定内容写到目标租约（不读控制面副本，用于降级空会话）。
func (s *sessionSyncer) pushData(ctx context.Context, c *client.Client, remoteCwd string, data []byte) (string, error) {
	if c == nil {
		return "", fmt.Errorf("no client")
	}
	s.pullMu.Lock()
	defer s.pullMu.Unlock()
	root := remoteSessionsRoot(ctx, c)
	if root == "" {
		root = sessionfile.RemoteSessionsRoot()
	}
	return s.putSessionFile(ctx, c, remoteCwd, root, data)
}

// gitSnapshot 是一次 git 状态抓取的结果。
type gitSnapshot struct {
	Head      string `json:"head"`
	Branch    string `json:"branch"`
	Dirty     bool   `json:"dirty"`
	DiffStat  string `json:"diff_stat,omitempty"`
	Diff      string `json:"diff,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Untracked 是未被忽略的未跟踪文件清单（LEASE-MIGRATION-WORK-1808）。
	// `git diff HEAD` 看不到这类文件，以前快照对它们完全无声；迁移时要把
	// 清单导出到新租约，未跟踪内容本身仍只随工作区同步（见
	// migrate_preserve.go 文件头）。
	Untracked          []string `json:"untracked,omitempty"`
	UntrackedTruncated bool     `json:"untracked_truncated,omitempty"`
	At                 int64    `json:"at"`
	// 以下为周期远端快照（session_git_snapshot.go）扩展字段；旧单仓字段
	// 仍保留并取第一个仓库，兼容既有测试/读取方。
	Version           int               `json:"version,omitempty"`
	SID               string            `json:"sid,omitempty"`
	Trace             string            `json:"trace,omitempty"`
	Root              string            `json:"root,omitempty"`
	Source            string            `json:"source,omitempty"`
	Dirs              []string          `json:"dirs,omitempty"`
	Repos             []snapshotRepo    `json:"repos,omitempty"`
	UntrackedContents []snapshotFile    `json:"untracked_contents,omitempty"`
	Skipped           []snapshotSkipped `json:"skipped,omitempty"`
	Warnings          []string          `json:"warnings,omitempty"`
	// 周期 checkpoint 自动推支（主仓库兼容字段；每仓库另见 Repos[].checkpoint_*）。
	CheckpointRef         string `json:"checkpoint_ref,omitempty"`
	CheckpointCommit      string `json:"checkpoint_commit,omitempty"`
	CheckpointAt          int64  `json:"checkpoint_at,omitempty"`
	CheckpointFingerprint string `json:"checkpoint_fingerprint,omitempty"`
}

const gitSnapshotMaxDiff = 256 << 10

// captureGit 抓取 dir 的 HEAD + 未提交改动快照（best-effort，5s 超时）。
func captureGit(dir string) *gitSnapshot {
	if dir == "" {
		return nil
	}
	gitOut := func(args ...string) (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return "", false
		}
		return out.String(), true
	}
	head, ok := gitOut("rev-parse", "HEAD")
	if !ok {
		return nil
	}
	snap := &gitSnapshot{Head: strings.TrimSpace(head), At: time.Now().Unix()}
	if b, ok := gitOut("rev-parse", "--abbrev-ref", "HEAD"); ok {
		snap.Branch = strings.TrimSpace(b)
	}
	if st, ok := gitOut("status", "--porcelain"); ok {
		snap.Dirty = strings.TrimSpace(st) != ""
	}
	// 用 diff HEAD：同时覆盖已暂存与未暂存改动（迁移时两处都要带上）。
	if stat, ok := gitOut("diff", "HEAD", "--stat"); ok {
		snap.DiffStat = strings.TrimSpace(stat)
	}
	if diff, ok := gitOut("diff", "HEAD"); ok && snap.Dirty {
		if len(diff) > gitSnapshotMaxDiff {
			diff = diff[:gitSnapshotMaxDiff]
			snap.Truncated = true
		}
		snap.Diff = diff
	}
	// 未跟踪清单：diff HEAD 不覆盖；用 ls-files --others --exclude-standard
	// 按文件列出（status --porcelain 会把未跟踪目录折叠成一条，迁移侧
	// 需要可核对的路径）。条数封顶防巨型仓库把快照撑爆。
	if out, ok := gitOut("ls-files", "--others", "--exclude-standard"); ok {
		snap.Untracked, snap.UntrackedTruncated = parseUntrackedOutput(out, maxPreservedUntracked)
		if len(snap.Untracked) > 0 {
			snap.Dirty = true
		}
	}
	return snap
}

// gitSync 每个同步周期抓一次 git 状态；有变化时落盘 + 记事件。
//
// 远端优先：通过当前租约 executor API 抓本会话隔离目录（/tmp/lane-*、
// /work/*-* 等，发现规则复用 migrate_preserve_source），按
// remoteGitInterval（默认 90s）节流；本地 captureGit 仅作兼容兜底（生产
// 控制面 localCwd=/tmp 不是 git 仓库，旧路径只会 nil）。远端失败只记日志，
// 绝不向 syncOnce/pull 抛错，也不影响会话存活。
func (s *sessionSyncer) gitSync(ctx context.Context, c *client.Client, reason string) {
	if s.r == nil || s.r.cfg == nil {
		return
	}
	interval := s.remoteGitInterval
	if interval <= 0 {
		interval = sessionGitIntervalFromEnv(os.Getenv)
	}
	now := time.Now()
	s.mu.Lock()
	due := c != nil && (s.lastRemoteGitAt.IsZero() || now.Sub(s.lastRemoteGitAt) >= interval)
	s.mu.Unlock()
	if due {
		// 独立超时：会话文件 pull 已经用掉同一轮 30s 预算时仍尽量抓完；
		// 失败只记日志，下个周期重试。
		gctx, cancel := context.WithTimeout(
			client.WithStreamKind(context.Background(), client.StreamKindSessionSync),
			remoteGitSnapshotTimeout)
		// hash-only 上限：prev 超过 sessionGitHashOnlyMaxAge 未全量核对
		// 时强制全量（兜未跟踪文件同 size+mtime 内容变更的盲区）。
		s.mu.Lock()
		prev := s.lastGit
		if prev != nil && time.Since(time.Unix(prev.At, 0)) > sessionGitHashOnlyMaxAge {
			prev = nil
		}
		s.mu.Unlock()
		snap, err := captureRemoteGitSnapshotPrev(gctx, c, s.r.cfg.trace, s.sid,
			explicitPreserveDirs(s.r.envPairs), s.r.startedAt, prev)
		cancel()
		s.mu.Lock()
		s.lastRemoteGitAt = time.Now()
		s.mu.Unlock()
		switch {
		case err != nil:
			s.r.logf("SESSION-GIT-REMOTE-ERR sid=%s reason=%s err=%v", s.sid, reason, err)
		case snap == nil:
			s.r.logf("SESSION-GIT-REMOTE-EMPTY sid=%s reason=%s（尚未发现本会话隔离目录，下周期重试）", s.sid, reason)
		default:
			if n, saved, hash := hashOnlySummary(snap); n > 0 {
				s.r.logf("SESSION-GIT-HASHONLY sid=%s reason=%s repos=%d hash=%s saved_est=%d",
					s.sid, reason, n, short12(hash), saved)
			}
			// dirty 快照先在周期内自动推 checkpoint 分支，再落控制面快照。
			s.maybePushCheckpoint(c, snap, reason)
			// 节流周期从整轮（含 checkpoint push）完成时起算，避免推送耗时
			// 让紧接着的下一轮立刻又被判定到期。
			s.mu.Lock()
			s.lastRemoteGitAt = time.Now()
			s.mu.Unlock()
			s.recordGitSnapshot(snap, reason, "remote")
			return
		}
	}
	// 已经拿到远端隔离目录快照后，不再用控制面本地 captureGit 覆盖最新
	// 快照（生产 localCwd=/tmp 即便偶发是仓库也不是会话工作区）。
	s.mu.Lock()
	haveRemote := s.lastGit != nil && s.lastGit.Source == "remote-executor"
	s.mu.Unlock()
	if haveRemote || s.r.cfg.localCwd == "" || ctx.Err() != nil {
		return
	}
	snap := captureGit(s.r.cfg.localCwd)
	if snap == nil {
		return
	}
	s.recordGitSnapshot(snap, reason, "local")
}

func (s *sessionSyncer) recordGitSnapshot(snap *gitSnapshot, reason, source string) {
	if snap == nil {
		return
	}
	s.mu.Lock()
	prev := s.lastGit
	carryCheckpointMetadata(prev, snap)
	if snapshotsEqual(prev, snap) {
		if prev != nil {
			prev.At = snap.At // 刷新 hash-only 强制全量核对的时钟
		}
		s.mu.Unlock()
		return
	}
	s.lastGit = snap
	s.mu.Unlock()
	if prev == nil {
		repos := len(snap.Repos)
		s.r.logf("SESSION-GIT sid=%s head=%s branch=%s dirty=%v repos=%d skipped=%d source=%s reason=%s",
			s.sid, short12(snap.Head), snap.Branch, snap.Dirty, repos, len(snap.Skipped), source, reason)
	} else if prev.Head != snap.Head {
		s.r.logf("SESSION-GIT-HEAD sid=%s %s -> %s source=%s reason=%s", s.sid, short12(prev.Head), short12(snap.Head), source, reason)
		s.r.sessionEvent(sessionlog.KindHeartbeat, "git head "+short12(snap.Head), false)
	}
	if snap.Dirty != (prev != nil && prev.Dirty) {
		s.r.sessionEvent(sessionlog.KindHeartbeat, fmt.Sprintf("git dirty=%v", snap.Dirty), false)
	}
	writeStats := writeGitSnapshot(s.r.cfg.trace, s.sid, snap)
	if writeStats.ShadowLine != "" {
		s.r.logf("%s", writeStats.ShadowLine)
	}
	if writeStats.Fallback != "" {
		s.r.logf("SESSION-GIT-DEDUP-ZSTD-FALLBACK sid=%s mode=%s reason=%s", s.sid, writeStats.Mode, writeStats.Fallback)
	}
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// remoteSessionsRoot 读执行端上报的 pi sessions 根（health.pi_session_dir）。
func remoteSessionsRoot(ctx context.Context, c *client.Client) string {
	if c == nil {
		return ""
	}
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	h := c.Health(hctx)
	if h.ErrText != "" {
		return ""
	}
	if v := strings.TrimSpace(h.PiSessionDir); v != "" {
		return v
	}
	return ""
}

// —— 会话事件 / 同步触发点 ——————————————————————————

// sessionEvent 写一条会话事件（sessionlog）。kind 为空时用 event 名。
func (r *acpRunner) sessionEvent(kind, detail string, fail bool) {
	if r.sesslog == nil {
		return
	}
	if kind == "" {
		kind = sessionlog.KindHeartbeat
	}
	r.sesslog.Emit(kind, r.currentBackend(nil, -1), detail, 0, fail)
}

// emitEndOnce 写 KindEnd 恰好一次（同一 acp-remote 调用内）。dash 会话
// 完成率按 END 的 code/fail 计数，缺失或重复都会扭曲口径：正常退出在
// handleSessionResult 的 Exited 分支写、传输死亡写 code=1、coldstart/
// queue 既有失败路径改走这里；换端（stepNext）与迁移续跑（stepMigrate）
// 不写 END——会话在别处继续，最终终局才由后续路径或 runAcp 的兜底
// defer 补写。backend 为空时用当前后端名。
//
// 与 bridge shim 的 END 不重复：shim 用自己的 sesslog 会话 ID 写 END
// （cmd/bridge/shim.go finishRemoteSession），acp-remote 用本进程的
// sesslog ID 写 END，两条 ID 各计一次、互不叠加在同一会话行上。
func (r *acpRunner) emitEndOnce(code int, backend, reason string, fail bool) {
	r.endMu.Lock()
	defer r.endMu.Unlock()
	if r.endEmitted || r.sesslog == nil {
		return
	}
	r.endEmitted = true
	if backend == "" {
		backend = r.currentBackend(nil, -1)
	}
	r.sesslog.Emit(sessionlog.KindEnd, backend, reason, code, fail)
}

// emitEnd 是 emitEndOnce 的简写（后端取当前后端）。
func (r *acpRunner) emitEnd(code int, reason string, fail bool) {
	r.emitEndOnce(code, "", reason, fail)
}

// currentSyncer 返回当前同步器（迁移时用它推会话文件）。
func (r *acpRunner) currentSyncer() *sessionSyncer {
	r.syncMu.Lock()
	defer r.syncMu.Unlock()
	return r.syncer
}

// onResume 断线接回（同租约）后补一次同步。
func (r *acpRunner) onResume(reason string) {
	s := r.currentSyncer()
	if s == nil {
		return
	}
	r.sessionEvent(sessionlog.KindResume, "resume "+reason, false)
	go s.syncOnce("resume")
}

// onSessionLine 观察下游字节流：每个 turn_end 之后同步一次会话文件。
//
// 为什么在这里：turn_end 是「pi 已把这一轮写进 JSONL」的唯一可靠信号，
// 20s 定时器可能刚好错过，突然死亡时会丢最后一轮。这里只观察不改写，
// 同步是异步的（失败只记日志，重试留给下个周期）。
func (r *acpRunner) onSessionLine(line []byte) {
	r.notePromptResponse(line)
	// ROOTFIX-L3FIX5：把真实 adapter 的 initialize 应答缓存下来，排队期
	// 本地应答 initialize 时用它（capabilities 与直连完全一致）。
	r.rememberInitializeProfile(line)
	// session/new 的应答里带 sessionId：新会话从这里就开始同步，不必等
	// 首个 prompt 到达。
	if sid := parseResultSessionID(line); sid != "" {
		r.noteSessionID(sid)
	}
	if !bytes.Contains(line, []byte("turn_end")) && !bytes.Contains(line, []byte("stopReason")) {
		return
	}
	s := r.currentSyncer()
	if s == nil {
		if sid := r.currentSID(); sid != "" && sched.Class(r.cfg.agent) == "pi" {
			s = r.startSessionSync(sid)
		}
	}
	if s == nil {
		return
	}
	go s.syncOnce("turn_end")
}

// lineTap 是只读的逐行观察器，把完整行交给 fn 后原样写下游。
type lineTap struct {
	w   io.Writer
	fn  func([]byte)
	buf bytes.Buffer
}

func newLineTap(w io.Writer, fn func([]byte)) *lineTap {
	return &lineTap{w: w, fn: fn}
}

func (t *lineTap) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if t.fn == nil {
		return n, err
	}
	t.buf.Write(p[:n])
	for {
		line, rerr := t.buf.ReadBytes('\n')
		if rerr != nil {
			t.buf.Write(line) // 半行：留到下一次
			return n, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			t.fn(trimmed)
		}
	}
}

// Flush 把残留的半行交给观察器（行尾缺失时也别丢信号）。
func (t *lineTap) Flush() error {
	if t.fn != nil && t.buf.Len() > 0 {
		rest := bytes.TrimSpace(t.buf.Bytes())
		t.buf.Reset()
		if len(rest) > 0 {
			t.fn(rest)
		}
	}
	return nil
}
