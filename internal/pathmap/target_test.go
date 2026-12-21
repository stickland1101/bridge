package pathmap

import "testing"

func TestMapTargetWindowsFromLinuxRules(t *testing.T) {
	target := Target{Windows: true, Root: `C:\work`, Session: "trace-1"}
	rules := map[string]string{
		"/home/collin/bridge": "/work/bridge",
	}
	cases := map[string]string{
		"/tmp":                  `C:\work\lanes\trace-1\tmp`,
		"/tmp/.acp-env":         `C:\work\lanes\trace-1\tmp\.acp-env`,
		"/home/collin/bridge":   `C:\work\bridge`,
		"/home/collin/bridge/x": `C:\work\bridge\x`,
		`C:\already\windows`:    `C:\already\windows`,
	}
	for in, want := range cases {
		if got := MapTarget(in, rules, target); got != want {
			t.Errorf("MapTarget(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMapTargetLinuxUnchanged(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work"}
	got := MapTarget("/home/collin/bridge", rules, Target{})
	if got != "/work/bridge" {
		t.Fatalf("linux map changed: %q", got)
	}
}

func TestEffectiveRulesKeepsReverseSpelling(t *testing.T) {
	target := Target{Windows: true, Root: `C:\work`, Session: "s1"}
	rules := map[string]string{"/home/collin/bridge": "/work/bridge"}
	eff := EffectiveRules(rules, target)
	if eff["/home/collin/bridge"] != `C:\work\bridge` {
		t.Fatalf("forward rule = %q", eff["/home/collin/bridge"])
	}
	if got := Reverse(`C:\work\bridge`, eff); got != "/home/collin/bridge" {
		t.Fatalf("reverse = %q", got)
	}
	if eff["/tmp"] != `C:\work\lanes\s1\tmp` {
		t.Fatalf("/tmp = %q", eff["/tmp"])
	}
}

func TestEffectiveRulesKeepsOperatorTmp(t *testing.T) {
	target := Target{Windows: true, Root: `C:\work`, Session: "s1"}
	rules := map[string]string{"/tmp": "/work/scratch"}
	if got := EffectiveRules(rules, target)["/tmp"]; got != `C:\work\scratch` {
		t.Fatalf("/tmp override = %q", got)
	}
}

func TestWindowsRootFromChildHomeAndRules(t *testing.T) {
	if got := WindowsRoot(`C:\work\.home`, nil); got != `C:\work` {
		t.Fatalf("child home root = %q", got)
	}
	if got := WindowsRoot("", map[string]string{"/home/collin": `D:\lanes\bridge`}); got != `D:\lanes` {
		t.Fatalf("rule root = %q", got)
	}
	if got := WindowsRoot("", nil); got != `C:\work` {
		t.Fatalf("default root = %q", got)
	}
}

func TestIsWindows(t *testing.T) {
	for _, s := range []string{"windows", "Windows", "windows_amd64", "win32"} {
		if !IsWindows(s) {
			t.Errorf("%q should be windows", s)
		}
	}
	for _, s := range []string{"", "linux", "darwin"} {
		if IsWindows(s) {
			t.Errorf("%q should not be windows", s)
		}
	}
}
