package procsample

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

func TestTreeRSSSumsDescendants(t *testing.T) {
	list := []client.Proc{
		{PID: 100, PPID: 1, RSSM: 10},
		{PID: 101, PPID: 100, RSSM: 20},
		{PID: 102, PPID: 101, RSSM: 5},
		{PID: 200, PPID: 1, RSSM: 999},
	}
	rss, n := TreeRSS(list, 100)
	if rss != 35 || n != 3 {
		t.Fatalf("rss=%d procs=%d", rss, n)
	}
	if rss, n := TreeRSS(list, 404); rss != 0 || n != 0 {
		t.Fatalf("missing pid: rss=%d procs=%d", rss, n)
	}
}

func TestTreeAggregateSumsRSSAndCPU(t *testing.T) {
	nodes := []Node{
		{PID: 1, PPID: 0, RSSMB: 10, CPUMs: 5},
		{PID: 2, PPID: 1, RSSMB: 20, CPUMs: 10},
		{PID: 3, PPID: 2, RSSMB: 5, CPUMs: 0},
		{PID: 4, PPID: 100, RSSMB: 99, CPUMs: 99},
	}
	st := TreeAggregate(nodes, 1)
	if st.RSSMB != 35 || st.CPUMs != 15 || st.Procs != 3 {
		t.Fatalf("stats=%+v want rss=35 cpu=15 procs=3", st)
	}
	// Defensive cycle safety.
	cyc := []Node{{PID: 5, PPID: 6, RSSMB: 1}, {PID: 6, PPID: 5, RSSMB: 2}}
	if got := TreeAggregate(cyc, 5); got.RSSMB != 3 || got.Procs != 2 {
		t.Fatalf("cycle stats=%+v", got)
	}
}

func TestSampleStopsWithoutPID(t *testing.T) {
	peak := atomic.Int64{}
	stop := make(chan struct{})
	close(stop)
	done := make(chan struct{})
	go func() {
		Sample(context.Background(), nil, make(chan int), stop, time.Millisecond,
			false, nil, &peak)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop 关闭后 Sample 应立即返回")
	}
}
