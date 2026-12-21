// Package sessionfile 定位 pi 的会话文件，并在控制面与执行端之间搬运。
//
// pi 的会话是按 cwd 编码目录存放的 JSONL：
//
//	~/.pi/agent/sessions/--<encoded-cwd>--/<timestamp>_<session-id>.jsonl
//
// bridge 的执行端 HOME 由 serve -child-home 决定（默认 /tmp），cwd 又可能经
// path_map 映射，所以同一个会话在控制面和执行端的路径通常不同。远端 sessions
// 根以执行端 /v1/health 上报的 child_home 为准，RemoteSessionsRoot 只作兼容
// 默认值。pi-acp 之后恢复会话时仍会把执行端
// 路径（或控制面路径）原样传给 --session；如果该路径在执行端不存在，pi 会
// 新建一个只有 header 的空会话，表现就是「当前会话暂无消息」。
//
// 本包只负责路径/header 计算与本地读写，网络同步由 cmd/bridge/shim.go 完成。
package sessionfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/stickland1101/bridge/internal/remotepath"
)

// remoteSessionsRoot 是执行端 pi 的默认 sessions 目录。
// 执行端可用 -child-home 改成别的 HOME；新 shim 会根据 health 上报的
// child_home 用 RemotePathFrom 传真实根，这里只服务旧执行端/测试。
const remoteSessionsRoot = "/tmp/.pi/agent/sessions"

// RemoteSessionsRoot 返回执行端的 sessions 根目录。
// BRIDGE_REMOTE_SESSION_DIR 主要给测试和自定义 HOME 的部署使用。
func RemoteSessionsRoot() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REMOTE_SESSION_DIR")); v != "" {
		return absFrom(v, "")
	}
	return remoteSessionsRoot
}

// Kind 描述命令行里与会话恢复有关的参数形态。
type Kind int

const (
	KindNew Kind = iota
	KindPath
	KindID
	KindSessionID
	KindContinue
	KindResume
	KindFork
	KindNone
)

// Plan 是一次会话启动对应的本地/远端同步计划。
type Plan struct {
	Kind       Kind
	LocalPath  string // 已知的本地会话文件；可能尚不存在
	LocalDir   string // KindNew 时新会话应该落到的本地目录
	Original   string // 原始 --session/--session-id 参数值
	ExpectedID string // 本地文件 header 里的会话 ID，用于防止空文件覆盖
	HasLocal   bool
}

