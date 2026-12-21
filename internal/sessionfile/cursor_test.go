package sessionfile

import (
	"bytes"
	"testing"
)

func header(id, cwd string) string {
	return `{"type":"session","id":"` + id + `","cwd":"` + cwd + `"}` + "\n"
}

func TestComputeCursorIgnoresHeaderCwd(t *testing.T) {
	a := []byte(header("id1", "/local/work") + `{"type":"msg","text":"a"}` + "\n")
	b := []byte(header("id1", "/remote/mapped/work") + `{"type":"msg","text":"a"}` + "\n")
	ca, cb := ComputeCursor(a), ComputeCursor(b)
	if ca.Lines != cb.Lines || ca.Hash != cb.Hash {
		t.Fatalf("cwd 差异不应影响 cursor: %+v vs %+v", ca, cb)
	}
	// 内容不同则 hash 不同。
	c := []byte(header("id1", "/local/work") + `{"type":"msg","text":"b"}` + "\n")
	if ComputeCursor(c).Hash == ca.Hash {
		t.Fatal("内容不同应产生不同 hash")
	}
}

func TestMergeEqual(t *testing.T) {
	data := []byte(header("id1", "/w") + `{"n":1}` + "\n" + `{"n":2}` + "\n")
	r := MergeJSONL(data, data)
	if r.Action != MergeEqual {
		t.Fatalf("应 equal, got %s", r.Action)
	}
}

func TestMergeLocalNewer(t *testing.T) {
	remote := []byte(header("id1", "/r") + `{"n":1}` + "\n")
	local := []byte(header("id1", "/l") + `{"n":1}` + "\n" + `{"n":2}` + "\n")
	r := MergeJSONL(local, remote)
	if r.Action != MergeLocalNewer {
		t.Fatalf("应 local_newer, got %s", r.Action)
	}
	if r.Lines != 3 || !bytes.Contains(r.Merged, []byte(`"n":2`)) {
		t.Fatalf("合并结果应含本地新行: %s", r.Merged)
	}
}

func TestMergeRemoteNewer(t *testing.T) {
	local := []byte(header("id1", "/l") + `{"n":1}` + "\n")
	remote := []byte(header("id1", "/r") + `{"n":1}` + "\n" + `{"n":2}` + "\n" + `{"n":3}` + "\n")
	r := MergeJSONL(local, remote)
	if r.Action != MergeRemoteNewer {
		t.Fatalf("应 remote_newer, got %s", r.Action)
	}
	if r.Lines != 4 {
		t.Fatalf("合并行数应为 4, got %d", r.Lines)
	}
}

func TestMergeDiverged(t *testing.T) {
	local := []byte(header("id1", "/l") + `{"n":1}` + "\n" + `{"local":true}` + "\n")
	remote := []byte(header("id1", "/r") + `{"n":1}` + "\n" + `{"remote":true}` + "\n")
	r := MergeJSONL(local, remote)
	if r.Action != MergeDiverged {
		t.Fatalf("应 diverged, got %s", r.Action)
	}
	if !bytes.Contains(r.Merged, []byte(`"local":true`)) || !bytes.Contains(r.Merged, []byte(`"remote":true`)) {
		t.Fatalf("分叉合并应保留两侧追加: %s", r.Merged)
	}
	if !bytes.Contains(r.LocalTail, []byte(`"local":true`)) || !bytes.Contains(r.RemoteTail, []byte(`"remote":true`)) {
		t.Fatal("分叉尾应可供审计")
	}
}

func TestMergeDifferentIDConflict(t *testing.T) {
	local := []byte(header("id-A", "/l") + `{"n":1}` + "\n")
	remote := []byte(header("id-B", "/r") + `{"n":1}` + "\n")
	r := MergeJSONL(local, remote)
	if r.Action != MergeConflict || r.Merged != nil {
		t.Fatalf("不同 session id 应 conflict, got %s merged=%s", r.Action, r.Merged)
	}
}

func TestMergeEmptySides(t *testing.T) {
	data := []byte(header("id1", "/l") + `{"n":1}` + "\n")
	// 远端为空 -> 本地更新。
	if r := MergeJSONL(data, nil); r.Action != MergeLocalNewer {
		t.Fatalf("远端空应 local_newer, got %s", r.Action)
	}
	// 本地为空 -> 远端更新。
	if r := MergeJSONL(nil, data); r.Action != MergeRemoteNewer {
		t.Fatalf("本地空应 remote_newer, got %s", r.Action)
	}
}
