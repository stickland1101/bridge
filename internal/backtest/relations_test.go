package backtest

import (
	"reflect"
	"strings"
	"testing"
)

func relationBaseSnapshot() RelationSnapshot {
	return RelationSnapshot{
		NowMS: 1000,
		Lanes: []LaneRelation{{
			LaneID: "lane-a", LeaseID: "lease-1", LeaseEpoch: 3, State: "active",
		}},
		Leases: []LeaseRelation{{
			LeaseID: "lease-1", LaneID: "lane-a", Backend: "colab-a", Epoch: 3, ExpiresAtMS: 5000,
		}},
		Backtests: []BacktestRelation{
			{
				DispatchID: "bt-check-1", LaneID: "lane-a", TaskClass: "backtest.check",
				LeaseID: "lease-1", LeaseEpoch: 3, State: "completed",
			},
			{
				DispatchID: "bt-gate-1", LaneID: "lane-a", TaskClass: "backtest.gate",
				DependsOn: []string{"bt-check-1"}, LeaseID: "lease-1", LeaseEpoch: 3, State: "queued",
			},
			{
				DispatchID: "bt-post-1", LaneID: "lane-a", TaskClass: "backtest.post",
				DependsOn: []string{"bt-gate-1"}, LeaseID: "lease-1", LeaseEpoch: 3, State: "queued",
			},
		},
	}
}

func mustBuild(t *testing.T, snapshot RelationSnapshot, opts RelationOptions) *RelationView {
	t.Helper()
	view, err := BuildRelationView(snapshot, opts)
	if err != nil {
		t.Fatalf("BuildRelationView: %v", err)
	}
	return view
}

func diagnosticCodes(view *RelationView) []string {
	var out []string
	for _, diag := range view.Diagnostics() {
		out = append(out, diag.Code)
	}
	return out
}

func blockerCodes(readiness RelationReadiness) []string {
	var out []string
	for _, blocker := range readiness.Blockers {
		out = append(out, blocker.Code)
	}
	return out
}

func TestRelationViewHappyPathAndReadiness(t *testing.T) {
	view := mustBuild(t, relationBaseSnapshot(), RelationOptions{})

	if len(view.Diagnostics()) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", view.Diagnostics())
	}
	if len(view.Cycles()) != 0 {
		t.Fatalf("unexpected cycles: %v", view.Cycles())
	}
	if got := view.Dependencies("bt-gate-1"); !reflect.DeepEqual(got, []string{"bt-check-1"}) {
		t.Fatalf("dependencies = %v", got)
	}
	if got := view.Dependents("bt-check-1"); !reflect.DeepEqual(got, []string{"bt-gate-1"}) {
		t.Fatalf("dependents = %v", got)
	}

	gate, err := view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if !gate.Ready || len(gate.Blockers) != 0 {
		t.Fatalf("gate readiness = %+v, want ready", gate)
	}

	post, err := view.Readiness("bt-post-1")
	if err != nil {
		t.Fatal(err)
	}
	if post.Ready {
		t.Fatalf("post readiness = %+v, want blocked by pending gate", post)
	}
	if got := blockerCodes(post); !reflect.DeepEqual(got, []string{"dependency_pending"}) {
		t.Fatalf("post blocker codes = %v", got)
	}

	check, err := view.Readiness("bt-check-1")
	if err != nil {
		t.Fatal(err)
	}
	if check.Ready || !reflect.DeepEqual(blockerCodes(check), []string{"task_terminal"}) {
		t.Fatalf("completed check readiness = %+v", check)
	}

	if _, err := view.Readiness("bt-missing"); err == nil {
		t.Fatal("Readiness(bt-missing) = nil error, want error")
	}
}

func TestRelationLeaseExpiryBlocksReadiness(t *testing.T) {
	snapshot := relationBaseSnapshot()
	snapshot.NowMS = 6000
	view := mustBuild(t, snapshot, RelationOptions{})

	gate, err := view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if gate.Ready {
		t.Fatalf("gate readiness = %+v, want blocked by expired lease", gate)
	}
	if got := blockerCodes(gate); !reflect.DeepEqual(got, []string{"lease_expired"}) {
		t.Fatalf("gate blocker codes = %v", got)
	}
	codes := diagnosticCodes(view)
	if !containsString(codes, "lease_expired") {
		t.Fatalf("diagnostics = %v, want lease_expired", codes)
	}

	released := relationBaseSnapshot()
	released.NowMS = 1000
	released.Leases[0].ReleasedAtMS = 900
	view = mustBuild(t, released, RelationOptions{})
	gate, err = view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := blockerCodes(gate); !reflect.DeepEqual(got, []string{"lease_expired"}) {
		t.Fatalf("released lease blocker codes = %v", got)
	}
}

