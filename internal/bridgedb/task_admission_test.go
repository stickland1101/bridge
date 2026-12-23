package bridgedb

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func admissionCandidateForTest(id, category string, score int64) TaskAdmissionCandidate {
	return TaskAdmissionCandidate{
		TaskID: id, State: TaskStateQueued, ExecutorRole: "authority",
		Metadata: TaskAdmissionMetadata{Category: category}, Score: score,
	}
}

func TestTaskAdmissionCompositionPrecedenceAndInfraFloor(t *testing.T) {
	cred := func(n int) []TaskAdmissionCandidate {
		out := make([]TaskAdmissionCandidate, n)
		for i := range out {
			out[i] = admissionCandidateForTest("cred-"+string(rune('a'+i)), TaskAdmissionCategoryCred, int64(100-i))
		}
		return out
	}
	infra := func(n int) []TaskAdmissionCandidate {
		out := make([]TaskAdmissionCandidate, n)
		for i := range out {
			out[i] = admissionCandidateForTest("infra-"+string(rune('a'+i)), TaskAdmissionCategoryInfrastructure, int64(50-i))
		}
		return out
	}
	project := func(n int) []TaskAdmissionCandidate {
		out := make([]TaskAdmissionCandidate, n)
		for i := range out {
			out[i] = admissionCandidateForTest("proj-"+string(rune('a'+i)), TaskAdmissionCategoryProject, int64(900-i))
		}
		return out
	}
	cases := []struct {
		name      string
		in        []TaskAdmissionCandidate
		limit     int
		wantN     int
		wantInfra int
	}{
		{"balanced-four", append(append(cred(4), infra(4)...), project(1)...), 4, 4, 2},
		{"shrink-to-infra-floor", append(cred(4), infra(1)...), 4, 2, 1},
		{"odd-floor", append(cred(2), infra(2)...), 3, 3, 2},
		{"no-infra", append(cred(1), project(2)...), 2, 2, 0},
		{"single-forces-floor", append(cred(1), infra(1)...), 1, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ComposeTaskAdmission(tc.in, tc.limit)
			if len(got) != tc.wantN {
				t.Fatalf("selected=%d want %d: %+v", len(got), tc.wantN, got)
			}
			if infra := taskAdmissionInfraCount(got); infra != tc.wantInfra {
				t.Fatalf("infra=%d want %d: %+v", infra, tc.wantInfra, got)
			}
			if len(got) > 0 && tc.wantInfra > 0 && tc.wantInfra < (len(got)+1)/2 {
				t.Fatalf("infra floor violated: infra=%d selected=%d", tc.wantInfra, len(got))
			}
			for i := 1; i < len(got); i++ {
				ra := taskAdmissionCategoryRank[got[i-1].Metadata.Category]
				rb := taskAdmissionCategoryRank[got[i].Metadata.Category]
				if ra > rb {
					t.Fatalf("category order broken at %d: %+v", i, got)
				}
			}
		})
	}
}

