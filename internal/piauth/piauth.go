// Package piauth 把控制面的 pi 配置同步到远端 agent 目录。
//
// 原来只活在 cmd/bridge 的 shim（prepareBackend）里：直接跑 pi 的会话会
// 经过 shim，认证自然被推上去；但 codeg 的 ACP 会话（cmd/acp-remote）是
// 直接拨 /v1/session，不走 shim——轮转后全新运行时上没有 auth.json，
// Pi 在 session/new 就报 authRequired，整个会话起不来。
// 这里把它抽成共享包，让 shim 与 acp-remote 在建会话前都调同一份同步。
package piauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/remotepath"
)

// Files 是同步的配置文件名。
var Files = []string{"auth.json", "models.json", "settings.json"}

// gatewayRetrySettingsJSON 是 L4 的 pi 网关瞬断重试预算（JSON 片段）。
//
// pi 1.5.2 的 retry 设置 schema（`pi/docs/settings.md` 的 "Network and
// retries" 节，settings-manager.js getRetrySettings 读取）：
//
//	retry.enabled          bool    默认 true
//	retry.maxRetries       number  默认 3
//	retry.baseDelayMs      number  默认 2000
//	retry.maxAgentDelayMs  number  默认 60000
//	retry.provider.*       （provider 层重试，保持默认 0）
//
// 等待公式 retryDelayMs = min(baseDelayMs * 2^(attempt-1), maxAgentDelayMs)，
// 无抖动。默认 3 次/2s 只覆盖 2+4+8=14 秒，而网关瞬断实测 1–3 分钟，
// 重试耗尽后 pi 把 run 收尾成 end_turn，会话直接死。
// 改为 8 次/10s 基数/30s 上限：10+20+30×6 = 210 秒标称覆盖（加上每次
// 请求本身的耗时约 4 分钟），仍在 codeg idle 1800 秒窗内。
const gatewayRetrySettingsJSON = `"retry": {"enabled": true, "maxRetries": 8, "baseDelayMs": 10000, "maxAgentDelayMs": 30000}`

// WithGatewayRetrySettings 在 settings.json 缺 retry 块时补上 L4 的网关
// 瞬断重试预算，返回补丁后的内容与是否改动。
//
// 只在 retry 键完全缺位时注入：控制面显式配置的 retry 块（运维有意调整）
// 一律尊重，不覆盖。做法是在首个 '{' 后插一段键值，不改行其它字节：
// 不重新序列化 JSON，避免改动键序/格式（settings.json 是人工维护的文件）。
// 解析失败或不是 JSON 对象时原样返回，绝不把一份能用的配置改坏。
func WithGatewayRetrySettings(raw []byte) ([]byte, bool) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return raw, false
	}
	if _, ok := probe["retry"]; ok {
		return raw, false
	}
	i := bytes.IndexByte(raw, '{')
	if i < 0 {
		return raw, false
	}
	empty := bytes.HasPrefix(bytes.TrimLeft(raw[i+1:], " \t\r\n"), []byte("}"))
	sep := ","
	if empty {
		sep = ""
	}
	ins := []byte("\n  " + gatewayRetrySettingsJSON + sep + "\n")
	out := make([]byte, 0, len(raw)+len(ins))
	out = append(out, raw[:i+1]...)
	out = append(out, ins...)
	out = append(out, raw[i+1:]...)
	// 空对象：插在 '{' 与 '}' 之间，收尾换行由原内容自带。
	return out, true
}

