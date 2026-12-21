package dash

import (
	"strings"
	"testing"
)

// F1 (conv 3542 re-verify PARTIAL): the log page's #logSource select has an
// intrinsic width of ~393px (option text is "name · size · age"), which
// overflows a 390px viewport. d18049c contained `.src-add .input` with
// min-width:0 but missed the `.log-tools` label/select on the logs page.
//
// These markers pin the mobile-only containment in the trailing
// @media (max-width:640px) block: the label and the select must be able to
// shrink below their min-content size (min-width:0), must not exceed the
// container (max-width:100%), and the rules must come after the base
// .log-tools/.src-add rules so the cascade actually applies them at <=640px.
// Touch sizing itself is pinned by the existing `.input{min-height:44px`
// rule in the same block (asserted here too, since the fix relies on it).
func TestDashPageMobileF1LogSourceContainment(t *testing.T) {
	markers := map[string]string{
		"日志工具条可收缩":       `.log-tools{min-width:0;max-width:100%}`,
		"日志 label 可收缩":   `.log-tools label{min-width:0;max-width:100%}`,
		"含控件 label 可伸缩":  `.log-tools label:has(> .input){flex:1 1 120px}`,
		"日志源 label 优先伸缩": `#logs .log-tools label:has(> #logSource){flex:2 1 180px}`,
		"工具条控件可收缩":       `.log-tools .input{min-width:0;max-width:100%;flex:1 1 auto}`,
		"日志源下拉可收缩":       `#logSource{min-width:0;max-width:100%;flex:1 1 auto}`,
		"移动端触控高度":        `.input{min-height:44px;padding:8px 10px;font-size:14px}`,
		"日志源元素":          `id="logSource"`,
	}
	for name, want := range markers {
		if !strings.Contains(Page, want) {
			t.Errorf("%s 缺失：Page 中找不到 %q", name, want)
		}
	}

	// Cascade order: containment must win over the base rules defined
	// earlier in the stylesheet (`.log-tools label{...}` and
	// `.src-add .input{flex:1;min-width:160px}`), i.e. it must live in the
	// trailing <=640px block that follows them.
	baseLabel := strings.Index(Page, `.log-tools label{display:inline-flex`)
	containment := strings.Index(Page, `#logSource{min-width:0;max-width:100%;flex:1 1 auto}`)
	baseSrcAdd := strings.Index(Page, `.src-add .input{flex:1;min-width:160px}`)
	if baseLabel < 0 || containment < 0 || baseSrcAdd < 0 {
		t.Fatalf("级联锚点缺失: baseLabel=%d containment=%d baseSrcAdd=%d", baseLabel, containment, baseSrcAdd)
	}
	if !(baseLabel < containment && baseSrcAdd < containment) {
		t.Errorf("收口规则级联顺序错误: containment=%d 必须晚于 base .log-tools label(%d) 与 base .src-add .input(%d)", containment, baseLabel, baseSrcAdd)
	}
}
