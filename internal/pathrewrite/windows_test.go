package pathrewrite

import (
	"bufio"
	"strings"
	"testing"
)

func TestWindowsTargetPrefix(t *testing.T) {
	m := New(map[string]string{"/home/collin": `C:\work`}, false)
	got, ok := m.Path("/home/collin/bridge/main.go")
	if !ok || got != `C:\work\bridge\main.go` {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestWindowsSourceReverse(t *testing.T) {
	m := New(map[string]string{"/home/collin": `C:\Users\collin`}, true)
	got, ok := m.Path(`c:/Users/collin/proj/a.go`)
	if !ok || got != "/home/collin/proj/a.go" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestReplaceVisibleToExistingReader(t *testing.T) {
	m := New(map[string]string{"/a": "/b"}, false)
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"x","params":{"cwd":"/a/one"}}`,
		`{"jsonrpc":"2.0","method":"x","params":{"cwd":"/a/two"}}`,
	}, "\n") + "\n"
	sc := bufio.NewScanner(NewReader(strings.NewReader(in), m))
	if !sc.Scan() || !strings.Contains(sc.Text(), `"/b/one"`) {
		t.Fatalf("first line = %q err=%v", sc.Text(), sc.Err())
	}
	m.Replace(map[string]string{"/a": `C:\work`}, false)
	if !sc.Scan() || !strings.Contains(sc.Text(), `C:\\work\\two`) {
		t.Fatalf("second line = %q err=%v", sc.Text(), sc.Err())
	}
}
