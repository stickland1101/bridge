package execbeat

// End-to-end over the real relay tunnel: relay server + real tunnel mux +
// executor-side bridge server + control-plane consumer + bridge.db. Nothing is
// stubbed except the clock-free test timeouts.

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/execmodel"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/tunnel"
)

func TestConsumerThroughRealRelayTunnel(t *testing.T) {
	const (
		token = "0123456789abcdef0123456789abcdef"
		name  = "exec-a"
	)
	rs := relay.New(relay.Config{
		Token:    token,
		Backends: []string{name},
		Tunnel:   tunnel.Options{PingInterval: 50 * time.Millisecond, PongTimeout: 2 * time.Second},
	})
	reg := httptest.NewServer(rs.Handler())
	defer reg.Close()
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go rs.ServeBackend(backend, name)
	defer func() { backend.Close(); rs.Close() }()

	// 执行端：真的通过 relay 注册，并在隧道上跑 bridge server 的完整路由。
	mux, err := relay.Dial(context.Background(), "ws"+strings.TrimPrefix(reg.URL, "http")+relay.RegisterPath,
		name, token, tunnel.Options{PingInterval: 50 * time.Millisecond, PongTimeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("executor register: %v", err)
	}
	defer mux.Close()
	srv := server.New(server.Config{Name: name, Token: token, BridgeVersion: "vtest", MaxJobs: 2})
	httpSrv := &http.Server{Handler: srv.Handler()}
	go httpSrv.Serve(tunnel.NewListener(mux, "tunnel://"+name))
	defer httpSrv.Close()

	db, err := bridgedb.Open(context.Background(), bridgedb.Options{
		Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = New(Options{
			URL: "http://" + backend.Addr().String(), Token: token, Name: name,
			Config: execmodel.Config{IntervalMS: execmodel.MinInterval},
		}).Run(ctx, db)
	}()

	rec := waitState(t, db, name, execmodel.StateHealthy)
	if rec.Descriptor.Source != execmodel.SourceResident || rec.Descriptor.Version != "vtest" {
		t.Fatalf("descriptor over tunnel = %+v", rec.Descriptor)
	}
	if rec.Descriptor.MemTotalMB == nil && rec.Descriptor.MemAvailMB == nil {
		t.Fatalf("no memory telemetry over tunnel: %+v", rec.Descriptor)
	}
}