// SanitizeNoneThinkingLevelMap 把 models.json 里 thinkingLevelMap 的 "none" 值改成 null，
// 返回补丁后的内容与是否改动。
//
// 背景（2026-12-15）：控制面手维护的 models.json 给 muse-ember-1.1-free 配了
// thinkingLevelMap {"off": "none"}。pi-ai openai-completions 在 thinkingLevel=off 时把
// thinkingLevelMap.off 原样发成 reasoning_effort=none，网关直接 400
// invalid_request_error: reasoning_effort 'none' is not supported for model
// 'muse-ember-1.1-free'. Supported values: [minimal, low, medium, high, xhigh, max]，
// pi auto-retry 耗尽后 lane 早死（12h 内 25 份转录中招）。
//
// 改成 null 后 pi 的 compat 语义是「隐藏 off 档」：getSupportedThinkingLevels 不再提供 off，
// clampThinkingLevel 把请求的 off 钳制到下一档最小支持值（minimal），且 buildParams 在 off
// 值为 null 时根本不发 reasoning_effort 参数——两条路都永不发出 "none"。
// 同理 samplingParams 里若有人写 reasoning_effort=none 一并删除（省略参数）。
//
// 2026-12-16 补缺档：只改已有 "none" 不够。pi 的 openai-responses / azure /
// openrouter 等格式在 thinkingLevelMap 缺 off 键时用 `off ?? "none"` 自行合成
// effort="none"（openai-completions 反而安全：off 非字符串即省略）。即 reasoning
// 模型若没有 map、或 map 里没有 off 键，同样会被发成 reasoning_effort=none。
// 故对 providers.*.models[] 与 modelOverrides.* 中 reasoning=true 或已带
// thinkingLevelMap 的条目，off 缺位时补 off=null；非 reasoning 且无 map 的
// 条目原样不动。显式非 none 的 off（如 "minimal"/"off" 低档映射）尊重不改，
// max 等其它档位一律不改。
//
// 只在真有改动时重新序列化；无改动/解析失败原样返回，绝不把一份能用的配置改坏。
// 控制面原文件不回写：每次 Sync 现场钳制，重复 Sync 内容一致、不重复推送。
func SanitizeNoneThinkingLevelMap(raw []byte) ([]byte, bool) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return raw, false
	}
	changed := sanitizeNoneThinkingLevelMap(root)
	if ensureThinkingOffNull(root) {
		changed = true
	}
	if !changed {
		return raw, false
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return raw, false
	}
	return buf.Bytes(), true
}

func sanitizeNoneThinkingLevelMap(v any) bool {
	changed := false
	switch node := v.(type) {
	case map[string]any:
		if tlm, ok := node["thinkingLevelMap"].(map[string]any); ok {
			for level, val := range tlm {
				if s, ok := val.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
					tlm[level] = nil
					changed = true
				}
			}
		}
		for key, val := range node {
			// samplingParams 的线名可写 reasoning_effort，也可写驼峰 reasoningEffort
			//（部分格式在组装请求时把驼峰重映射成 reasoning_effort），两者为 none 都删。
			if key == "reasoning_effort" || key == "reasoningEffort" {
				if s, ok := val.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
					delete(node, key)
					changed = true
					continue
				}
			}
			// openrouter 风格 samplingParams: {"reasoning": {"effort": "none"}} 同样删 effort。
			if key == "reasoning" {
				if rm, ok := val.(map[string]any); ok {
					if s, ok := rm["effort"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
						delete(rm, "effort")
						changed = true
					}
				}
			}
			if sanitizeNoneThinkingLevelMap(val) {
				changed = true
			}
		}
	case []any:
		for _, child := range node {
			if sanitizeNoneThinkingLevelMap(child) {
				changed = true
			}
		}
	}
	return changed
}

// ensureThinkingOffNull 给 reasoning 模型条目补 thinkingLevelMap.off=null（缺位时）。
//
// 按 pi 的 models.json schema 定位：providers.<id>.models[] 的每个模型对象、
// 以及 providers.<id>.modelOverrides.<modelId> 的每个覆盖对象。条目 reasoning=true
// 或已带 thinkingLevelMap 时适用：pi 在 off 缺位时可能自行合成 "none"
// （openai-responses/azure/openrouter 格式的 `off ?? "none"`），故缺位必须显式
// 写 null（隐藏 off 档并省略参数）。off 已存在（含显式低档映射或已被上面钳成
// null）不覆盖；max 等其它档位不动。非 reasoning 且无 map 的条目（如纯文本
// 模型）pi 本就不会发 reasoning_effort，原样不动，避免无谓重写整份文件。
func ensureThinkingOffNull(root map[string]any) bool {
	providers, ok := root["providers"].(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for _, pv := range providers {
		pobj, ok := pv.(map[string]any)
		if !ok {
			continue
		}
		if models, ok := pobj["models"].([]any); ok {
			for _, mv := range models {
				if ensureModelOffNull(mv) {
					changed = true
				}
			}
		}
		if overrides, ok := pobj["modelOverrides"].(map[string]any); ok {
			for _, ov := range overrides {
				if ensureModelOffNull(ov) {
					changed = true
				}
			}
		}
	}
	return changed
}

func ensureModelOffNull(v any) bool {
	node, ok := v.(map[string]any)
	if !ok {
		return false
	}
	reasoning, _ := node["reasoning"].(bool)
	tlmRaw, hasMap := node["thinkingLevelMap"]
	if !reasoning && !hasMap {
		return false
	}
	tlm, isMap := tlmRaw.(map[string]any)
	if !isMap {
		// reasoning 模型带 null map 等同缺位：补一个只含 off=null 的 map。
		// 非对象非 null 的异常值留给 pi 的 schema 校验报错处理，这里不猜。
		if reasoning && tlmRaw == nil {
			node["thinkingLevelMap"] = map[string]any{"off": nil}
			return true
		}
		return false
	}
	if _, present := tlm["off"]; present {
		return false
	}
	tlm["off"] = nil
	return true
}

// RemoteAgentDir 按后端 health 算出远端 pi 配置目录。
// 规则：BRIDGE_REMOTE_AGENT_DIR 环境变量 > health 自报的 PiAgentDir >
// health 自报的 ChildHome 下 .pi/agent > /tmp/.pi/agent（Colab 默认）。
func RemoteAgentDir(h client.Health) string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REMOTE_AGENT_DIR")); v != "" {
		return remotepath.Clean(v)
	}
	if v := strings.TrimSpace(h.PiAgentDir); v != "" && remotepath.IsAbs(v) {
		return remotepath.Clean(v)
	}
	if v := strings.TrimSpace(h.ChildHome); v != "" && remotepath.IsAbs(v) {
		return remotepath.Join(remotepath.Clean(v), ".pi", "agent")
	}
	return "/tmp/.pi/agent"
}