func TestTaskAdmissionMetadataParsing(t *testing.T) {
	md, err := ParseTaskAdmissionMetadata(`{"admission":{"category":"infra","depends_on":"b,a"},"priority":7,"blocked":true}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if md.Category != TaskAdmissionCategoryInfrastructure || md.Priority != 7 || !md.Blocked {
		t.Fatalf("metadata = %+v", md)
	}
	if len(md.DependsOn) != 2 || md.DependsOn[0] != "a" || md.DependsOn[1] != "b" {
		t.Fatalf("depends_on = %v", md.DependsOn)
	}
	if _, ok := NormalizeTaskAdmissionCategory("bogus"); ok {
		t.Fatal("bogus category accepted")
	}
}

func TestTaskAdmissionFilterScoreAndRejectReasons(t *testing.T) {
	now := int64(1_700_000_000_000)
	in := TaskAdmissionInputs{
		NowMS: now, Limit: 4, DoneTasks: []string{"dep-done"},
		Candidates: []TaskAdmissionCandidate{
			{TaskID: "cred", State: TaskStateQueued, ExecutorRole: "authority", CreatedAt: now - 60_000, Metadata: TaskAdmissionMetadata{Category: "cred", Priority: 1}},
			{TaskID: "proj", State: TaskStateQueued, ExecutorRole: "authority", CreatedAt: now - 60_000, Metadata: TaskAdmissionMetadata{Category: "project", Priority: 1}},
			{TaskID: "blocked", State: TaskStateQueued, ExecutorRole: "authority", Metadata: TaskAdmissionMetadata{Category: "cred", Blocked: true}},
			{TaskID: "future", State: TaskStateQueued, ExecutorRole: "authority", Metadata: TaskAdmissionMetadata{Category: "cred", ReadyAt: now + 1}},
			{TaskID: "dep-missing", State: TaskStateQueued, ExecutorRole: "authority", Metadata: TaskAdmissionMetadata{Category: "cred", DependsOn: []string{"nope"}}},
			{TaskID: "dep-ok", State: TaskStateQueued, ExecutorRole: "authority", Metadata: TaskAdmissionMetadata{Category: "cred", DependsOn: []string{"dep-done"}}},
			{TaskID: "demoted", State: TaskStateQueued, ExecutorRole: "background", Metadata: TaskAdmissionMetadata{Category: "cred"}},
			{TaskID: "bad-cat", State: TaskStateQueued, ExecutorRole: "authority", Metadata: TaskAdmissionMetadata{Category: "bogus"}},
			{TaskID: "bad-meta", State: TaskStateQueued, ExecutorRole: "authority", MetadataJSON: "{bad"},
		},
	}
	in = buildTaskAdmissionInputs(in.NowMS, in.Limit, "shadow", "test", in.DoneTasks, in.Candidates)
	ready, rejected := taskAdmissionReady(in)
	ids := taskAdmissionIDs(ready)
	want := []string{"cred", "dep-ok", "proj"}
	if !equalStrings(ids, want) {
		t.Fatalf("ready=%v want %v", ids, want)
	}
	reasons := map[string]string{}
	for _, r := range rejected {
		reasons[r.TaskID] = r.Reason
	}
	for id, wantReason := range map[string]string{
		"blocked": "blocked", "future": "not_ready", "dep-missing": "depends_on:nope",
		"demoted": "demoted", "bad-cat": "invalid_category", "bad-meta": "invalid_metadata",
	} {
		if reasons[id] != wantReason {
			t.Fatalf("reject[%s]=%q want %q (all=%v)", id, reasons[id], wantReason, reasons)
		}
	}
	if ready[0].Score <= ready[len(ready)-1].Score {
		t.Fatalf("cred should outrank project at equal priority: %+v", ready)
	}
}

func TestTaskAdmissionClaimCASFencingIdempotencyReplayDiff(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_700_000_000_000).UTC()
	st := openTaskTestStoreAt(t, &now)
	meta := func(cat string) string {
		b, _ := json.Marshal(map[string]any{"category": cat})
		return string(b)
	}
	for i, tc := range []struct{ id, cat string }{
		{"adm-cred-1", "cred"}, {"adm-cred-2", "cred"},
		{"adm-infra-1", "infrastructure"}, {"adm-infra-2", "infrastructure"},
		{"adm-proj-1", "project"},
	} {
		if _, err := st.CreateTask(ctx, TaskCreate{TaskID: tc.id, Title: tc.id, MetadataJSON: meta(tc.cat), CreatedAt: now.UnixMilli() - int64(i)*1000}); err != nil {
			t.Fatalf("create %s: %v", tc.id, err)
		}
	}

	shadow, err := st.AdmitTasks(ctx, TaskAdmissionOptions{Mode: TaskAdmissionModeShadow, RoundKey: "s1", Owner: "shadow", Limit: 4})
	if err != nil {
		t.Fatalf("shadow admit: %v", err)
	}
	if shadow.Outcome != TaskAdmissionOutcomeWouldClaim || shadow.ClaimedN != 0 || shadow.InfraN < (shadow.SelectedN+1)/2 {
		t.Fatalf("shadow round = %+v", shadow)
	}
	again, err := st.AdmitTasks(ctx, TaskAdmissionOptions{Mode: TaskAdmissionModeShadow, RoundKey: "s1", Owner: "shadow", Limit: 4})
	if err != nil {
		t.Fatalf("shadow replay: %v", err)
	}
	if !again.Replayed || again.RoundID != shadow.RoundID {
		t.Fatalf("shadow replay = %+v, first=%+v", again, shadow)
	}

	claim, err := st.AdmitTasks(ctx, TaskAdmissionOptions{Mode: TaskAdmissionModeClaim, RoundKey: "c1", Owner: "worker", Limit: 2, TTL: time.Minute})
	if err != nil {
		t.Fatalf("claim admit: %v", err)
	}
	if claim.Outcome != TaskAdmissionOutcomeClaimed || claim.ClaimedN != 2 {
		t.Fatalf("claim round = %+v", claim)
	}
	for _, d := range claim.Decision.Selected {
		if !d.Claimed || d.Token == "" || d.ClaimTokenHash == "" || d.FenceEpoch != 1 || d.ClaimOwner != "worker" {
			t.Fatalf("claim decision = %+v", d)
		}
		task, err := st.GetTask(ctx, d.TaskID)
		if err != nil {
			t.Fatalf("get %s: %v", d.TaskID, err)
		}
		if task.State != TaskStateClaimed || task.Epoch != 1 || task.ClaimTokenHash != d.ClaimTokenHash || task.ClaimOwner != "worker" {
			t.Fatalf("claimed task = %+v decision=%+v", task, d)
		}
	}
	claimAgain, err := st.AdmitTasks(ctx, TaskAdmissionOptions{Mode: TaskAdmissionModeClaim, RoundKey: "c1", Owner: "worker", Limit: 2})
	if err != nil {
		t.Fatalf("claim replay: %v", err)
	}
	if !claimAgain.Replayed || claimAgain.RoundID != claim.RoundID || claimAgain.ClaimedN != 2 {
		t.Fatalf("claim replay = %+v", claimAgain)
	}

	rep, err := st.ReplayTaskAdmission(ctx)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !rep.OK || rep.Rounds != 2 || rep.Claimed != 2 {
		t.Fatalf("replay result = %+v", rep)
	}

	// A manual keeper claim that no admission round picked is manual-only.
	if _, err := st.CreateTask(ctx, TaskCreate{TaskID: "manual-1", Title: "manual"}); err != nil {
		t.Fatalf("create manual: %v", err)
	}
	if _, err := st.ClaimTask(ctx, "manual-1", "keeper", time.Minute); err != nil {
		t.Fatalf("manual claim: %v", err)
	}
	// A shadow prediction followed by a manual claim is agreement.
	if _, err := st.CreateTask(ctx, TaskCreate{TaskID: "agree-1", Title: "agree"}); err != nil {
		t.Fatalf("create agree: %v", err)
	}
	sr, err := st.AdmitTasks(ctx, TaskAdmissionOptions{Mode: TaskAdmissionModeShadow, RoundKey: "s2", Owner: "shadow", Limit: 1})
	if err != nil {
		t.Fatalf("shadow agree: %v", err)
	}
	if len(sr.Decision.Selected) != 1 {
		t.Fatalf("shadow agree selected = %+v", sr.Decision.Selected)
	}
	agreeID := sr.Decision.Selected[0].TaskID
	if _, err := st.ClaimTask(ctx, agreeID, "keeper", time.Minute); err != nil {
		t.Fatalf("manual agree claim: %v", err)
	}
	diff, err := st.DiffTaskAdmission(ctx, 0)
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	if diff.Agreement != 1 || len(diff.Agree) != 1 || diff.Agree[0] != agreeID {
		t.Fatalf("diff agreement = %+v want %s", diff, agreeID)
	}
	foundManual := false
	for _, id := range diff.ManualOnly {
		if id == "manual-1" {
			foundManual = true
		}
	}
	if !foundManual {
		t.Fatalf("manual-1 missing from manual_only=%v", diff.ManualOnly)
	}

	// Drop the append-only trigger in this disposable test DB and tamper with
	// the decision; replay must detect the hash/composition mismatch.
	if _, err := st.SQL().ExecContext(ctx, `DROP TRIGGER task_admission_rounds_no_update`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if _, err := st.SQL().ExecContext(ctx, `UPDATE task_admission_rounds SET decision_json='{"tampered":true}' WHERE round_id=?`, shadow.RoundID); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	rep, err = st.ReplayTaskAdmission(ctx)
	if err != nil {
		t.Fatalf("replay tampered: %v", err)
	}
	if rep.OK || len(rep.Errors) == 0 {
		t.Fatalf("tamper not detected: %+v", rep)
	}

	if _, err := st.AdmitTasks(ctx, TaskAdmissionOptions{Mode: "bogus", RoundKey: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bogus mode err=%v want ErrInvalid", err)
	}
}
