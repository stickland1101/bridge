package a2aserver

import (
	"context"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func TestBuildCardBindings(t *testing.T) {
	const runtimeURL = "https://runtime.example/a2a"
	tests := []struct {
		name     string
		bindings Bindings
		want     map[a2a.TransportProtocol]string
	}{
		{
			name: "default is JSON-RPC only",
			want: map[a2a.TransportProtocol]string{
				a2a.TransportProtocolJSONRPC: runtimeURL,
			},
		},
		{
			name:     "grpc only",
			bindings: Bindings{GRPCAddr: "127.0.0.1:18994"},
			want: map[a2a.TransportProtocol]string{
				a2a.TransportProtocolJSONRPC: runtimeURL,
				a2a.TransportProtocolGRPC:    "http://127.0.0.1:18994",
			},
		},
		{
			name:     "wildcard grpc address advertises loopback",
			bindings: Bindings{GRPCAddr: ":18995"},
			want: map[a2a.TransportProtocol]string{
				a2a.TransportProtocolJSONRPC: runtimeURL,
				a2a.TransportProtocolGRPC:    "http://127.0.0.1:18995",
			},
		},
		{
			name:     "rest only",
			bindings: Bindings{RESTPath: "/rest", BaseURL: "https://runtime.example"},
			want: map[a2a.TransportProtocol]string{
				a2a.TransportProtocolJSONRPC:  runtimeURL,
				a2a.TransportProtocolHTTPJSON: "https://runtime.example/rest",
			},
		},
		{
			name:     "all three",
			bindings: Bindings{GRPCAddr: "127.0.0.1:18994", RESTPath: "/rest/", BaseURL: "https://runtime.example/"},
			want: map[a2a.TransportProtocol]string{
				a2a.TransportProtocolJSONRPC:  runtimeURL,
				a2a.TransportProtocolGRPC:     "http://127.0.0.1:18994",
				a2a.TransportProtocolHTTPJSON: "https://runtime.example/rest",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCardConfig(BackendClaude)
			cfg.Bindings = tc.bindings
			card, err := BuildCard(context.Background(), cfg)
			if err != nil {
				t.Fatalf("BuildCard: %v", err)
			}
			if len(card.SupportedInterfaces) != len(tc.want) {
				t.Fatalf("SupportedInterfaces = %d, want %d: %+v", len(card.SupportedInterfaces), len(tc.want), card.SupportedInterfaces)
			}
			seen := make(map[a2a.TransportProtocol]bool, len(card.SupportedInterfaces))
			for _, iface := range card.SupportedInterfaces {
				if iface == nil {
					t.Fatal("nil interface in card")
				}
				if seen[iface.ProtocolBinding] {
					t.Errorf("duplicate protocol binding %q", iface.ProtocolBinding)
				}
				seen[iface.ProtocolBinding] = true
				wantURL, ok := tc.want[iface.ProtocolBinding]
				if !ok {
					t.Errorf("unexpected protocol binding %q", iface.ProtocolBinding)
					continue
				}
				if iface.URL != wantURL {
					t.Errorf("protocol %q URL = %q, want %q", iface.ProtocolBinding, iface.URL, wantURL)
				}
				if iface.ProtocolVersion != a2a.Version {
					t.Errorf("protocol %q version = %q, want %q", iface.ProtocolBinding, iface.ProtocolVersion, a2a.Version)
				}
			}
			if len(seen) != len(tc.want) {
				t.Errorf("protocol set = %v, want %v", seen, tc.want)
			}
		})
	}
}

func TestBuildCardAllBindingsAreDistinct(t *testing.T) {
	cfg := testCardConfig(BackendClaude)
	cfg.Bindings = Bindings{GRPCAddr: "127.0.0.1:18994", RESTPath: "/rest", BaseURL: "https://runtime.example"}
	card, err := BuildCard(context.Background(), cfg)
	if err != nil {
		t.Fatalf("BuildCard: %v", err)
	}
	want := map[a2a.TransportProtocol]bool{
		a2a.TransportProtocolJSONRPC:  true,
		a2a.TransportProtocolGRPC:     true,
		a2a.TransportProtocolHTTPJSON: true,
	}
	if len(card.SupportedInterfaces) != 3 {
		t.Fatalf("all bindings: got %d interfaces, want 3", len(card.SupportedInterfaces))
	}
	for _, iface := range card.SupportedInterfaces {
		if !want[iface.ProtocolBinding] {
			t.Errorf("unexpected binding %q", iface.ProtocolBinding)
		}
		delete(want, iface.ProtocolBinding)
	}
	if len(want) != 0 {
		t.Errorf("missing bindings: %v", want)
	}
}

func TestBindingsValidate(t *testing.T) {
	tests := []struct {
		name     string
		bindings Bindings
		wantErr  bool
	}{
		{name: "empty disables both", bindings: Bindings{}},
		{name: "whitespace disables both", bindings: Bindings{GRPCAddr: "  ", RESTPath: " "}},
		{name: "valid grpc", bindings: Bindings{GRPCAddr: "127.0.0.1:18994"}},
		{name: "valid wildcard grpc", bindings: Bindings{GRPCAddr: ":18994"}},
		{name: "valid rest", bindings: Bindings{RESTPath: "/rest"}},
		{name: "grpc without port", bindings: Bindings{GRPCAddr: "127.0.0.1"}, wantErr: true},
		{name: "grpc with bad port", bindings: Bindings{GRPCAddr: "127.0.0.1:http"}, wantErr: true},
		{name: "grpc with out-of-range port", bindings: Bindings{GRPCAddr: "127.0.0.1:70000"}, wantErr: true},
		{name: "grpc with too many colons", bindings: Bindings{GRPCAddr: "[::1]:18994"}, wantErr: false},
		{name: "rest without leading slash", bindings: Bindings{RESTPath: "rest"}, wantErr: true},
		{name: "rest cannot be root", bindings: Bindings{RESTPath: "/"}, wantErr: true},
		{name: "rest with query", bindings: Bindings{RESTPath: "/rest?x=1"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.bindings.Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("Validate(%+v) = %v, wantErr %v", tc.bindings, err, tc.wantErr)
			}
		})
	}
}

func TestBuildCardRejectsInvalidBindings(t *testing.T) {
	for _, b := range []Bindings{
		{GRPCAddr: "127.0.0.1"},
		{RESTPath: "rest"},
	} {
		cfg := testCardConfig(BackendClaude)
		cfg.Bindings = b
		if _, err := BuildCard(context.Background(), cfg); err == nil {
			t.Errorf("BuildCard(%+v) = nil error, want rejection", b)
		}
	}
}

func TestNewServerRejectsInvalidBindings(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    Bindings
	}{
		{name: "bad grpc address", b: Bindings{GRPCAddr: "not-an-address"}},
		{name: "bad rest prefix", b: Bindings{RESTPath: "rest"}},
		{name: "rest conflicts with rpc path", b: Bindings{RESTPath: "/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec, err := NewExecutor(ExecutorConfig{Backend: "claude", Runner: newFakeRunner(nil)})
			if err != nil {
				t.Fatalf("NewExecutor: %v", err)
			}
			if _, err := NewServer(Config{
				Card:     testCardConfig(BackendClaude),
				Executor: exec,
				Bindings: tc.b,
			}); err == nil {
				t.Errorf("NewServer(%+v) = nil error, want rejection", tc.b)
			}
		})
	}
}