// Sync 把控制面 ~/.pi/agent 下的配置文件同步到远端目录。
//
// 判据必须是「内容是否一致」而不是「目录里条目够不够」：后者只在首次部署时
// 成立，之后控制面改了模型配置（例如补 compat 字段）执行端永远拿不到旧副本，
// 表现为配置改完不生效、只能手工同步。
//
// 失败只记日志、不返回错误：调用方继续建会话（与 shim 旧行为一致）；
// 远端缺认证时会话会在 session/new 报 authRequired，那时再排障。
// 需要感知 cred:// 解析失败（fail-closed）的调用方使用 SyncWithLookup。
func Sync(ctx context.Context, c *client.Client, remoteDir string, logf func(format string, args ...any)) {
	if _, err := syncWithLookup(ctx, c, remoteDir, os.Getenv, logf); err != nil && logf != nil {
		logf("AUTH-PUSH-ERR cred-ref: %v", err)
	}
}

// SyncWithLookup is Sync with an env-file-first lookup function. It returns
// the KEY=VALUE pairs needed by the remote process for any cred:// references
// rewritten out of auth.json/models.json. The values are never logged or
// written into the synced files; a resolve/audit failure returns an error
// before any remote file is pushed.
func SyncWithLookup(ctx context.Context, c *client.Client, remoteDir string, lookup func(string) string, logf func(format string, args ...any)) ([]string, error) {
	return syncWithLookup(ctx, c, remoteDir, lookup, logf)
}