func TestRelationLeaseEpochMismatch(t *testing.T) {
	snapshot := relationBaseSnapshot()
	snapshot.Backtests[1].LeaseEpoch = 2
	snapshot.Lanes[0].LeaseEpoch = 2
	view := mustBuild(t, snapshot, RelationOptions{})

	codes := diagnosticCodes(view)
	for _, want := range []string{"backtest_lease_epoch_mismatch", "lane_lease_epoch_mismatch"} {
		if !containsString(codes, want) {
			t.Fatalf("diagnostics = %v, want %s", codes, want)
		}
	}
	gate, err := view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := blockerCodes(gate); !reflect.DeepEqual(got, []string{"lease_epoch_mismatch"}) {
		t.Fatalf("gate blocker codes = %v", got)
	}
}

func TestRelationDependencyFailureAndUnknown(t *testing.T) {
	snapshot := relationBaseSnapshot()
	snapshot.Backtests[0].State = "failed"
	view := mustBuild(t, snapshot, RelationOptions{})
	gate, err := view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := blockerCodes(gate); !reflect.DeepEqual(got, []string{"dependency_failed"}) {
		t.Fatalf("failed dependency blocker codes = %v", got)
	}

	snapshot = relationBaseSnapshot()
	snapshot.Backtests[0].State = "unknown"
	view = mustBuild(t, snapshot, RelationOptions{})
	gate, err = view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := blockerCodes(gate); !reflect.DeepEqual(got, []string{"dependency_unknown"}) {
		t.Fatalf("unknown dependency blocker codes = %v", got)
	}
}

func TestRelationImplicitStageBarrier(t *testing.T) {
	snapshot := RelationSnapshot{
		NowMS:  1000,
		Lanes:  []LaneRelation{{LaneID: "lane-a", LeaseID: "lease-1", LeaseEpoch: 1}},
		Leases: []LeaseRelation{{LeaseID: "lease-1", LaneID: "lane-a", Epoch: 1, ExpiresAtMS: 5000}},
		Backtests: []BacktestRelation{
			{DispatchID: "bt-check-1", LaneID: "lane-a", Kind: TaskKindCheck, State: "queued"},
			{DispatchID: "bt-gate-1", LaneID: "lane-a", Kind: TaskKindGate, State: "queued"},
		},
	}
	view := mustBuild(t, snapshot, RelationOptions{})
	gate, err := view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if !gate.Ready {
		t.Fatalf("gate without barrier = %+v, want ready", gate)
	}

	view = mustBuild(t, snapshot, RelationOptions{ImplicitStageBarrier: true})
	gate, err = view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := blockerCodes(gate); !reflect.DeepEqual(got, []string{"stage_barrier"}) {
		t.Fatalf("barrier blocker codes = %v", got)
	}
}

func TestRelationStageOrderAndCycle(t *testing.T) {
	snapshot := RelationSnapshot{
		Backtests: []BacktestRelation{
			{DispatchID: "bt-check-1", LaneID: "lane-a", Kind: TaskKindCheck, DependsOn: []string{"bt-gate-1"}, State: "queued"},
			{DispatchID: "bt-gate-1", LaneID: "lane-a", Kind: TaskKindGate, DependsOn: []string{"bt-post-1"}, State: "queued"},
			{DispatchID: "bt-post-1", LaneID: "lane-a", Kind: TaskKindPost, DependsOn: []string{"bt-gate-1"}, State: "queued"},
		},
	}
	view := mustBuild(t, snapshot, RelationOptions{})

	codes := diagnosticCodes(view)
	if !containsString(codes, "dependency_stage_order") {
		t.Fatalf("diagnostics = %v, want dependency_stage_order", codes)
	}
	if !containsString(codes, "dependency_cycle") {
		t.Fatalf("diagnostics = %v, want dependency_cycle", codes)
	}
	cycles := view.Cycles()
	if len(cycles) != 1 || !reflect.DeepEqual(cycles[0], []string{"bt-gate-1", "bt-post-1"}) {
		t.Fatalf("cycles = %v", cycles)
	}
}

