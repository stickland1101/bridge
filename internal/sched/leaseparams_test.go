package sched

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func lpInput(now time.Time, ageMin float64, busy bool, remainingMin float64) LeaseParamInput {
	in := LeaseParamInput{
		Provider: "colab", Account: "a", Backend: "colab-a", ID: "lease-1",
		Status: "active", SessionsKnown: true,
		StartedAt: now.Add(-time.Duration(ageMin * float64(time.Minute))).Unix(),
	}
	if busy {
		in.Sessions = 2
	}
	if remainingMin > 0 {
		in.ExpiresAt = now.Add(time.Duration(remainingMin * float64(time.Minute))).Unix()
	}
	return in
}

func onlyRow(t *testing.T, f LeaseParamsFile) LeaseParamsLease {
	t.Helper()
	if len(f.Leases) != 1 {
		t.Fatalf("leases = %d, want 1: %+v", len(f.Leases), f.Leases)
	}
	return f.Leases[0]
}

func TestComputeLeaseParamsPiecewiseSurvival(t *testing.T) {
	now := time.Unix(1700000000, 0)
	hIdle := 1.0 / hazardIdleMedianMin
	hBusy := 1.0 / hazardBusyMedianMin

	// 空闲、年龄 10min：前 5min 空闲段 + 后 25min 长寿段（分段积分）。
	row := onlyRow(t, ComputeLeaseParams([]LeaseParamInput{lpInput(now, 10, false, 0)}, now))
	want30 := math.Exp(-(hIdle*5 + hazardSurvivorPerMin*25))
	if math.Abs(*row.S30m-want30) > 1e-9 {
		t.Fatalf("S30m = %v, want %v", *row.S30m, want30)
	}
	want2h := math.Exp(-(hIdle*5 + hazardSurvivorPerMin*115))
	if math.Abs(*row.S2h-want2h) > 1e-9 {
		t.Fatalf("S2h = %v, want %v", *row.S2h, want2h)
	}
	if row.Busy == nil || *row.Busy {
		t.Fatalf("busy = %v, want false", row.Busy)
	}
	if row.S30mSamples != 114 || row.RULSamples != 114 {
		t.Fatalf("idle model samples = %d/%d, want 114", row.S30mSamples, row.RULSamples)
	}

	// 忙碌、年龄 0：前 15min 忙碌段 + 后 15min 长寿段。
	row = onlyRow(t, ComputeLeaseParams([]LeaseParamInput{lpInput(now, 0, true, 0)}, now))
	want30 = math.Exp(-(hBusy*15 + hazardSurvivorPerMin*15))
	if math.Abs(*row.S30m-want30) > 1e-9 {
		t.Fatalf("busy S30m = %v, want %v", *row.S30m, want30)
	}
	if row.Busy == nil || !*row.Busy {
		t.Fatalf("busy = %v, want true", row.Busy)
	}
	if row.S30mSamples != 66 {
		t.Fatalf("busy model samples = %d, want 66", row.S30mSamples)
	}
	// RUL：年轻忙碌段积分不足 ln2 → 落到长寿段解。
	wantRULMin := 15 + (math.Log(2)-hBusy*15)/hazardSurvivorPerMin
	if math.Abs(*row.RULMedianS-wantRULMin*60) > 1e-6 {
		t.Fatalf("busy RUL = %v, want %v", *row.RULMedianS, wantRULMin*60)
	}

	// 年龄 ≥15min：纯长寿段。
	row = onlyRow(t, ComputeLeaseParams([]LeaseParamInput{lpInput(now, 60, false, 0)}, now))
	if want := math.Exp(-hazardSurvivorPerMin * 30); math.Abs(*row.S30m-want) > 1e-9 {
		t.Fatalf("survivor S30m = %v, want %v", *row.S30m, want)
	}
	if want := math.Log(2) / hazardSurvivorPerMin * 60; math.Abs(*row.RULMedianS-want) > 1e-6 {
		t.Fatalf("survivor RUL = %v, want %v", *row.RULMedianS, want)
	}
}

