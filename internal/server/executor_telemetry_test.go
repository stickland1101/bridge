package server

import (
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/execmodel"
)

func dialTelemetry(t *testing.T, baseURL string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/v1/executor/telemetry"
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, err := auth.NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set(auth.HeaderVer, auth.SigVersion)
	h.Set(auth.HeaderNonce, nonce)
	h.Set(auth.HeaderTs, ts)
	h.Set(auth.HeaderSig, auth.Sign(testToken, ts, nonce, http.MethodGet, "/v1/executor/telemetry", "", ""))
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, h)
	if err != nil {
		t.Fatalf("dial telemetry: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func readFrame(t *testing.T, conn *websocket.Conn) execmodel.Frame {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var f execmodel.Frame
	if err := conn.ReadJSON(&f); err != nil {
		t.Fatalf("read telemetry frame: %v", err)
	}
	return f.Normalize()
}

func TestExecutorTelemetryPushResident(t *testing.T) {
	ts, _ := newResumableTestServer(t, Config{AllowSession: true, BridgeVersion: "vtest"})
	conn := dialTelemetry(t, ts.URL)
	if err := conn.WriteJSON(execmodel.Config{IntervalMS: execmodel.MinInterval}); err != nil {
		t.Fatal(err)
	}
	f := readFrame(t, conn)
	if f.V != execmodel.FrameVersion || f.Seq != 1 || f.SentAtMS <= 0 {
		t.Fatalf("frame header = %+v", f)
	}
	d := f.Executor
	if d.Name != "t" || d.OS != runtime.GOOS || d.Version != "vtest" {
		t.Fatalf("descriptor identity = %+v", d)
	}
	if d.Source != execmodel.SourceResident || d.Lease.Kind != "" {
		t.Fatalf("resident source = %q lease=%+v", d.Source, d.Lease)
	}
	if d.CPUCores == nil || *d.CPUCores <= 0 || d.Sessions == nil || d.UptimeS == nil {
		t.Fatalf("resources missing: %+v", d)
	}
	wantCap := map[string]bool{"exec": false, "fs": false, "session": false}
	for _, c := range d.Capabilities {
		if _, ok := wantCap[c]; ok {
			wantCap[c] = true
		}
	}
	for c, ok := range wantCap {
		if !ok {
			t.Fatalf("capability %q missing from %v", c, d.Capabilities)
		}
	}
	// 第二帧：同一连接上序号递增（配置更新不打断流）。
	if err := conn.WriteJSON(execmodel.Config{IntervalMS: execmodel.MinInterval}); err != nil {
		t.Fatal(err)
	}
	if f2 := readFrame(t, conn); f2.Seq != 2 {
		t.Fatalf("second frame seq=%d, want 2", f2.Seq)
	}
}

func TestExecutorTelemetryPushLease(t *testing.T) {
	t.Setenv("BRIDGE_RUNTIME_KIND", "colab")
	t.Setenv("BRIDGE_RUNTIME_ID", "lease-42")
	t.Setenv("BRIDGE_LEASE_STATUS", "active")
	t.Setenv("BRIDGE_LEASE_EXPIRES_AT", "1900000000")
	t.Setenv("BRIDGE_ACCELERATOR", "T4")
	ts, _ := newResumableTestServer(t, Config{BridgeVersion: "vtest"})
	conn := dialTelemetry(t, ts.URL)
	if err := conn.WriteJSON(execmodel.Config{IntervalMS: execmodel.MinInterval}); err != nil {
		t.Fatal(err)
	}
	d := readFrame(t, conn).Executor
	if d.Source != execmodel.SourceColab {
		t.Fatalf("lease source = %q", d.Source)
	}
	if d.Lease.Kind != "colab" || d.Lease.ID != "lease-42" || d.Lease.ExpiresAtMS != 1900000000*1000 || d.Lease.Accelerator != "T4" {
		t.Fatalf("lease = %+v", d.Lease)
	}
}

func TestExecutorTelemetryRequiresAuth(t *testing.T) {
	ts, _ := newResumableTestServer(t, Config{})
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/executor/telemetry"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil {
		conn.Close()
		t.Fatal("unsigned telemetry dial succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp=%v err=%v, want 401", resp, err)
	}
}
