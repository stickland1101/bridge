package main

// checkpoint 兜底（applyCheckpointFallback）表测：收获不完整（warnings/
// Dropped）且无控制面快照时补走 checkpoint 并合并结果；有快照/收获完整/
// 无收获时不走。合并口径：Restored/Recovery/Warnings 追加、Patched 移除
// 已被 checkpoint 恢复的目录、Note 按双方有无拼接。

import (
	"errors"
	"reflect"
	"testing"
)

func harvestWith(warnings, dropped []string) *isolationHarvest {
	h := &isolationHarvest{Dropped: dropped}
	if len(warnings) > 0 {
		h.Dirs = []*isoDirHarvest{{Path: "/tmp/lane-a", Warnings: warnings}}
	}
	return h
}

func TestApplyCheckpointFallbackGate(t *testing.T) {
	base := isoRestoreResult{Restored: []string{"/tmp/lane-a"}, Note: "iso"}
	ck := isoRestoreResult{Restored: []string{"/tmp/lane-b"}, Note: "ck"}
	cases := []struct {
		name     string
		snap     *gitSnapshot
		harvest  *isolationHarvest
		wantCall bool
	}{
		{"warnings only", nil, harvestWith([]string{"w"}, nil), true},
		{"dropped only", nil, harvestWith(nil, []string{"/tmp/lane-c"}), true},
		{"warnings and dropped", nil, harvestWith([]string{"w"}, []string{"/tmp/lane-c"}), true},
		{"complete harvest", nil, harvestWith(nil, nil), false},
		{"snapshot wins over warnings", &gitSnapshot{}, harvestWith([]string{"w"}, nil), false},
		{"snapshot wins over dropped", &gitSnapshot{}, harvestWith(nil, []string{"/tmp/lane-c"}), false},
		{"snapshot and complete", &gitSnapshot{}, harvestWith(nil, nil), false},
		{"nil harvest", nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, logs := 0, 0
			got := applyCheckpointFallback(base, tc.snap, tc.harvest,
				func() (isoRestoreResult, error) { calls++; return ck, nil },
				func(isoRestoreResult, error) { logs++ })
			wantCalls := 0
			want := base
			if tc.wantCall {
				wantCalls = 1
				want = isoRestoreResult{
					Restored: []string{"/tmp/lane-a", "/tmp/lane-b"},
					Note:     "iso；ck",
				}
			}
			if calls != wantCalls || logs != wantCalls {
				t.Fatalf("restore calls=%d logs=%d, want %d each", calls, logs, wantCalls)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestApplyCheckpointFallbackMerge(t *testing.T) {
	harvest := harvestWith([]string{"w"}, nil)
	cases := []struct {
		name string
		iso  isoRestoreResult
		ck   isoRestoreResult
		err  error
		want isoRestoreResult
	}{
		{
			name: "merge removes restored from patched",
			iso: isoRestoreResult{
				Restored: []string{"/a"}, Patched: []string{"/b", "/c", "/d"},
				Warnings: []string{"w1"}, Recovery: []string{"r1"}, Note: "iso",
			},
			ck: isoRestoreResult{
				Restored: []string{"/c", "/e"}, Warnings: []string{"w2"},
				Recovery: []string{"r2"}, Note: "ck",
			},
			want: isoRestoreResult{
				Restored: []string{"/a", "/c", "/e"}, Patched: []string{"/b", "/d"},
				Warnings: []string{"w1", "w2"}, Recovery: []string{"r1", "r2"},
				Note: "iso；ck",
			},
		},
		{
			name: "all patched restored",
			iso:  isoRestoreResult{Patched: []string{"/b", "/c"}},
			ck:   isoRestoreResult{Restored: []string{"/c", "/b"}},
			want: isoRestoreResult{Restored: []string{"/c", "/b"}, Patched: []string{}},
		},
		{
			name: "no patched overlap keeps patched",
			iso:  isoRestoreResult{Patched: []string{"/b"}, Note: "iso"},
			ck:   isoRestoreResult{Restored: []string{"/e"}},
			want: isoRestoreResult{Restored: []string{"/e"}, Patched: []string{"/b"}, Note: "iso"},
		},
		{
			name: "note only from checkpoint",
			iso:  isoRestoreResult{Restored: []string{"/a"}},
			ck:   isoRestoreResult{Restored: []string{"/e"}, Note: "ck"},
			want: isoRestoreResult{Restored: []string{"/a", "/e"}, Note: "ck"},
		},
		{
			name: "no notes",
			iso:  isoRestoreResult{},
			ck:   isoRestoreResult{Restored: []string{"/e"}},
			want: isoRestoreResult{Restored: []string{"/e"}},
		},
		{
			name: "empty checkpoint result changes nothing",
			iso: isoRestoreResult{
				Restored: []string{"/a"}, Patched: []string{"/b"},
				Warnings: []string{"w1"}, Note: "iso",
			},
			ck: isoRestoreResult{Warnings: []string{"w2"}, Note: "ck"},
			want: isoRestoreResult{
				Restored: []string{"/a"}, Patched: []string{"/b"},
				Warnings: []string{"w1"}, Note: "iso",
			},
		},
		{
			name: "restore error still merges restored",
			iso:  isoRestoreResult{Patched: []string{"/b", "/c"}, Note: "iso"},
			ck:   isoRestoreResult{Restored: []string{"/c"}, Note: "ck"},
			err:  errors.New("boom"),
			want: isoRestoreResult{
				Restored: []string{"/c"}, Patched: []string{"/b"}, Note: "iso；ck",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var loggedRes isoRestoreResult
			var loggedErr error
			logs := 0
			got := applyCheckpointFallback(tc.iso, nil, harvest,
				func() (isoRestoreResult, error) { return tc.ck, tc.err },
				func(ckRes isoRestoreResult, err error) {
					logs++
					loggedRes, loggedErr = ckRes, err
				})
			if logs != 1 {
				t.Fatalf("logf calls=%d, want 1", logs)
			}
			if !reflect.DeepEqual(loggedRes, tc.ck) || !errors.Is(loggedErr, tc.err) {
				t.Fatalf("logged (%+v, %v), want (%+v, %v)", loggedRes, loggedErr, tc.ck, tc.err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