// Resolve 解析 pi 参数，找出本次启动应恢复的本地会话文件。
//
// cwd 是控制面传给 bridge 的工作目录。args 不含 argv[0]。
func Resolve(args []string, cwd string) (Plan, bool) {
	sessionDir := ""
	for i := 0; i < len(args); i++ {
		if v, _, ok := flagValue(args, i, "--session-dir"); ok {
			if v == "" {
				v = filepath.Join(cwd, ".pi", "sessions")
			}
			sessionDir = absFrom(v, cwd)
			continue
		}
		if args[i] == "--no-session" {
			return Plan{Kind: KindNone}, false
		}
	}

	// --session 优先于 --session-id/--continue：后两者在 pi 里会被 session 覆盖。
	for i := 0; i < len(args); i++ {
		v, _, ok := flagValue(args, i, "--session")
		if !ok {
			continue
		}
		p := Plan{Kind: KindPath, Original: v}
		if isPathLike(v) {
			candidate := absFrom(v, cwd)
			p.LocalPath = candidate
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				p.HasLocal = true
				p.ExpectedID = ReadHeaderFile(candidate)
			} else if found := FindByBasename(filepath.Base(candidate), sessionDir); found != "" {
				// 执行端路径在控制面不存在，但之前拉取过同名文件。
				p.LocalPath = found
				p.HasLocal = true
				p.ExpectedID = ReadHeaderFile(found)
			} else if isRemoteSessionPath(candidate) {
				// pi-acp 把执行端路径原样存进 session-map.json。控制面
				// 不应把拉回的副本丢在 /tmp，否则 listSessions 看不到。
				// 显式 --session-dir 时优先落到调用方指定目录。
				dir := sessionDir
				if dir == "" {
					dir = DefaultDir(cwd)
				}
				p.LocalPath = filepath.Join(dir, filepath.Base(candidate))
			}
		} else {
			// --session 也接受裸 session id。
			p.Kind = KindID
			if found := FindByID(v, cwd, sessionDir, true); found != "" {
				p.LocalPath = found
				p.HasLocal = true
				p.ExpectedID = ReadHeaderFile(found)
			}
		}
		return p, true
	}

	for i := 0; i < len(args); i++ {
		v, _, ok := flagValue(args, i, "--session-id")
		if !ok {
			continue
		}
		p := Plan{Kind: KindSessionID, Original: v}
		if found := FindByID(v, cwd, sessionDir, false); found != "" {
			p.LocalPath = found
			p.HasLocal = true
			p.ExpectedID = ReadHeaderFile(found)
		}
		return p, true
	}

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--continue":
			p := Plan{Kind: KindContinue}
			if found := LatestSession(cwd, sessionDir); found != "" {
				p.LocalPath = found
				p.HasLocal = true
				p.ExpectedID = ReadHeaderFile(found)
			}
			return p, true
		case "--resume":
			return Plan{Kind: KindResume}, true
		}
		// --fork 单独处理，避免把 --fork 后面的 id 当成 --session。
		if v, _, ok := flagValue(args, i, "--fork"); ok {
			p := Plan{Kind: KindFork, Original: v}
			if v != "" {
				if found := FindByID(v, cwd, sessionDir, true); found != "" {
					p.LocalPath = found
					p.HasLocal = true
					p.ExpectedID = ReadHeaderFile(found)
				}
			}
			return p, true
		}
	}

	return Plan{Kind: KindNew, LocalDir: sessionDirForNew(cwd, sessionDir)}, true
}

// Active 表示该会话需要做文件同步。
func (p Plan) Active() bool {
	switch p.Kind {
	case KindPath, KindID, KindSessionID, KindContinue, KindNew:
		return true
	}
	return false
}

// New 表示执行端会自行创建会话文件，启动前不需要指定远端路径。
func (p Plan) New() bool { return p.Kind == KindNew }

// RemotePath 返回给定执行端 cwd 下该会话应使用的远端路径。
// 返回空表示无法推导（例如裸 session id 且本地没有文件）。
//
// 远端根不再假设固定 /tmp：调用方应优先用 RemotePathFrom 传入执行端
// health 上报的 sessions 根（可能随 -child-home 变化）。
func (p Plan) RemotePath(remoteCwd string) string {
	return p.RemotePathFrom(RemoteSessionsRoot(), remoteCwd)
}

