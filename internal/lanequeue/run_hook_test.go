package lanequeue

import (
	"context"
	"testing"
	"time"
)

func TestEngineRunInvokesOnTickHook(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx, cancel := context.WithCancel(context.Background())
	seen := make(chan error, 1)
	eng := &Engine{
		Store: s,
		OnTick: func(res TickResult, err error) {
			select {
			case seen <- err:
			default:
			}
			cancel()
		},
		MaxBatch: 1,
	}
	eng.Run(ctx, time.Hour, nil)
	select {
	case err := <-seen:
		if err != nil {
			t.Fatalf("OnTick err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Engine.Run did not invoke OnTick")
	}
}
