package server

import "testing"

func TestQuoteCmdArg(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", `""`},
		{"--session-id", "--session-id"},
		{"abc123", "abc123"},
		{"a b", `"a b"`},
		{`C:\Program Files\nodejs\pi.cmd`, `"C:\Program Files\nodejs\pi.cmd"`},
		{`a&b`, `"a&b"`},
		{`a|b`, `"a|b"`},
		{`a>b`, `"a>b"`},
		{`a^b`, `"a^b"`},
		{`a"b`, `"a\"b"`},
		{`a\"b`, `"a\\\"b"`},
		{`trail\`, `trail\`},
		{`trail space\`, `"trail space\\"`},
	}
	for _, tc := range cases {
		if got := quoteCmdArg(tc.in); got != tc.want {
			t.Errorf("quoteCmdArg(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildCmdExeCommandLine(t *testing.T) {
	got := buildCmdExeCommandLine(`C:\Program Files\nodejs\pi.cmd`, []string{"--session-id", "abc 123", `--root=C:\work`})
	want := `cmd.exe /d /s /c ""C:\Program Files\nodejs\pi.cmd" --session-id "abc 123" --root=C:\work"`
	if got != want {
		t.Fatalf("raw cmd.exe line = %q, want %q", got, want)
	}
	if command := cmdExeCommandString("pi.cmd", nil); command != `"pi.cmd"` {
		t.Fatalf("simple command string = %q", command)
	}
}