// RemotePathFrom 用指定的远端 sessions 根计算路径。
func (p Plan) RemotePathFrom(root, remoteCwd string) string {
	base := ""
	switch {
	case p.LocalPath != "":
		base = filepath.Base(p.LocalPath)
	case p.Kind == KindPath && p.Original != "" && isPathLike(p.Original):
		base = remotepath.Base(strings.TrimRight(p.Original, `/\`))
	}
	if base == "" || base == "." || base == string(filepath.Separator) {
		return ""
	}
	if root == "" {
		root = RemoteSessionsRoot()
	}
	// pi-acp 会把执行端路径原样存进 session-map.json，因此 --session 可能已经是
	// 远端 sessions 根下的路径。执行端若显式设置 PI_CODING_AGENT_SESSION_DIR
	// （等价 --session-dir），pi 直接写这个目录，不再按 cwd 分组；这时再拼
	// EncodeCwd 会指向一个 pi 根本不用的子目录，导致 pull/写回全部跳过
	// （典型现象：Colab 上 /tmp/.pi/agent/sessions/<file>.jsonl 永远拉不回来）。
	// 本地已有副本时仍走原来的 cwd 编码逻辑（本地路径与远端布局无关）。
	if p.Kind == KindPath && !p.HasLocal && p.Original != "" && isPathLike(p.Original) {
		orig := remotepath.Clean(expandHome(p.Original))
		if rel, ok := relUnderRoot(orig, root); ok {
			return remotepath.Join(root, rel)
		}
	}
	return remotepath.Join(root, EncodeCwd(remoteCwd), base)
}

// relUnderRoot 返回 p 相对 root 的子路径；p 不在 root 下时 ok=false。
func relUnderRoot(p, root string) (string, bool) {
	return remotepath.RelUnder(p, root)
}

// RemoteArgv 复制一份参数，并把会话恢复参数改写成显式远端路径。
//
// pi-acp 只在启动时传一次 --session，恢复路径可能来自另一个后端。改写成
// 统一路径后，执行端不会再去全局 sessions 目录里猜测/新建。
func (p Plan) RemoteArgv(args []string, remotePath string) []string {
	out := append([]string(nil), args...)
	if remotePath == "" {
		return out
	}
	switch p.Kind {
	case KindPath, KindID, KindSessionID, KindContinue:
	default:
		return out
	}
	// 移除所有会话选择参数；其余参数（--model/--session-dir 等）保持原样。
	cleaned := make([]string, 0, len(out)+2)
	for i := 0; i < len(out); i++ {
		a := out[i]
		if a == "--session" || a == "--session-id" || a == "--continue" {
			if a != "--continue" && i+1 < len(out) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--session=") || strings.HasPrefix(a, "--session-id=") {
			continue
		}
		cleaned = append(cleaned, a)
	}
	return append(cleaned, "--session", remotePath)
}

// LocalTarget 返回从远端拉回后应写入的本地路径。
func (p Plan) LocalTarget(cwd, remotePath string) string {
	if p.LocalPath != "" {
		return p.LocalPath
	}
	dir := p.LocalDir
	if dir == "" {
		dir = DefaultDir(cwd)
	}
	return filepath.Join(dir, filepath.Base(remotePath))
}

// SessionsRoot 返回控制面 pi 的 sessions 根目录。尊重 pi 的环境变量/设置。
func SessionsRoot() string {
	if v := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_SESSION_DIR")); v != "" {
		return absFrom(v, "")
	}
	agent := AgentDir()
	if v := sessionDirFromSettings(agent); v != "" {
		return absFrom(v, agent)
	}
	return filepath.Join(agent, "sessions")
}

// sessionDirFromSettings 复刻 pi-acp 读取 agentDir/settings.json 的逻辑。
func sessionDirFromSettings(agentDir string) string {
	raw, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		SessionDir string `json:"sessionDir"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	return strings.TrimSpace(cfg.SessionDir)
}

// AgentDir 返回控制面 pi 的 agent 目录。
func AgentDir() string {
	if v := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); v != "" {
		return absFrom(v, "")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".pi", "agent")
	}
	return "/tmp/.pi/agent"
}

// DefaultDir 返回某个 cwd 对应的默认 sessions 子目录。
func DefaultDir(cwd string) string {
	return filepath.Join(SessionsRoot(), EncodeCwd(cwd))
}

func sessionDirForNew(cwd, override string) string {
	if override != "" {
		return override
	}
	return DefaultDir(cwd)
}

// EncodeCwd 复刻 pi 的 cwd -> sessions 目录名规则。
func EncodeCwd(cwd string) string {
	c := filepath.Clean(cwd)
	c = strings.TrimLeft(c, `/\`)
	r := strings.NewReplacer("/", "-", `\`, "-", ":", "-")
	return "--" + r.Replace(c) + "--"
}

// Header 是会话 JSONL 第一行的最小结构。
type Header struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Cwd  string `json:"cwd"`
}

// ReadHeader 解析第一行；不是合法 session header 时返回 false。
func ReadHeader(data []byte) (Header, bool) {
	line, _ := splitFirstLine(data)
	if len(line) == 0 {
		return Header{}, false
	}
	var h Header
	if err := json.Unmarshal(line, &h); err != nil || h.Type != "session" || h.ID == "" {
		return Header{}, false
	}
	return h, true
}

// HeaderID 返回会话 ID；不合法时返回空。
func HeaderID(data []byte) string {
	h, _ := ReadHeader(data)
	return h.ID
}

// headerProbeBytes 是读文件头时最多读取的字节数。
//
// 会话文件会一路涨到几百 KB 甚至更大，而 header 只在第一行；
// 按需读前 8KB 避免在查找/列举时把每个文件整读一遍（IO 放大）。
const headerProbeBytes = 8 << 10

// ReadHeaderFile 只读文件首部解析 session id，不合法或不存在时返回空。
func ReadHeaderFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, headerProbeBytes)
	n, err := f.Read(buf)
	if n <= 0 && err != nil {
		return ""
	}
	h, ok := ReadHeader(buf[:n])
	if !ok {
		return ""
	}
	return h.ID
}

// maxSanitizeBytes 限制参与校验的会话文件体积，避免异常文件吃满内存。
const maxSanitizeBytes = 64 << 20

// Sanitize 校验并修复会话 JSONL，返回可以安全交给 pi 的内容。
//
// 背景：pi 在 --session 指向非法会话文件时不会返回 RPC 错误，而是直接
// 以 code=1 退出（stderr 打印 "Session file is not a valid pi session"）。
// 这会让 codeg 侧的 ACP 流中断，随后静默降级成 session/new，用户看到的是
// 「agent 只回了状态更新、没有正文」。所以凡是交给 pi 的文件必须先过这里。
//
// 修复策略是「截断到最后一个完整行」，而不是丢弃中间坏行：JSONL 是追加写，
// 损坏几乎都发生在尾部（进程被杀/写了一半），保留前缀能保证
// tool_call 与 tool_result 的配对关系不被破坏。
//
// 返回 ok=false 表示连合法 header 都没有，这个文件不应再被任何会话使用。
func Sanitize(data []byte) (out []byte, repaired bool, ok bool) {
	if len(data) == 0 || len(data) > maxSanitizeBytes {
		return nil, false, false
	}
	if _, ok := ReadHeader(data); !ok {
		return nil, false, false
	}
	lines := bytes.Split(data, []byte("\n"))
	cut := len(lines)
	for i, ln := range lines {
		trimmed := bytes.TrimSpace(ln)
		if len(trimmed) == 0 {
			continue
		}
		if !json.Valid(trimmed) {
			cut = i
			break
		}
	}
	kept := make([][]byte, 0, cut)
	for _, ln := range lines[:cut] {
		kept = append(kept, ln)
	}
	// 去掉尾部空行（Split 对以 \n 结尾的内容会留一个空元素）。
	for len(kept) > 0 && len(bytes.TrimSpace(kept[len(kept)-1])) == 0 {
		kept = kept[:len(kept)-1]
	}
	if len(kept) == 0 {
		return nil, false, false
	}
	buf := bytes.Join(kept, []byte("\n"))
	buf = append(buf, '\n')
	repaired = cut != len(lines) || !bytes.HasSuffix(data, []byte("\n"))
	return buf, repaired, true
}

// Usable 表示该内容是否能安全交给 pi（不关心是否需要修复）。
func Usable(data []byte) bool {
	_, _, ok := Sanitize(data)
	return ok
}

// LineCount 返回非空行数，用于比较两份会话文件的完整程度。
func LineCount(data []byte) int {
	n := 0
	for _, ln := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(ln)) > 0 {
			n++
		}
	}
	return n
}

// StripSessionArgs 移除所有会话恢复参数，让 pi 直接新建会话。
//
// 会话文件两边都不可用时用它兜底：继续把坏文件传给 pi 只会让它退出。
func StripSessionArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--session" || a == "--session-id" || a == "--fork":
			if i+1 < len(args) {
				i++
			}
			continue
		case a == "--continue" || a == "--resume":
			continue
		case strings.HasPrefix(a, "--session="),
			strings.HasPrefix(a, "--session-id="),
			strings.HasPrefix(a, "--fork="):
			continue
		}
		out = append(out, a)
	}
	return out
}

// RewriteHeaderCwd 把 session header 的 cwd 改成本地 cwd。
// 会话内容行原样保留（pi 的 JSONL 是追加写）。
func RewriteHeaderCwd(data []byte, cwd string) ([]byte, bool) {
	if _, ok := ReadHeader(data); !ok {
		return data, false
	}
	line, rest := splitFirstLine(data)
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(line, &obj); err != nil {
		return data, false
	}
	raw, err := json.Marshal(cwd)
	if err != nil {
		return data, false
	}
	obj["cwd"] = raw
	newLine, err := json.Marshal(obj)
	if err != nil {
		return data, false
	}
	out := make([]byte, 0, len(newLine)+1+len(rest))
	out = append(out, newLine...)
	out = append(out, '\n')
	out = append(out, rest...)
	return out, true
}

// WriteLocal 原子写入本地会话文件。
func WriteLocal(path string, data []byte) error {
	if path == "" {
		return fmt.Errorf("empty session path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".session-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// FindByID 在本地 sessions 里按 session id 查找文件。
// prefix=true 时兼容 pi 的 id 前缀匹配。
func FindByID(id, cwd, sessionDir string, prefix bool) string {
	if id == "" {
		return ""
	}
	var dirs []string
	if sessionDir != "" {
		dirs = append(dirs, sessionDir)
	} else {
		dirs = append(dirs, DefaultDir(cwd), SessionsRoot())
	}
	seen := map[string]bool{}
	for _, dir := range dirs {
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		if p := findInDir(dir, id, prefix); p != "" {
			return p
		}
	}
	if sessionDir == "" {
		return findInTree(SessionsRoot(), id, prefix)
	}
	return ""
}

// findInTree 在所有按 cwd 编码的子目录里找 session id。
func findInTree(root, id string, prefix bool) string {
	var exact, pref string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		hid := ReadHeaderFile(p)
		if hid == id {
			exact = p
			return filepath.SkipAll
		}
		if prefix && pref == "" && strings.HasPrefix(hid, id) {
			pref = p
		}
		return nil
	})
	if exact != "" {
		return exact
	}
	return pref
}

func findInDir(dir, id string, prefix bool) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	// 先精确匹配，再前缀匹配，避免同一前缀下有多个文件时取到旧会话。
	var pref string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		hid := ReadHeaderFile(p)
		if hid == id {
			return p
		}
		if prefix && pref == "" && strings.HasPrefix(hid, id) {
			pref = p
		}
	}
	return pref
}

// FindByBasename 在本地 sessions 里按文件名查找（远端路径拉回后的兜底）。
func FindByBasename(base, sessionDir string) string {
	if base == "" {
		return ""
	}
	dirs := []string{SessionsRoot()}
	if sessionDir != "" {
		dirs = append([]string{sessionDir}, dirs...)
	}
	for _, dir := range dirs {
		p := filepath.Join(dir, base)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	// 扫一层 subdir（按 cwd 编码的目录）。
	root := SessionsRoot()
	ents, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(root, e.Name(), base)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// LatestSession 返回 cwd 下最新的会话文件。
func LatestSession(cwd, sessionDir string) string {
	dir := sessionDir
	if dir == "" {
		dir = DefaultDir(cwd)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	type item struct {
		path string
		mod  int64
	}
	var items []item
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// 0 字节或 header 非法的文件是崩溃/半写留下的残骸，选中它只会让
		// 下一次 --continue 直接撞上「不是合法 pi 会话」。
		if info.Size() == 0 {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if ReadHeaderFile(p) == "" {
			continue
		}
		items = append(items, item{p, info.ModTime().UnixNano()})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod > items[j].mod })
	if len(items) == 0 {
		return ""
	}
	return items[0].path
}

func flagValue(args []string, i int, name string) (string, int, bool) {
	a := args[i]
	if a == name && i+1 < len(args) {
		return args[i+1], i + 1, true
	}
	if strings.HasPrefix(a, name+"=") {
		return strings.TrimPrefix(a, name+"="), i, true
	}
	return "", 0, false
}

func isPathLike(v string) bool {
	return strings.ContainsAny(v, `/\`) || strings.HasSuffix(v, ".jsonl") || v == "." || v == ".."
}

func isRemoteSessionPath(p string) bool {
	p = filepath.Clean(p)
	if p == "" || p == "." {
		return false
	}
	// 控制面自己的 sessions 目录不是"执行端路径"；否则拉回的文件会被误判。
	local := filepath.Clean(SessionsRoot())
	if local != "" && local != "." &&
		(p == local || strings.HasPrefix(p, local+string(filepath.Separator))) {
		return false
	}
	root := remotepath.Clean(RemoteSessionsRoot())
	if p == root || strings.HasPrefix(p, root+remotepath.Separator(root)) {
		return true
	}
	// 执行端 HOME 可随 -child-home 变化（/work/.home、/root、/content/...）。
	// pi-acp 会把执行端路径原样存进 session-map.json，所以形状匹配
	// .../.pi/agent/sessions/<cwd>/<file>.jsonl 也要认。
	if strings.Contains(p, `\`) {
		return strings.Contains(strings.ToLower(p), `\.pi\agent\sessions\`)
	}
	marker := string(filepath.Separator) + filepath.Join(".pi", "agent", "sessions") + string(filepath.Separator)
	return strings.Contains(p, marker)
}

func absFrom(v, base string) string {
	v = expandHome(v)
	if filepath.IsAbs(v) {
		return filepath.Clean(v)
	}
	if base == "" {
		if wd, err := os.Getwd(); err == nil {
			base = wd
		}
	}
	return filepath.Clean(filepath.Join(base, v))
}

func expandHome(v string) string {
	if v == "~" || strings.HasPrefix(v, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if v == "~" {
				return home
			}
			return filepath.Join(home, v[2:])
		}
	}
	return v
}

func splitFirstLine(data []byte) (line, rest []byte) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		line = bytes.TrimSuffix(data[:i], []byte{'\r'})
		return line, data[i+1:]
	}
	return bytes.TrimSuffix(data, []byte{'\r'}), nil
}

// Tracker 从 pi RPC 的 stdout 中提取 sessionFile。
//
// 新会话开始时控制面还不知道执行端会生成哪个文件名；pi 在 get_state
// 响应里会给出真实路径。这里只旁路观察，不修改转发给 pi-acp 的字节。
type Tracker struct {
	buf  []byte
	path string
	id   string
}

const maxTrackedLine = 8 << 20

// Observe 喂入一段 stdout 数据。
func (t *Tracker) Observe(p []byte) {
	t.buf = append(t.buf, p...)
	for {
		i := bytes.IndexByte(t.buf, '\n')
		if i < 0 {
			break
		}
		t.observeLine(t.buf[:i])
		t.buf = append(t.buf[:0], t.buf[i+1:]...)
	}
	if len(t.buf) > maxTrackedLine {
		t.buf = nil
	}
}

func (t *Tracker) observeLine(line []byte) {
	if !bytes.Contains(line, []byte(`"sessionFile"`)) &&
		!bytes.Contains(line, []byte(`"sessionId"`)) {
		return
	}
	var ev struct {
		Type string `json:"type"`
		Data struct {
			SessionID   string `json:"sessionId"`
			SessionFile string `json:"sessionFile"`
		} `json:"data"`
	}
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	if ev.Data.SessionFile != "" {
		t.path = ev.Data.SessionFile
	}
	if ev.Data.SessionID != "" {
		t.id = ev.Data.SessionID
	}
}

// Path 返回目前观察到的执行端会话文件路径。
func (t *Tracker) Path() string { return t.path }

// ID 返回目前观察到的会话 ID。
func (t *Tracker) ID() string { return t.id }
