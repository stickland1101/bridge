package main

// 投递回执判定单测：进度点只认「目标租约 + 会话 + 内容指纹」的回执；
// 源端转录在推送之后继续增长时，确认必须失败，先重推才推进。

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/sessionfile"
)

func writeProofTranscript(t *testing.T, path, sid, cwd string, extra int) []byte {
	t.Helper()
	var b strings.Builder
	b.WriteString(`{"type":"session","id":"` + sid + `","cwd":"` + cwd + `"}` + "\n")
	for i := 0; i < 3+extra; i++ {
		b.WriteString(`{"type":"message","id":"m` + string(rune('a'+i)) + `"}` + "\n")
	}
	data := []byte(b.String())
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDeliveryProofRequiresReceiptAndRejectsSourceGrowth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sid-1.jsonl")
	data := writeProofTranscript(t, path, "sid-1", "/control", 0)
	proof, err := newDeliveryProof(session.ReadCursor{}, "lease-b", "sid-1", path, data)
	if err != nil {
		t.Fatalf("newDeliveryProof: %v", err)
	}

	// 回执必须绑定到目标租约与会话，串号一律不算证据。
	if err := proof.confirm("lease-a", "sid-1"); !errors.Is(err, session.ErrDeliveryInvalid) {
		t.Fatalf("错租约回执应拒绝，得到 %v", err)
	}
	if err := proof.confirm("lease-b", "sid-other"); !errors.Is(err, session.ErrDeliveryInvalid) {
		t.Fatalf("错 sid 回执应拒绝，得到 %v", err)
	}
	if proof.delivered() != 0 {
		t.Fatalf("无效回执推进了游标: %d", proof.delivered())
	}

	// 合法回执推进到本次推送的行数。
	if err := proof.confirm("lease-b", "sid-1"); err != nil {
		t.Fatalf("合法回执应确认: %v", err)
	}
	if proof.delivered() != int64(strings.Count(string(data), "\n")) {
		t.Fatalf("delivered=%d，want 4", proof.delivered())
	}

	// 转录涨了但目标端没收到：同一条回执不能把新行算成已投递。
	writeProofTranscript(t, path, "sid-1", "/control", 1)
	if err := proof.confirm("lease-b", "sid-1"); !errors.Is(err, session.ErrSourceAhead) {
		t.Fatalf("源端增长应报 gap，得到 %v", err)
	}
	if proof.delivered() != 4 {
		t.Fatalf("gap 不应推进游标: %d", proof.delivered())
	}

	// 重推补 gap 后，用新进度点确认才推进。
	grown, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := newDeliveryProof(proof.cursor, "lease-b", "sid-1", path, grown)
	if err != nil {
		t.Fatalf("newDeliveryProof(grown): %v", err)
	}
	if err := refreshed.confirm("lease-b", "sid-1"); err != nil {
		t.Fatalf("补 gap 后应确认: %v", err)
	}
	if refreshed.delivered() != 5 {
		t.Fatalf("补 gap 后 delivered=%d，want 5", refreshed.delivered())
	}
}

func TestDeliveryProofRejectsSameLengthSourceChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sid-1.jsonl")
	data := writeProofTranscript(t, path, "sid-1", "/control", 0)
	if _, err := newDeliveryProof(session.ReadCursor{}, "lease-b", "other-sid", path, data); !errors.Is(err, session.ErrDeliveryInvalid) {
		t.Fatalf("proof accepted the wrong session: %v", err)
	}
	proof, err := newDeliveryProof(session.ReadCursor{}, "lease-b", "sid-1", path, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(data, []byte(`"ma"`), []byte(`"mX"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := proof.confirm("lease-b", "sid-1"); !errors.Is(err, session.ErrDeliveryHash) || proof.delivered() != 0 {
		t.Fatalf("changed source was confirmed: delivered=%d err=%v", proof.delivered(), err)
	}
}

func TestDeliveryProofUsesSnapshotBeforeUpload(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.cfg.remoteCwd = "/work/proj"
	local := filepath.Join(t.TempDir(), "sid-1.jsonl")
	data := writeProofTranscript(t, local, "sid-1", "/control", 0)
	s := &sessionSyncer{r: r, sid: "sid-1", localPath: local, puller: &sessionfile.Puller{LocalPath: local}}
	lease := newFakeLease(t, "lease-proof", t.TempDir())
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/fs/put" {
			// The source advances before the target even receives the old snapshot.
			grown := append(append([]byte(nil), data...), []byte("{\"type\":\"message\",\"id\":\"md\"}\n")...)
			if err := os.WriteFile(local, grown, 0o600); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		lease.srv.Handler().ServeHTTP(w, req)
	}))
	defer h.Close()
	b := lease.backend
	b.URL = h.URL
	proof, remote, degraded, err := r.pushDeliveryProof(context.Background(), s, client.New(b), b.Name, s.sid, true, session.ReadCursor{})
	if err != nil || degraded {
		t.Fatalf("push: degraded=%v err=%v", degraded, err)
	}
	pushed, err := os.ReadFile(remote)
	if err != nil || int64(sessionfile.LineCount(pushed)) != proof.to || proof.to != 4 {
		t.Fatalf("proof does not describe uploaded bytes: lines=%d to=%d err=%v", sessionfile.LineCount(pushed), proof.to, err)
	}
	if err := proof.confirm(b.Name, s.sid); !errors.Is(err, session.ErrSourceAhead) || proof.delivered() != 0 {
		t.Fatalf("unuploaded line was confirmed: delivered=%d err=%v", proof.delivered(), err)
	}
}