func TestRelationMissingReferences(t *testing.T) {
	snapshot := RelationSnapshot{
		NowMS:  1000,
		Lanes:  []LaneRelation{{LaneID: "lane-a", LeaseID: "lease-missing"}},
		Leases: []LeaseRelation{{LeaseID: "lease-1", LaneID: "lane-missing", ExpiresAtMS: 5000}},
		Backtests: []BacktestRelation{{
			DispatchID: "bt-x", LaneID: "lane-missing", Kind: TaskKindGate,
			LeaseID: "lease-missing", DependsOn: []string{"bt-missing"}, State: "queued",
		}},
	}
	view := mustBuild(t, snapshot, RelationOptions{})

	codes := diagnosticCodes(view)
	for _, want := range []string{
		"lane_lease_missing", "lease_lane_missing", "backtest_lane_missing",
		"backtest_lease_missing", "dependency_missing",
	} {
		if !containsString(codes, want) {
			t.Fatalf("diagnostics = %v, want %s", codes, want)
		}
	}
	readiness, err := view.Readiness("bt-x")
	if err != nil {
		t.Fatal(err)
	}
	blockers := blockerCodes(readiness)
	for _, want := range []string{"lane_missing", "lease_missing", "dependency_missing"} {
		if !containsString(blockers, want) {
			t.Fatalf("blockers = %v, want %s", blockers, want)
		}
	}
}

func TestRelationDeterministicOrdering(t *testing.T) {
	a := relationBaseSnapshot()
	b := relationBaseSnapshot()
	for i, j := 0, len(b.Backtests)-1; i < j; i, j = i+1, j-1 {
		b.Backtests[i], b.Backtests[j] = b.Backtests[j], b.Backtests[i]
	}
	for i := range b.Backtests {
		deps := b.Backtests[i].DependsOn
		for l, r := 0, len(deps)-1; l < r; l, r = l+1, r-1 {
			deps[l], deps[r] = deps[r], deps[l]
		}
	}

	va := mustBuild(t, a, RelationOptions{})
	vb := mustBuild(t, b, RelationOptions{})
	if !reflect.DeepEqual(va.Edges(), vb.Edges()) {
		t.Fatalf("edges differ:\n%v\n%v", va.Edges(), vb.Edges())
	}
	if !reflect.DeepEqual(va.Diagnostics(), vb.Diagnostics()) {
		t.Fatalf("diagnostics differ")
	}
	if !reflect.DeepEqual(va.Cycles(), vb.Cycles()) {
		t.Fatalf("cycles differ")
	}
	if !reflect.DeepEqual(va.Snapshot(), vb.Snapshot()) {
		t.Fatalf("snapshots differ")
	}
}

func TestRelationSnapshotIsDefensiveCopy(t *testing.T) {
	view := mustBuild(t, relationBaseSnapshot(), RelationOptions{})

	bt, ok := view.Backtest("bt-gate-1")
	if !ok {
		t.Fatal("bt-gate-1 missing")
	}
	bt.DependsOn[0] = "mutated"
	again, _ := view.Backtest("bt-gate-1")
	if again.DependsOn[0] != "bt-check-1" {
		t.Fatalf("Backtest returned shared slice: %v", again.DependsOn)
	}

	edges := view.Edges()
	edges[0].To.ID = "mutated"
	if view.Edges()[0].To.ID == "mutated" {
		t.Fatal("Edges returned shared slice")
	}
}

func TestRelationSnapshotNormalizesDefaults(t *testing.T) {
	view := mustBuild(t, RelationSnapshot{
		Backtests: []BacktestRelation{{
			DispatchID: " bt-1 ", Kind: TaskKindCheck, DependsOn: []string{" bt-2 "},
		}, {
			DispatchID: "bt-2", TaskClass: " BACKTEST.GATE ",
		}},
	}, RelationOptions{})

	snapshot := view.Snapshot()
	if snapshot.Backtests[0].DispatchID != "bt-1" || snapshot.Backtests[0].TaskClass != "backtest.check" {
		t.Fatalf("normalized backtest = %+v", snapshot.Backtests[0])
	}
	if snapshot.Backtests[0].State != relationStateUnknown {
		t.Fatalf("state = %q, want unknown", snapshot.Backtests[0].State)
	}
	if got := snapshot.Backtests[0].DependsOn; !reflect.DeepEqual(got, []string{"bt-2"}) {
		t.Fatalf("depends_on = %v", got)
	}
	if snapshot.Backtests[1].Kind != TaskKindGate || snapshot.Backtests[1].TaskClass != "backtest.gate" {
		t.Fatalf("normalized gate = %+v", snapshot.Backtests[1])
	}
}