func TestComputeLeaseParamsRemainingTruncation(t *testing.T) {
	now := time.Unix(1700000000, 0)
	// 剩余 10min：S(2h) 只能算到剩余寿命为止，RUL 封顶剩余。
	in := lpInput(now, 60, false, 10)
	row := onlyRow(t, ComputeLeaseParams([]LeaseParamInput{in}, now))
	if want := math.Exp(-hazardSurvivorPerMin * 10); math.Abs(*row.S2h-want) > 1e-9 {
		t.Fatalf("truncated S2h = %v, want %v", *row.S2h, want)
	}
	if *row.RULMedianS != 600 {
		t.Fatalf("RUL capped = %v, want 600", *row.RULMedianS)
	}
}

func TestComputeLeaseParamsLiveFilterAndSamples(t *testing.T) {
	now := time.Unix(1700000000, 0)
	live := lpInput(now, 5, true, 0)
	kaggle := lpInput(now, 5, true, 0)
	kaggle.Provider = "kaggle"
	kaggle.Backend = "kaggle-a"
	unknown := lpInput(now, 5, false, 0)
	unknown.SessionsKnown = false
	unknown.Backend = "colab-b"
	stopped := lpInput(now, 5, false, 0)
	stopped.Status = "stopped"
	stopped.Backend = "colab-c"
	expired := lpInput(now, 5, false, 0)
	expired.ExpiresAt = now.Unix() - 60
	expired.Backend = "colab-d"
	draining := lpInput(now, 5, false, 0)
	draining.Draining = true
	draining.Backend = "colab-e"

	f := ComputeLeaseParams([]LeaseParamInput{live, kaggle, unknown, stopped, expired, draining}, now)
	if len(f.Leases) != 4 {
		t.Fatalf("live leases = %d, want 4 (stopped/expired excluded): %+v", len(f.Leases), f.Leases)
	}
	byBackend := map[string]LeaseParamsLease{}
	for _, r := range f.Leases {
		byBackend[r.Backend] = r
	}
	if got := byBackend["kaggle-a"]; got.S30mSamples != 0 {
		t.Fatalf("kaggle samples = %d, want 0 (unmeasured)", got.S30mSamples)
	}
	if got := byBackend["colab-b"]; got.Busy != nil || got.S30mSamples != 0 {
		t.Fatalf("unknown sessions: busy=%v samples=%d, want nil/0", got.Busy, got.S30mSamples)
	}
	if got := byBackend["colab-e"]; got.S30m == nil {
		t.Fatal("draining lease must be included")
	}
	if f.SamplesBasis == "" {
		t.Fatal("samples_basis missing")
	}
}

func TestWriteLeaseParamsAtomicAndWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "lease-params.json")
	now := time.Unix(1700000000, 0)
	w := &LeaseParamsWriter{
		Path:     path,
		Now:      func() time.Time { return now },
		Snapshot: func(time.Time) []LeaseParamInput { return []LeaseParamInput{lpInput(now, 30, true, 600)} },
	}
	if err := w.WriteOnce(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded LeaseParamsFile
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Leases) != 1 || decoded.Leases[0].Busy == nil || !*decoded.Leases[0].Busy {
		t.Fatalf("written file = %+v", decoded)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", st.Mode().Perm())
	}

	// Run：首轮立即写，ctx 取消后退出。
	path2 := filepath.Join(dir, "run", "lease-params.json")
	w2 := &LeaseParamsWriter{Path: path2, Interval: time.Hour, Snapshot: w.Snapshot}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w2.Run(ctx); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(path2); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run 首轮未写出")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	// 失败不破坏目标：目标路径是目录时 rename 必失败，目录内容不动。
	blocker := filepath.Join(dir, "blocker")
	if err := os.MkdirAll(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(blocker, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteLeaseParamsAtomic(blocker, decoded); err == nil {
		t.Fatal("写到目录路径应失败")
	}
	if b, _ := os.ReadFile(sentinel); string(b) != "keep" {
		t.Fatal("失败后旧内容被破坏")
	}
	// 父路径是普通文件时 MkdirAll 失败，同样不破坏既有文件。
	if err := WriteLeaseParamsAtomic(filepath.Join(sentinel, "x.json"), decoded); err == nil {
		t.Fatal("父路径为文件应失败")
	}
}
