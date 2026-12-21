package sessionclient

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/server"
)

func TestPumpExitErrorCodeClassifiedFromSubprocessStderr(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		want string
	}{
		{"model-503", "printf '%s\\n' 'HTTP 503 model overloaded' >&2; exit 7", "model_503"},
		{"path-env", "printf '%s\\n' 'env: node: No such file or directory' >&2; exit 3", "path_env"},
		{"generic", "printf '%s\\n' 'boom' >&2; exit 2", "adapter_exited"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, server.Config{})
			in := NewInput(1 << 20)
			var out, errOut syncBuf
			var lg logSink
			cfg := h.config(false, []string{"sh", "-c", tc.cmd}, in, &out, &lg)
			cfg.Stderr = &errOut
			cfg.MaxAttempts = 1
			cfg.FirstAttempts = 1
			cfg.BaseDelay = 5 * time.Millisecond
			cfg.MaxDelay = 20 * time.Millisecond
			cfg.PingEvery = time.Second
			res := Run(context.Background(), cfg)
			if !res.Exited || res.Code == 0 {
				t.Fatalf("应正常收到非 0 exit 帧: %+v\n%s", res, lg.dump())
			}
			if res.ErrorCode != tc.want {
				t.Fatalf("ErrorCode=%q want %q (reason=%q stderr=%q)", res.ErrorCode, tc.want, res.Reason, errOut.String())
			}
			if !strings.Contains(errOut.String(), "node") && !strings.Contains(errOut.String(), "503") &&
				!strings.Contains(errOut.String(), "boom") {
				t.Fatalf("stderr 未送达 sink: %q", errOut.String())
			}
		})
	}
}
