package execcap

// ShadowRow 是 capability manifest 影子对账的一条 decision 行：
// 用 MatchManifest 对同一批候选重算选择，与现行（legacy）选择比对，
// 只记录不生效——Applied 恒 false，legacy 选择永不被本行改变。
// 影子样本积累到 false-block=0 后才谈 enforce（另行裁决）。
type ShadowRow struct {
	Mode        string     `json:"mode"` // 恒 "shadow"
	Applied     bool       `json:"applied"`
	LegacyPick  string     `json:"legacy_pick"`
	ShadowPick  string     `json:"shadow_pick"` // 首个 accepted，输入序；无则空
	Verdict     string     `json:"verdict"`     // agree|disagree|unknown
	LegacyState string     `json:"legacy_state"` // accepted|rejected|absent|none
	Decisions   []Decision `json:"decisions"`
}

// ShadowReconcile 对候选逐个 MatchManifest 生成 decision 行并与
// legacyPick 对账：legacy 缺席/未选 = unknown（不填 0、不冒充一致）；
// legacy 被硬过滤拒绝或影子首选不同 = disagree；同选 = agree。
// 重复 NodeID 以首个出现为准（注册表 generation fencing 的同口径）。
func ShadowReconcile(legacyPick string, ms []Manifest, req ManifestRequirement) ShadowRow {
	row := ShadowRow{Mode: "shadow", LegacyPick: legacyPick, Decisions: make([]Decision, 0, len(ms))}
	for _, m := range ms {
		d := MatchManifest(m, req)
		row.Decisions = append(row.Decisions, d)
		if d.Accepted && row.ShadowPick == "" {
			row.ShadowPick = d.NodeID
		}
		if row.LegacyState == "" && legacyPick != "" && d.NodeID == legacyPick {
			row.LegacyState = map[bool]string{true: "accepted", false: "rejected"}[d.Accepted]
		}
	}
	row.LegacyState, row.Verdict = shadowVerdict(legacyPick, row.LegacyState, row.ShadowPick)
	return row
}

func shadowVerdict(legacyPick, legacyState, shadowPick string) (string, string) {
	switch {
	case legacyPick == "":
		return "none", "unknown"
	case legacyState == "":
		return "absent", "unknown"
	case legacyState == "accepted" && shadowPick == legacyPick:
		return legacyState, "agree"
	default:
		return legacyState, "disagree"
	}
}
