// Package mode is the single source of truth for how each remote agent's
// permission ("bypass") mode is identified, set, and verified.
//
// The knowledge here used to live scattered across internal/agents driver
// BypassProbe strings and was checked by hand against codeg session snapshots.
// This package consolidates it into one table plus a snapshot-based verifier.
//
// Mapping note (A2A): an ACP session corresponds to an A2A contextId and an ACP
// turn corresponds to an A2A Task; this table only concerns the ACP session's
// permission mode (not tasks/turns).
package mode

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// SetMethod describes how an agent's permission mode is put into effect.
type SetMethod string

const (
	// SetACP sets the mode at runtime via the ACP set_mode request. A 200 with a
	// null result is NOT proof of success; callers must re-read the snapshot.
	SetACP SetMethod = "acp_set_mode"
	// SetCLIFlag selects the mode via a launch-time CLI flag (e.g. CodeBuddy's
	// --permission-mode bypassPermissions). It is not an acp_set_mode call.
	SetCLIFlag SetMethod = "cli-flag"
	// SetNone means the agent has no bypass mode and must not be switched (pi).
	SetNone SetMethod = "none"
)

// Mode is one entry of a session snapshot's available_modes list.
type Mode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Snapshot is the subset of a codeg session snapshot needed to verify a mode.
type Snapshot struct {
	CurrentModeID  string `json:"current_mode_id"`
	AvailableModes []Mode `json:"available_modes"`
}

// BypassID returns the id of the first available mode whose name contains
// "bypass" (case-insensitive), or "" if none. This is the documented fallback
// for agents not in the registry: do not guess a mode id, read the snapshot.
func (s Snapshot) BypassID() string {
	for _, m := range s.AvailableModes {
		if strings.Contains(strings.ToLower(m.Name), "bypass") {
			return m.ID
		}
	}
	return ""
}

// Spec is one row of the mode registry.
type Spec struct {
	// Agent is the canonical name used in this package.
	Agent string
	// Aliases are other names the agent is known by (custom agent ids, display
	// names, historical spellings).
	Aliases []string
	// ModeID is the mode id to set / the value expected in current_mode_id.
	// Empty only when SetMethod is SetNone.
	ModeID string
	// SetMethod is how the mode is applied.
	SetMethod SetMethod
	// NeedsSetMode reports whether a runtime set_mode step is required. It is
	// true exactly when SetMethod == SetACP.
	NeedsSetMode bool
	// Verify describes how to confirm the mode actually took effect.
	Verify string
	// SilentFailure documents the known way this agent silently ignores a wrong
	// or invalid mode id.
	SilentFailure string
}

var registry = []Spec{
	{
		Agent:         "claude",
		Aliases:       []string{"custom:claude-remote"},
		ModeID:        "bypassPermissions",
		SetMethod:     SetACP,
		NeedsSetMode:  true,
		Verify:        "设完隔几秒重读快照，current_mode_id == bypassPermissions",
		SilentFailure: "对 command_code 用 bypassPermissions 会静默无效（两个 agent 的 mode id 不同）",
	},
	{
		Agent:         "command_code",
		Aliases:       []string{"command-code", "command-code-remote", "commandcode"},
		ModeID:        "bypass",
		SetMethod:     SetACP,
		NeedsSetMode:  true,
		Verify:        "设完隔几秒重读快照，current_mode_id == bypass",
		SilentFailure: "对它用 bypassPermissions 返回 200 但 current_mode_id 不生效",
	},
	{
		Agent:         "pi",
		Aliases:       []string{"custom:pi-remote"},
		ModeID:        "",
		SetMethod:     SetNone,
		NeedsSetMode:  false,
		Verify:        "无 bypass；不设 mode，直接发 prompt 即可跑工具；available_modes 只有思考档位 off/minimal/low/medium/high/xhigh/max",
		SilentFailure: "对它调 set_mode bypassPermissions 返回 200 但 current_mode_id 不变（2026-11-25 实测）",
	},
	{
		Agent:         "qoder-cn-remote",
		Aliases:       []string{"qoder", "qoder-cn"},
		ModeID:        "yolo",
		SetMethod:     SetACP,
		NeedsSetMode:  true,
		Verify:        "快照 available_modes 中 name 为 \"Bypass Permissions\" 的项 id 即 yolo；设完重读 current_mode_id == yolo（2026-11-28 15:12 live 核实）",
		SilentFailure: "同 ACP set_mode 通病：无效/错误 mode id 也返回 200，current_mode_id 不变",
	},
	{
		Agent:         "codebuddy",
		Aliases:       []string{"codebuddy-remote"},
		ModeID:        "bypassPermissions",
		SetMethod:     SetCLIFlag,
		NeedsSetMode:  false,
		Verify:        "启动参数 --permission-mode bypassPermissions（CLI flag，非 acp_set_mode）",
		SilentFailure: "不经过 acp_set_mode；误当 ACP mode 设置不会生效",
	},
	{
		Agent:         "antigravity",
		Aliases:       []string{"antigravity-remote"},
		ModeID:        "yolo",
		SetMethod:     SetACP,
		NeedsSetMode:  true,
		Verify:        "设完隔几秒重读快照，current_mode_id == yolo",
		SilentFailure: "default/auto_edit 需人工确认工具；无效 mode id 也返回 200，需重读核对",
	},
}

// normalize lowercases and trims an agent name for matching.
func normalize(agent string) string {
	return strings.ToLower(strings.TrimSpace(agent))
}

// Lookup returns the spec for an agent (by canonical name or alias).
func Lookup(agent string) (Spec, bool) {
	n := normalize(agent)
	for _, s := range registry {
		if normalize(s.Agent) == n {
			return s, true
		}
		for _, a := range s.Aliases {
			if normalize(a) == n {
				return s, true
			}
		}
	}
	return Spec{}, false
}

// All returns every registry row sorted by canonical agent name.
func All() []Spec {
	out := make([]Spec, len(registry))
	copy(out, registry)
	sort.Slice(out, func(i, j int) bool { return out[i].Agent < out[j].Agent })
	return out
}

// ParseSnapshot decodes a codeg session snapshot JSON. It accepts both the flat
// form {current_mode_id, available_modes} and the nested ACP form
// {modes: {current_mode_id, available_modes}}. Unknown fields are ignored.
func ParseSnapshot(raw []byte) (Snapshot, error) {
	var env struct {
		CurrentModeID  string `json:"current_mode_id"`
		AvailableModes []Mode `json:"available_modes"`
		Modes          *struct {
			CurrentModeID  string `json:"current_mode_id"`
			AvailableModes []Mode `json:"available_modes"`
		} `json:"modes"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return Snapshot{}, fmt.Errorf("解析快照 JSON 失败: %w", err)
	}
	s := Snapshot{CurrentModeID: env.CurrentModeID, AvailableModes: env.AvailableModes}
	if env.Modes != nil {
		if env.Modes.CurrentModeID != "" {
			s.CurrentModeID = env.Modes.CurrentModeID
		}
		if len(env.Modes.AvailableModes) > 0 {
			s.AvailableModes = env.Modes.AvailableModes
		}
	}
	return s, nil
}
