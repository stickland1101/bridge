package executor

// 本文件是"策略 → 控制面配置"的物化层。
//
// 纪律：
//   - 幂等：内容相同就一个字节都不写（apply 可以每分钟跑，不产生备份垃圾）；
//   - 只动自己那一条：backends.json 的其它后端、sched.json 的其它段原样保留，
//     未知字段也不丢（按 map 合并，不经过 typed struct 往返）；
//   - 写前备份、写用临时文件 + rename，权限 0600；
//   - 冲突不猜：端口撞车、全局 path_map 已被别的值占用，一律报错而不是覆盖。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Options 是 apply/check 的落点与行为开关。
type Options struct {
	// BackendsPath 是 backends.json（默认 ~/.config/bridge/backends.json）。
	BackendsPath string
	// SchedPath 是 sched.json（默认 sched.DefaultPath()）。
	SchedPath string
	// StatePath 记录已应用的策略摘要，供 ls/drift 用。
	StatePath string
	// DryRun 只报告将要发生的改动，不写任何文件。
	DryRun bool
	// NoMode 为 true 时不补 sched.json 的 mode（默认缺失时补 enforce）。
	NoMode bool
	// Now 用于备份时间戳（测试可注入）。
	Now time.Time
}

// Change 是一条被改动/将被改动的条目。
type Change struct {
	Target string `json:"target"` // backends | sched | path_map | mode
	Detail string `json:"detail"`
}

// Result 是单个执行端的 apply 结果。
type Result struct {
	Name    string   `json:"name"`
	Changed bool     `json:"changed"`
	Changes []Change `json:"changes,omitempty"`
}

const stateVersion = 1

type stateEntry struct {
	PolicyHash string   `json:"policy_hash"`
	Kind       string   `json:"kind,omitempty"`
	BackendURL string   `json:"backend_url"`
	TokenFile  string   `json:"token_file"`
	Roots      []string `json:"roots,omitempty"`
	Sessions   Sessions `json:"sessions,omitempty"`
	LeaseFile  string   `json:"lease_file,omitempty"`
	AppliedAt  int64    `json:"applied_at"`
	PolicyPath string   `json:"policy_path,omitempty"`
}

type stateFile struct {
	Version   int                   `json:"version"`
	Updated   int64                 `json:"updated,omitempty"`
	Executors map[string]stateEntry `json:"executors"`
}

// DefaultStatePath 返回策略应用摘要路径。
func DefaultStatePath() string {
	if v := os.Getenv("BRIDGE_EXECUTOR_STATE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/var/lib/bridge/executors.json"
	}
	return filepath.Join(home, ".local", "state", "bridge", "executors.json")
}

// Apply 把策略同步进控制面配置。返回每个执行端的结果；任何冲突都整体失败
// （不做"部分成功"，因为半套配置比没有配置更难排查）。
func Apply(pols []Policy, o Options) ([]Result, error) {
	o = o.withDefaults()
	if err := checkPortConflicts(pols); err != nil {
		return nil, err
	}

	docs, err := loadBackends(o.BackendsPath)
	if err != nil {
		return nil, err
	}
	schedDoc, err := loadJSONMap(o.SchedPath)
	if err != nil {
		return nil, err
	}
	// 先在内存里把所有策略都合进去（冲突检查用得到完整视图），最后统一落盘。
	origBackends := mustMarshal(docs)
	origSched := mustMarshal(schedDoc)

	var results []Result
	state, _ := loadState(o.StatePath)
	if state.Executors == nil {
		state.Executors = map[string]stateEntry{}
	}
	origState := mustMarshal(state)
	now := o.Now.Unix()
	for _, p := range pols {
		r := Result{Name: p.Name}
		r.Changes = append(r.Changes, upsertBackend(docs, p)...)
		if p.IsLeasedRuntime() {
			r.Changes = append(r.Changes, mergeSched(schedDoc, p, o)...)
		}
		r.Changed = len(r.Changes) > 0
		results = append(results, r)

		prev := state.Executors[p.Name]
		if !r.Changed && prev.PolicyHash == policyHash(p) && prev.AppliedAt != 0 {
			continue // 没变化就连状态文件都不碰，apply 可以每分钟跑
		}
		state.Executors[p.Name] = stateEntry{
			PolicyHash: policyHash(p),
			Kind:       p.Kind,
			BackendURL: p.EffectiveBackendURL(),
			TokenFile:  p.TokenFile,
			Roots:      p.Roots,
			Sessions:   p.Sessions,
			LeaseFile:  p.LeaseFile,
			AppliedAt:  now,
			PolicyPath: filepath.Join(DefaultDir(), p.Name+".json"),
		}
	}

	backendsDirty := !bytes.Equal(origBackends, mustMarshal(docs))
	schedDirty := !bytes.Equal(origSched, mustMarshal(schedDoc))
	if o.DryRun {
		return results, nil
	}
	if backendsDirty {
		if err := writeBackup(o.BackendsPath); err != nil {
			return results, err
		}
		if err := writeJSONAtomic(o.BackendsPath, docs); err != nil {
			return results, err
		}
	}
	if schedDirty {
		if err := writeBackup(o.SchedPath); err != nil {
			return results, err
		}
		if err := writeJSONAtomic(o.SchedPath, schedDoc); err != nil {
			return results, err
		}
	}
	state.Version = stateVersion
	if !bytes.Equal(origState, mustMarshal(state)) {
		state.Updated = now
		if err := writeJSONAtomic(o.StatePath, state); err != nil {
			return results, err
		}
	}
	return results, nil
}

