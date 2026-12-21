package remotepath

import "testing"

func TestWindowsPaths(t *testing.T) {
	for _, p := range []string{`C:\work`, `c:/work`, `\\srv\share\x`} {
		if !IsAbs(p) {
			t.Fatalf("IsAbs(%q)=false", p)
		}
	}
	for _, p := range []string{`C:work`, `relative\x`, `/work`} {
		if IsWindowsAbs(p) {
			t.Fatalf("IsWindowsAbs(%q)=true", p)
		}
	}
	if got, want := Clean(`C:\work\.pi\agent\`), `C:\work\.pi\agent`; got != want {
		t.Fatalf("Clean=%q want %q", got, want)
	}
	if got, want := Clean(`C:/work/../work`), `C:\work`; got != want {
		t.Fatalf("Clean=%q want %q", got, want)
	}
	if got, want := Join(`C:\work\.home`, ".pi", "agent"), `C:\work\.home\.pi\agent`; got != want {
		t.Fatalf("Join=%q want %q", got, want)
	}
	if got, want := Base(`C:\work\a.jsonl`), "a.jsonl"; got != want {
		t.Fatalf("Base=%q want %q", got, want)
	}
	if rel, ok := RelUnder(`C:\Work\Sessions\a\b.jsonl`, `c:\work\sessions`); !ok || rel != `a\b.jsonl` {
		t.Fatalf("RelUnder=%q,%v", rel, ok)
	}
	if _, ok := RelUnder(`C:\other\x`, `C:\work`); ok {
		t.Fatal("RelUnder accepted unrelated path")
	}
}

func TestPosixPathsUnchanged(t *testing.T) {
	if got, want := Join("/work/.home", ".pi", "agent"), "/work/.home/.pi/agent"; got != want {
		t.Fatalf("Join=%q want %q", got, want)
	}
	if rel, ok := RelUnder("/s/a/b", "/s"); !ok || rel != "a/b" {
		t.Fatalf("RelUnder=%q,%v", rel, ok)
	}
}