func TestRelationStructuralErrors(t *testing.T) {
	tests := []struct {
		name     string
		snapshot RelationSnapshot
		want     string
	}{
		{
			name:     "empty lane id",
			snapshot: RelationSnapshot{Lanes: []LaneRelation{{}}},
			want:     "lane_id",
		},
		{
			name: "duplicate lane",
			snapshot: RelationSnapshot{Lanes: []LaneRelation{
				{LaneID: "l"}, {LaneID: "l"},
			}},
			want: "重复 lane_id",
		},
		{
			name: "duplicate lease",
			snapshot: RelationSnapshot{Leases: []LeaseRelation{
				{LeaseID: "x"}, {LeaseID: "x"},
			}},
			want: "重复 lease_id",
		},
		{
			name: "duplicate backtest",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{
				{DispatchID: "b", Kind: TaskKindCheck}, {DispatchID: "b", Kind: TaskKindGate},
			}},
			want: "重复 dispatch_id",
		},
		{
			name:     "empty dispatch id",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{{Kind: TaskKindCheck}}},
			want:     "dispatch_id",
		},
		{
			name: "self dependency",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{{
				DispatchID: "b", Kind: TaskKindCheck, DependsOn: []string{"b"},
			}}},
			want: "不能依赖自身",
		},
		{
			name: "duplicate dependency",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{{
				DispatchID: "b", Kind: TaskKindGate, DependsOn: []string{"a", "a"},
			}}},
			want: "depends_on 重复",
		},
		{
			name: "empty dependency",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{{
				DispatchID: "b", Kind: TaskKindGate, DependsOn: []string{" "},
			}}},
			want: "depends_on 含空 ID",
		},
		{
			name: "invalid task class",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{{
				DispatchID: "b", TaskClass: "backtest.nope",
			}}},
			want: "未知任务类型",
		},
		{
			name: "kind/class mismatch",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{{
				DispatchID: "b", Kind: TaskKindCheck, TaskClass: "backtest.gate",
			}}},
			want: "不一致",
		},
		{
			name:     "missing kind and class",
			snapshot: RelationSnapshot{Backtests: []BacktestRelation{{DispatchID: "b"}}},
			want:     "缺少 task_class",
		},
		{
			name: "negative lease epoch",
			snapshot: RelationSnapshot{Leases: []LeaseRelation{{
				LeaseID: "x", Epoch: -1,
			}}},
			want: "epoch 不能为负",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := BuildRelationView(tt.snapshot, RelationOptions{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want contains %q", err, tt.want)
			}
		})
	}
}

func TestRelationOptionsNowMSOverridesSnapshot(t *testing.T) {
	snapshot := relationBaseSnapshot()
	snapshot.NowMS = 1000
	view := mustBuild(t, snapshot, RelationOptions{NowMS: 6000})
	if view.NowMS() != 6000 {
		t.Fatalf("NowMS = %d", view.NowMS())
	}
	gate, err := view.Readiness("bt-gate-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := blockerCodes(gate); !reflect.DeepEqual(got, []string{"lease_expired"}) {
		t.Fatalf("blocker codes = %v", got)
	}
}

func TestRelationTaskKindSemantics(t *testing.T) {
	for _, raw := range []string{"check", "CHECK", "backtest.check", " Backtest.Check "} {
		kind, err := ParseTaskKind(raw)
		if err != nil || kind != TaskKindCheck {
			t.Fatalf("ParseTaskKind(%q) = %q, %v", raw, kind, err)
		}
	}
	if _, err := ParseTaskKind("post-merge"); err == nil {
		t.Fatal("ParseTaskKind(post-merge) = nil error")
	}
	if TaskKindCheck.Stage() != 1 || TaskKindGate.Stage() != 2 || TaskKindPost.Stage() != 3 {
		t.Fatal("stage order is not check<gate<post")
	}
	if TaskKindCheck.TaskClass() != "backtest.check" || TaskKind("nope").TaskClass() != "" {
		t.Fatal("TaskClass mapping mismatch")
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