func syncWithLookup(ctx context.Context, c *client.Client, remoteDir string, lookup func(string) string, logf func(format string, args ...any)) ([]string, error) {
	if lookup == nil {
		lookup = os.Getenv
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if remoteDir == "" {
		remoteDir = "/tmp/.pi/agent"
	}
	files, pairs, err := buildPiFiles(lookup, logf)
	if err != nil {
		return nil, err
	}
	pushPiFiles(ctx, c, remoteDir, files, logf)
	return pairs, nil
}

// buildPiFiles reads the control-plane pi configs, applies the models/settings
// patches and rewrites cred:// references into "$PI_CRED_KEY_*". It returns
// the transformed files plus the env pairs required on the remote side.
func buildPiFiles(lookup func(string) string, logf func(string, ...any)) (map[string][]byte, []string, error) {
	home := strings.TrimSpace(lookup("HOME"))
	if home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	if home == "" {
		return nil, nil, nil
	}
	files := make(map[string][]byte, len(Files))
	credEnv := map[string]string{}
	resolve := newKeystoreCredResolver(lookup)
	for _, name := range Files {
		data, err := os.ReadFile(filepath.Join(home, ".pi", "agent", name))
		if err != nil {
			continue
		}
		if name == "models.json" {
			// thinkingLevelMap 里的 "none" 会被 pi 发成 reasoning_effort=none，
			// 网关对 muse-ember 等模型直接 400（见 SanitizeNoneThinkingLevelMap）。
			// 下发前钳制为 null（隐藏 off 档，pi 自动钳到 minimal 或省略参数），
			// 控制面原文件保持不动，两边行为差异只在这一处且可重复计算、幂等。
			if patched, ok := SanitizeNoneThinkingLevelMap(data); ok {
				logf("AUTH-PUSH-MODELS-NONE-CLAMP thinkingLevelMap none->null/缺off补null（防 reasoning_effort=none 被网关 400）")
				data = patched
			}
		}
		if name == "settings.json" {
			// L4：租约上的 pi 必须拿到足够的网关瞬断重试预算（控制面缺 retry
			// 块时补默认值；显式配置不覆盖）。控制面也可以自己写全这些键，
			// 两边结果一致。
			if patched, ok := WithGatewayRetrySettings(data); ok {
				logf("AUTH-PUSH-SETTINGS-RETRY 补 retry 块（maxRetries=8 baseDelayMs=10000 maxAgentDelayMs=30000）")
				data = patched
			}
		}
		if name == "models.json" || name == "auth.json" {
			if rewritten, changed, refs, rerr := rewriteCredRefs(name, data, resolve, credEnv); rerr != nil {
				return nil, nil, fmt.Errorf("pi cred ref %s: %w", name, rerr)
			} else if changed {
				logf("AUTH-PUSH-CRED-REF %s refs=%d 已改写为 $PI_CRED_KEY_*（值只经进程环境下发，不写配置）", name, refs)
				data = rewritten
			}
		}
		files[name] = data
	}
	return files, envPairs(credEnv), nil
}

func pushPiFiles(ctx context.Context, c *client.Client, remoteDir string, files map[string][]byte, logf func(string, ...any)) {
	for _, name := range Files {
		data, ok := files[name]
		if !ok {
			continue
		}
		remotePath := remotepath.Join(remoteDir, name)
		if cur, gerr := c.GetFile(ctx, remotePath); gerr == nil && bytes.Equal(cur, data) {
			continue
		}
		if err := c.PutFile(ctx, remoteDir, name, data, 0o600); err != nil {
			logf("AUTH-PUSH-ERR %s: %v", name, err)
			return
		}
		logf("AUTH-PUSH %s bytes=%d", name, len(data))
	}
}

// SyncAll 把 pi 认证同步到全部 Colab 池后端。
//
// 代理按连接均衡：单次 Sync 只推到随机一个池成员；会话落在另一成员上时，
// 该成员若无认证，session/new 直接报 authRequired。SyncAll 先按既有行为
// 推给主目标 c，再枚举执行端策略（executors dir）里 kind=colab 且有
// listen.backend 端口的后端，直连各 relay 端口各推一份，消除
// “推到了 A、会话落在 B”的不一致。直推失败只记日志、不阻塞建会话。
// executorsDir 为空时取 ~/.config/bridge/executors。
func SyncAll(ctx context.Context, c *client.Client, remoteDir string, executorsDir string, logf func(format string, args ...any)) {
	if _, err := SyncAllWithLookup(ctx, c, remoteDir, executorsDir, os.Getenv, logf); err != nil && logf != nil {
		logf("AUTH-PUSH-ERR cred-ref: %v", err)
	}
}

// SyncAllWithLookup is SyncAll with an env-file-first lookup and fail-closed
// error return for cred:// resolution/audit failures. Files are built once so
// every backend receives identical content and the secret is resolved (and
// audited) once per sync.
func SyncAllWithLookup(ctx context.Context, c *client.Client, remoteDir string, executorsDir string, lookup func(string) string, logf func(format string, args ...any)) ([]string, error) {
	if lookup == nil {
		lookup = os.Getenv
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if remoteDir == "" {
		remoteDir = "/tmp/.pi/agent"
	}
	files, pairs, err := buildPiFiles(lookup, logf)
	if err != nil {
		return nil, err
	}
	pushPiFiles(ctx, c, remoteDir, files, logf)
	if executorsDir == "" {
		executorsDir = defaultExecutorsDirFor(lookup)
	}
	pols, lerr := executor.LoadDir(executorsDir)
	if lerr != nil {
		logf("AUTH-PUSH-ALL executors dir %s: %v", executorsDir, lerr)
		return pairs, nil
	}
	for _, p := range pols {
		// colab/kaggle/modelscope 都可能把会话落到任一租约后端，各自直推一份。
		if !p.IsLeasedRuntime() || p.Listen.Backend <= 0 {
			continue
		}
		b := client.Backend{
			Name:      p.Name,
			URL:       p.BackendURL(),
			TokenFile: expandHome(p.TokenFile),
		}
		cc := client.New(b)
		logf("AUTH-PUSH-ALL backend=%s port=%d", p.Name, p.Listen.Backend)
		pushPiFiles(ctx, cc, remoteDir, files, logf)
	}
	return pairs, nil
}

// defaultExecutorsDir 返回默认执行端策略目录。
func defaultExecutorsDir() string {
	return defaultExecutorsDirFor(os.Getenv)
}

func defaultExecutorsDirFor(lookup func(string) string) string {
	home := strings.TrimSpace(lookup("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
	}
	return filepath.Join(home, ".config", "bridge", "executors")
}

// expandHome 把开头的 ~ 展开成用户家目录。
func expandHome(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !strings.HasPrefix(s, "~") {
		return s
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return s
	}
	if s == "~" {
		return home
	}
	if strings.HasPrefix(s, "~/") {
		return filepath.Join(home, s[2:])
	}
	return s
}