// Check 只做比对：返回配置与策略不一致的地方（cron 里用来发现漂移）。
func Check(pols []Policy, o Options) ([]string, error) {
	o = o.withDefaults()
	if err := checkPortConflicts(pols); err != nil {
		return nil, err
	}
	docs, err := loadBackends(o.BackendsPath)
	if err != nil {
		return nil, err
	}
	schedDoc, err := loadJSONMap(o.SchedPath)
	if err != nil {
		return nil, err
	}
	var drift []string
	for _, p := range pols {
		for _, c := range upsertBackend(dryDocs(docs), p) {
			drift = append(drift, fmt.Sprintf("%s: %s: %s", p.Name, c.Target, c.Detail))
		}
		if p.IsLeasedRuntime() {
			for _, c := range mergeSched(cloneMap(schedDoc), p, o) {
				drift = append(drift, fmt.Sprintf("%s: %s: %s", p.Name, c.Target, c.Detail))
			}
		}
	}
	return drift, nil
}

func (o Options) withDefaults() Options {
	if o.BackendsPath == "" {
		o.BackendsPath = DefaultBackendsPath()
	}
	if o.SchedPath == "" {
		o.SchedPath = DefaultSchedPath()
	}
	if o.StatePath == "" {
		o.StatePath = DefaultStatePath()
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

// DefaultBackendsPath 与 shim 保持同一约定（BRIDGE_CONFIG 可覆盖）。
func DefaultBackendsPath() string {
	if v := os.Getenv("BRIDGE_CONFIG"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/backends.json"
	}
	return filepath.Join(home, ".config", "bridge", "backends.json")
}

// DefaultSchedPath 返回调度策略路径（BRIDGE_SCHED 可覆盖）。
func DefaultSchedPath() string {
	if v := os.Getenv("BRIDGE_SCHED"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/sched.json"
	}
	return filepath.Join(home, ".config", "bridge", "sched.json")
}

// checkPortConflicts 拦住同一份策略集里的端口撞车。
//
// 两个端口语义不同，不能一视同仁：
//   - listen.backend 是控制面上“这个执行端的本地转发口”，必须唯一；
//   - listen.relay 是“这条隧道入口对外暴露的口”，一个 relay 进程能挂
//     多个 backend，所以多账号共用 18881 是设计而不是冲突。
//
// 真正要拦的是“后端端口被拿去当 relay 监听口”：那会让 relay 抢执行端的端口。
func checkPortConflicts(pols []Policy) error {
	backendPort := map[int]string{}
	relayPort := map[int]string{}
	for _, p := range pols {
		if other, ok := backendPort[p.Listen.Backend]; ok && other != p.Name {
			return fmt.Errorf("后端端口 %d 被 %s 和 %s 同时声明", p.Listen.Backend, other, p.Name)
		}
		backendPort[p.Listen.Backend] = p.Name
		relayPort[p.Listen.Relay] = p.Name // 多个执行端共用一个 relay 端口是正常的，后写覆盖无妨
		if p.ProxyPort != 0 {
			// 代理端口是 shim 连的入口，不能和任何转发/监听口撞；两个 colab
			// 策略共用同一个代理是正常的（只有一个 colab 入口），不另报错。
			if other, ok := backendPort[p.ProxyPort]; ok && other != p.Name {
				return fmt.Errorf("代理端口 %d 被 %s 用作后端转发口，不能再给 %s 做代理入口", p.ProxyPort, other, p.Name)
			}
			if relayName, ok := relayPort[p.ProxyPort]; ok && relayName != p.Name {
				return fmt.Errorf("代理端口 %d 已被 %s 用作 relay 监听口", p.ProxyPort, relayName)
			}
		}
	}
	for port, name := range backendPort {
		if relayName, ok := relayPort[port]; ok {
			return fmt.Errorf("端口 %d 同时被 %s 用作后端转发口、%s 用作 relay 监听口", port, name, relayName)
		}
	}
	// 共用 relay 端口时，策略目录模式允许每台设备一把钥匙（relay 按注册名
	// 取 token，见 relay.Config.TokenSourceFor）；没有 SourceDir 的静态
	// -backend 列表仍只有一套验签密钥。
	groups := map[int]map[string]string{} // relayPort -> tokenFile -> name
	for _, p := range pols {
		if groups[p.Listen.Relay] == nil {
			groups[p.Listen.Relay] = map[string]string{}
		}
		groups[p.Listen.Relay][p.TokenFile] = p.Name
	}
	for port, byToken := range groups {
		if len(byToken) <= 1 {
			continue
		}
		for _, p := range pols {
			if p.Listen.Relay == port && p.SourceDir == "" {
				names := make([]string, 0, len(byToken))
				for _, n := range byToken {
					names = append(names, n)
				}
				sort.Strings(names)
				return fmt.Errorf("relay 端口 %d 被多个 token_file 不同的执行端共用（%s），且不是策略目录模式：静态 -backend 列表只有一套验签密钥",
					port, strings.Join(names, ", "))
			}
		}
	}
	return nil
}

// desiredBackend 返回该策略在 backends.json 里的目标条目。
func desiredBackend(p Policy, existing map[string]any) map[string]any {
	e := map[string]any{}
	for k, v := range existing { // 保留人工添加的未知字段
		e[k] = v
	}
	e["name"] = p.Name
	// 有代理时 backends.json 的 url 指向代理（:19000），直连地址留在
	// fallback_url 里：代理挂了 client 会改拨直连，而不是直接断掉 colab。
	e["url"] = p.EffectiveBackendURL()
	if p.ProxyURL() != "" {
		e["fallback_url"] = p.BackendURL()
	} else {
		delete(e, "fallback_url")
	}
	e["token_file"] = p.TokenFile
	e["priority"] = p.Priority
	e["session"] = true
	e["exec"] = true
	e["max_concurrent"] = p.MaxConcurrent
	agents := make([]any, 0, len(p.Agents))
	for _, a := range p.Agents {
		agents = append(agents, a)
	}
	e["agents"] = agents
	if p.IsLeasedRuntime() {
		e["kind"] = p.Kind
	} else if p.Kind == KindResident {
		// 显式 resident 才写 kind；legacy 空 kind 继续不写（apply 字节级零回归）。
		e["kind"] = KindResident
	} else {
		delete(e, "kind")
	}
	if p.Provider != "" {
		e["provider"] = p.Provider
	} else {
		delete(e, "provider")
	}
	delete(e, "local")
	return e
}

// upsertBackend 在 backends.json 文档里补齐/更新该执行端条目。
func upsertBackend(docs map[string]any, p Policy) []Change {
	list, _ := docs["backends"].([]any)
	idx := -1
	for i, raw := range list {
		if m, ok := raw.(map[string]any); ok && str(m["name"]) == p.Name {
			idx = i
			break
		}
	}
	var existing map[string]any
	if idx >= 0 {
		existing, _ = list[idx].(map[string]any)
	}
	want := desiredBackend(p, existing)

	var changes []Change
	if idx < 0 {
		changes = append(changes, Change{Target: "backends", Detail: fmt.Sprintf("新增 %s -> %s", p.Name, p.EffectiveBackendURL())})
		docs["backends"] = append(list, want)
	} else if !sameJSON(existing, want) {
		changes = append(changes, Change{Target: "backends", Detail: fmt.Sprintf("更新 %s：%s", p.Name, diffBrief(existing, want))})
		list[idx] = want
		docs["backends"] = list
	}

	// path_map 是全局表：同键不同值视为冲突，不悄悄覆盖。
	if len(p.PathMap) > 0 {
		pm, _ := docs["path_map"].(map[string]any)
		if pm == nil {
			pm = map[string]any{}
		}
		keys := make([]string, 0, len(p.PathMap))
		for k := range p.PathMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		dirty := false
		for _, k := range keys {
			v := p.PathMap[k]
			if cur, ok := pm[k]; ok {
				if str(cur) != v {
					changes = append(changes, Change{Target: "path_map", Detail: fmt.Sprintf("跳过 %s：已被其它后端占用为 %q", k, str(cur))})
				}
				continue
			}
			pm[k] = v
			dirty = true
			changes = append(changes, Change{Target: "path_map", Detail: fmt.Sprintf("新增 %s -> %s", k, v)})
		}
		if dirty {
			docs["path_map"] = pm
		}
	}
	return changes
}

// mergeSched 把策略的 sched 覆盖并进 sched.json 里该 kind 对应的段
// （colab / kaggle / modelscope）。
//
// 只写策略显式给出的键：缺省值由调度器自己的 normalize 补，避免这里复制一份
// 默认值导致两处不一致。
func mergeSched(doc map[string]any, p Policy, o Options) []Change {
	var changes []Change
	if mode, ok := doc["mode"]; !ok || str(mode) == "" {
		if !o.NoMode {
			doc["mode"] = "enforce"
			changes = append(changes, Change{Target: "mode", Detail: "缺省 -> enforce"})
		}
	}
	if len(p.Sched) == 0 {
		return changes
	}
	section := p.SchedSection()
	sec, _ := doc[section].(map[string]any)
	if sec == nil {
		sec = map[string]any{}
	}
	keys := make([]string, 0, len(p.Sched))
	for k := range p.Sched {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	dirty := false
	for _, k := range keys {
		v := p.Sched[k]
		if cur, ok := sec[k]; ok && sameJSON(cur, v) {
			continue
		}
		sec[k] = v
		dirty = true
		changes = append(changes, Change{Target: "sched." + section, Detail: fmt.Sprintf("%s = %s", k, compactJSON(v))})
	}
	if dirty {
		doc[section] = sec
	}
	return changes
}

// —— 读写与小工具 ——

func loadBackends(path string) (map[string]any, error) {
	doc, err := loadJSONMap(path)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		doc = map[string]any{}
	}
	if _, ok := doc["backends"]; !ok {
		doc["backends"] = []any{}
	}
	return doc, nil
}

func loadJSONMap(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return doc, nil
}

func loadState(path string) (stateFile, error) {
	st := stateFile{Version: stateVersion}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return stateFile{Version: stateVersion}, nil // 状态文件坏了就当没有：它只是摘要
	}
	if st.Executors == nil {
		st.Executors = map[string]stateEntry{}
	}
	return st, nil
}

func writeBackup(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	bak := fmt.Sprintf("%s.bak.%s", path, time.Now().Format("20060102-150405"))
	return os.WriteFile(bak, raw, 0o600)
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func policyHash(p Policy) string {
	// 空 bootstrap/onboard 是 struct omitempty 的假象：legacy 策略没有这两个
	// 字段，hash 里剔掉才能保持升级前后 hash 不变（apply 零回归）。
	raw := mustMarshal(p)
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil {
		for _, k := range []string{"bootstrap", "onboard"} {
			if string(m[k]) == "{}" {
				delete(m, k)
			}
		}
		if cleaned, err := json.Marshal(m); err == nil {
			raw = cleaned
		}
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func mustMarshal(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

func sameJSON(a, b any) bool { return bytes.Equal(mustMarshal(a), mustMarshal(b)) }

func str(v any) string {
	s, _ := v.(string)
	return s
}

func compactJSON(v any) string { return string(mustMarshal(v)) }

// diffBrief 给出"哪几个键变了"的短摘要（值可能含密钥路径，不打印整条）。
func diffBrief(old, want map[string]any) string {
	var keys []string
	for k := range want {
		if !sameJSON(old[k], want[k]) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return "无实质变化"
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s: %v -> %v", k, old[k], want[k]))
	}
	return strings.Join(parts, ", ")
}

// dryDocs 返回文档的深拷贝，供 Check 在副本上试算。
func dryDocs(doc map[string]any) map[string]any { return cloneMap(doc) }

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		switch val := v.(type) {
		case map[string]any:
			out[k] = cloneMap(val)
		case []any:
			cp := make([]any, len(val))
			for i, item := range val {
				if m, ok := item.(map[string]any); ok {
					cp[i] = cloneMap(m)
				} else {
					cp[i] = item
				}
			}
			out[k] = cp
		default:
			out[k] = v
		}
	}
	return out
}
