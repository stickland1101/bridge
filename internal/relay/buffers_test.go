package relay

import "testing"

func TestRelayBufferDefaults(t *testing.T) {
	t.Setenv("BRIDGE_RELAY_COPY_BUFFER", "")
	t.Setenv("BRIDGE_RELAY_WS_BUFFER", "")
	s := New(Config{Logf: func(string, ...any) {}})
	if s.upgrader.ReadBufferSize != DefaultWSBufferSize || s.upgrader.WriteBufferSize != DefaultWSBufferSize {
		t.Fatalf("ws buffers = %d/%d, want %d", s.upgrader.ReadBufferSize, s.upgrader.WriteBufferSize, DefaultWSBufferSize)
	}
	bp := s.copyPool.New().(*[]byte)
	if len(*bp) != DefaultCopyBufferSize {
		t.Fatalf("copy buffer = %d, want %d", len(*bp), DefaultCopyBufferSize)
	}
}

func TestRelayBufferEnvAndClamp(t *testing.T) {
	t.Setenv("BRIDGE_RELAY_COPY_BUFFER", "8192")
	t.Setenv("BRIDGE_RELAY_WS_BUFFER", "12288")
	s := New(Config{Logf: func(string, ...any) {}})
	if s.upgrader.ReadBufferSize != 12288 || s.upgrader.WriteBufferSize != 12288 {
		t.Fatalf("ws env buffer = %d/%d, want 12288", s.upgrader.ReadBufferSize, s.upgrader.WriteBufferSize)
	}
	bp := s.copyPool.New().(*[]byte)
	if len(*bp) != 8192 {
		t.Fatalf("copy env buffer = %d, want 8192", len(*bp))
	}

	low := New(Config{CopyBufferSize: 1, WSBufferSize: 1, Logf: func(string, ...any) {}})
	if got := len(*low.copyPool.New().(*[]byte)); got != MinRelayBufferSize {
		t.Fatalf("low clamp = %d, want %d", got, MinRelayBufferSize)
	}
	if low.upgrader.ReadBufferSize != MinRelayBufferSize {
		t.Fatalf("low ws clamp = %d, want %d", low.upgrader.ReadBufferSize, MinRelayBufferSize)
	}
	high := New(Config{CopyBufferSize: 1 << 30, WSBufferSize: 1 << 30, Logf: func(string, ...any) {}})
	if got := len(*high.copyPool.New().(*[]byte)); got != MaxRelayBufferSize {
		t.Fatalf("high clamp = %d, want %d", got, MaxRelayBufferSize)
	}
	if high.upgrader.ReadBufferSize != MaxRelayBufferSize {
		t.Fatalf("high ws clamp = %d, want %d", high.upgrader.ReadBufferSize, MaxRelayBufferSize)
	}
}
