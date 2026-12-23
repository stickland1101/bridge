package lanelledger

import (
	"context"
	"path/filepath"
	"testing"
)

// spawnCanaryLane builds the minimum lane row the counter reads. Spawn order is
// DispatchedAt; terminal time is FinishedAt. External presence is the only
// cancelled split.
func spawnCanaryLane(id string, spawnAt int64, state, external string) Lane {
	return Lane{
		LaneID: id, State: state, ExternalID: external,
		DispatchedAt: spawnAt, CreatedAt: spawnAt, UpdatedAt: spawnAt + 10,
		FinishedAt: spawnAt + 10,
	}
}

func TestComputeSpawnCanaryWindowAndSplit(t *testing.T) {
	const base int64 = 1_000_000
	twenty := func(state, extPrefix string) []Lane {
		out := make([]Lane, 0, 20)
		for i := 0; i < 20; i++ {
			out = append(out, spawnCanaryLane("ok-"+string(rune('a'+i)), base+int64(i), state, extPrefix+string(rune('a'+i))))
		}
		return out
	}

	cases := []struct {
		name        string
		lanes       []Lane
		opts        SpawnCanaryOptions
		wantVerdict string
		wantStreak  int
		wantCount   map[string]int
	}{
		{
			name:        "twenty consecutive successes pass",
			lanes:       twenty(StateSettled, "ext-"),
			wantVerdict: SpawnCanaryVerdictPass, wantStreak: 20,
			wantCount: map[string]int{SpawnOutcomeSuccess: 20},
		},
		{
			name:        "newest cancelled without external breaks at zero",
			lanes:       append([]Lane{spawnCanaryLane("bad", base+100, StateAbandoned, "")}, twenty(StateSettled, "ext-")...),
			wantVerdict: SpawnCanaryVerdictFail, wantStreak: 0,
			wantCount: map[string]int{SpawnOutcomeSuccess: 20, SpawnOutcomeCancelledNoExt: 1},
		},
		{
			name:        "cancelled with external is a separate class but still a break",
			lanes:       append([]Lane{spawnCanaryLane("bad-ext", base+100, StateAbandoned, "ext-established")}, twenty(StateSettled, "ext-")...),
			wantVerdict: SpawnCanaryVerdictFail, wantStreak: 0,
			wantCount: map[string]int{SpawnOutcomeSuccess: 20, SpawnOutcomeCancelledWithExt: 1},
		},
		{
			name: "nineteen successes then one cancellation is one short",
			lanes: append([]Lane{spawnCanaryLane("bad", base+50, StateAbandoned, "")},
				func() []Lane {
					out := twenty(StateSettled, "ext-")
					for i := range out {
						out[i].DispatchedAt += 100
						out[i].FinishedAt += 100
					}
					return out[:19]
				}()...),
			wantVerdict: SpawnCanaryVerdictFail, wantStreak: 19,
			wantCount: map[string]int{SpawnOutcomeSuccess: 19, SpawnOutcomeCancelledNoExt: 1},
		},
		{
			name: "since cutoff excludes an older cancellation",
			lanes: append([]Lane{spawnCanaryLane("old-bad", base, StateAbandoned, "")},
				func() []Lane {
					out := twenty(StateSettled, "ext-")
					for i := range out {
						out[i].DispatchedAt += 1000
						out[i].FinishedAt += 1000
					}
					return out
				}()...),
			opts:        SpawnCanaryOptions{SinceMS: base + 500},
			wantVerdict: SpawnCanaryVerdictPass, wantStreak: 20,
			wantCount: map[string]int{SpawnOutcomeSuccess: 20},
		},
		{
			name:        "pending newest blocks pass without being called cancelled",
			lanes:       append([]Lane{spawnCanaryLane("pending", base+100, StateRunning, "")}, twenty(StateSettled, "ext-")...),
			wantVerdict: SpawnCanaryVerdictHold, wantStreak: 20,
			wantCount: map[string]int{SpawnOutcomeSuccess: 20, SpawnOutcomePending: 1},
		},
		{
			name:        "terminal success without external is not a pass",
			lanes:       append([]Lane{spawnCanaryLane("no-ext", base+100, StateSettled, "")}, twenty(StateSettled, "ext-")...),
			wantVerdict: SpawnCanaryVerdictFail, wantStreak: 0,
			wantCount: map[string]int{SpawnOutcomeSuccess: 20, SpawnOutcomeNoExternal: 1},
		},
		{
			name: "spawn order wins over terminal time",
			lanes: func() []Lane {
				out := twenty(StateSettled, "ext-")
				// Newest spawn finishes earliest; it must still be row zero.
				out = append(out, spawnCanaryLane("newest", base+50, StateSettled, "ext-newest"))
				out[len(out)-1].FinishedAt = 1
				return out
			}(),
			opts:        SpawnCanaryOptions{Window: 21},
			wantVerdict: SpawnCanaryVerdictPass, wantStreak: 21,
			wantCount: map[string]int{SpawnOutcomeSuccess: 21},
		},
		{
			name: "empty ledger is hold not pass",
			opts: SpawnCanaryOptions{}, wantVerdict: SpawnCanaryVerdictHold, wantStreak: 0,
			wantCount: map[string]int{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeSpawnCanary(tc.lanes, tc.opts)
			if got.Verdict != tc.wantVerdict || got.Streak != tc.wantStreak {
				t.Fatalf("verdict=%s streak=%d want verdict=%s streak=%d reason=%s",
					got.Verdict, got.Streak, tc.wantVerdict, tc.wantStreak, got.Reason)
			}
			for k, want := range tc.wantCount {
				if got.Counts[k] != want {
					t.Fatalf("counts[%s]=%d want %d (all=%v)", k, got.Counts[k], want, got.Counts)
				}
			}
			if len(tc.lanes) == 0 && got.Remaining != got.Window {
				t.Fatalf("empty remaining=%d want window=%d", got.Remaining, got.Window)
			}
			if got.Verdict == SpawnCanaryVerdictPass {
				if !got.Pass {
					t.Fatalf("verdict pass but Pass=false: %+v", got)
				}
				for _, k := range []string{SpawnOutcomeCancelledNoExt, SpawnOutcomeCancelledWithExt, SpawnOutcomeNoExternal} {
					if got.WindowCounts[k] != 0 {
						t.Fatalf("passing window contains %s: %+v", k, got.WindowCounts)
					}
				}
			}
			if len(got.Rows) > got.Window {
				t.Fatalf("rows=%d exceed window=%d", len(got.Rows), got.Window)
			}
		})
	}
}

func TestReadSpawnCanaryFromUnifiedDB(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	l, err := Open(ctx, Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := l.Register(ctx, RegisterInput{
			LaneID: "lane-" + string(rune('a'+i)), State: StateSettled,
			ExternalID: "ext-" + string(rune('a'+i)), DispatchedAt: int64(100 + i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-bad", State: StateAbandoned, DispatchedAt: 104,
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := ReadSpawnCanary(ctx, dbPath, SpawnCanaryOptions{Window: 20})
	if err != nil {
		t.Fatal(err)
	}
	if got.Verdict != SpawnCanaryVerdictFail || got.Counts[SpawnOutcomeCancelledNoExt] != 1 ||
		got.Counts[SpawnOutcomeSuccess] != 3 || got.Source != SpawnCanarySource {
		t.Fatalf("got %+v", got)
	}

	missing, err := ReadSpawnCanary(ctx, filepath.Join(t.TempDir(), "absent.db"), SpawnCanaryOptions{})
	if err != nil {
		t.Fatalf("missing DB must be explicit unknown, not an error: %v", err)
	}
	if missing.Verdict != SpawnCanaryVerdictUnknown {
		t.Fatalf("missing DB verdict=%s want unknown", missing.Verdict)
	}
}
