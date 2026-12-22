package branchdelete

import (
	"testing"
	"time"
)

// gateFixture is a fully reconciled true-switch input with exactly one
// deletable candidate (fix/merged). Every gate starts green; tests mutate one
// field at a time to prove each gate fails closed on its own.
func gateFixture(t *testing.T) GateInput {
	t.Helper()
	now := fixedNow()
	compare := func(_, candidate string) (int, int, error) {
		switch candidate {
		case "merged1":
			return 0, 2, nil
		case "unmerged1":
			return 1, 0, nil
		default:
			return 0, 0, nil
		}
	}
	m := BuildManifest(Options{
		Repo: "owner/demo.git", TargetRef: "beta", TargetHead: "target1",
		Now: now, Compare: compare,
	}, []CandidateInput{
		{Branch: "main", ExpectedHead: "main1", LiveHead: "main1"},
		{Branch: "beta", ExpectedHead: "beta1", LiveHead: "beta1"},
		{Branch: "fix/merged", ExpectedHead: "merged1", LiveHead: "merged1"},
		{Branch: "fix/unmerged", ExpectedHead: "unmerged1", LiveHead: "unmerged1"},
	})
	rows := make([]ManifestRow, 0, len(m.Candidates))
	for _, c := range m.Candidates {
		rows = append(rows, ManifestRow{
			ManifestID: m.ManifestID, Repo: m.Repo, TargetRef: m.TargetRef,
			TargetHead: m.TargetHead, Branch: c.Branch, Ref: c.Ref,
			ExpectedHead: c.ExpectedHead, LiveHead: c.LiveHead, Tier: c.Tier,
			State: ManifestStateShadow, CreatedAtMS: now.UnixMilli(),
			ExpiresAtMS: now.Add(DefaultTTL).UnixMilli(),
		})
	}
	rollback := map[string]Restore{}
	for _, c := range m.Candidates {
		if c.Deletable {
			rollback[c.Branch] = c.Restore
		}
	}
	return GateInput{
		Enabled:    true,
		Manifest:   m,
		ShadowRows: rows,
		Live: map[string]string{
			"refs/heads/main":         "main1",
			"refs/heads/beta":         "beta1",
			"refs/heads/fix/merged":   "merged1",
			"refs/heads/fix/unmerged": "unmerged1",
		},
		Ancestry: map[string]AncestryProof{
			"fix/merged":   {TargetHead: "target1", CandidateHead: "merged1", Ahead: 0, Behind: 2, Verified: true},
			"fix/unmerged": {TargetHead: "target1", CandidateHead: "unmerged1", Ahead: 1, Behind: 0, Verified: true},
		},
		Protected: []string{},
		Denied:    []DeniedRef{},
		Rollback:  rollback,
		AuditRows: []AuditRow{{
			Op: AuditOpTrueGate, Result: AuditResultTrue,
			ManifestID: m.ManifestID, Branch: "fix/merged",
			ExpectedHead: "merged1", At: now,
		}},
		Now: now,
	}
}

func gateResult(t *testing.T, d TrueSwitchDecision, name string) GateResult {
	t.Helper()
	for _, g := range d.Gates {
		if g.Gate == name {
			return g
		}
	}
	t.Fatalf("gate %s missing from decision: %+v", name, d.Gates)
	return GateResult{}
}

func requireGateBlocked(t *testing.T, d TrueSwitchDecision, name string) {
	t.Helper()
	if d.Allowed {
		t.Fatalf("decision allowed despite %s failure: %+v", name, d)
	}
	g := gateResult(t, d, name)
	if g.OK {
		t.Fatalf("gate %s passed, want fail-closed: %+v", name, g)
	}
	if len(g.Blocked) == 0 {
		t.Fatalf("gate %s blocked without naming a branch: %+v", name, g)
	}
}

func TestTrueSwitchDefaultOff(t *testing.T) {
	for _, raw := range []string{"", "0", "false", "off", "no", "disabled", "garbage", "shadow"} {
		env := map[string]string{EnvTrueSwitch: raw}
		if TrueSwitchEnabled(func(k string) string { return env[k] }) {
			t.Fatalf("%q enabled the true switch", raw)
		}
	}
	if TrueSwitchEnabled(nil) {
		t.Fatal("nil getenv enabled the true switch")
	}
	for _, raw := range []string{"1", "true", "ON", " yes ", "execute"} {
		env := map[string]string{EnvTrueSwitch: raw}
		if !TrueSwitchEnabled(func(k string) string { return env[k] }) {
			t.Fatalf("%q did not enable the true switch", raw)
		}
	}

	in := gateFixture(t)
	in.Enabled = false
	d := EvaluateTrueSwitch(in)
	if d.Allowed || d.Execute || d.TrueSwitch {
		t.Fatalf("switch off must block and never execute: %+v", d)
	}
	if len(d.Gates) != 6 {
		t.Fatalf("all six gates must still be reported: %+v", d.Gates)
	}
	for _, g := range d.Gates {
		if !g.OK {
			t.Fatalf("fixture gate %s unexpectedly failed: %+v", g.Gate, g)
		}
	}
}

func TestTrueSwitchAllSixGatesPassButNeverExecutes(t *testing.T) {
	d := EvaluateTrueSwitch(gateFixture(t))
	if !d.Allowed || !d.TrueSwitch {
		t.Fatalf("fully reconciled input not allowed: %+v", d)
	}
	if d.Execute {
		t.Fatal("true-switch gate must never claim an execution path")
	}
	if len(d.Gates) != 6 {
		t.Fatalf("gates=%d want 6", len(d.Gates))
	}
	for _, g := range d.Gates {
		if !g.OK {
			t.Fatalf("gate %s failed: %+v", g.Gate, g)
		}
	}
}

func TestGateShadowReconcileFailsClosed(t *testing.T) {
	t.Run("missing row", func(t *testing.T) {
		in := gateFixture(t)
		var rows []ManifestRow
		for _, r := range in.ShadowRows {
			if r.Branch != "fix/merged" {
				rows = append(rows, r)
			}
		}
		in.ShadowRows = rows
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateShadowReconcile)
	})
	t.Run("head mismatch", func(t *testing.T) {
		in := gateFixture(t)
		for i := range in.ShadowRows {
			if in.ShadowRows[i].Branch == "fix/merged" {
				in.ShadowRows[i].LiveHead = "drifted"
			}
		}
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateShadowReconcile)
	})
	t.Run("extra stale row", func(t *testing.T) {
		in := gateFixture(t)
		in.ShadowRows = append(in.ShadowRows, ManifestRow{
			ManifestID: in.Manifest.ManifestID, Repo: in.Manifest.Repo,
			Branch: "fix/stale", Ref: "refs/heads/fix/stale",
			ExpectedHead: "stale1", LiveHead: "stale1", Tier: TierMerged,
			State: ManifestStateShadow, ExpiresAtMS: in.Now.Add(DefaultTTL).UnixMilli(),
		})
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateShadowReconcile)
	})
	t.Run("expired row", func(t *testing.T) {
		in := gateFixture(t)
		for i := range in.ShadowRows {
			if in.ShadowRows[i].Branch == "fix/merged" {
				in.ShadowRows[i].ExpiresAtMS = in.Now.Add(-time.Second).UnixMilli()
			}
		}
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateShadowReconcile)
	})
	t.Run("manifest claims execute", func(t *testing.T) {
		in := gateFixture(t)
		in.Manifest.Execute = true
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateShadowReconcile)
	})
}

func TestGateAncestryFailsClosed(t *testing.T) {
	t.Run("candidate ahead", func(t *testing.T) {
		in := gateFixture(t)
		p := in.Ancestry["fix/merged"]
		p.Ahead = 1
		in.Ancestry["fix/merged"] = p
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAncestry)
	})
	t.Run("proof unverified", func(t *testing.T) {
		in := gateFixture(t)
		p := in.Ancestry["fix/merged"]
		p.Verified = false
		in.Ancestry["fix/merged"] = p
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAncestry)
	})
	t.Run("live head drifted", func(t *testing.T) {
		in := gateFixture(t)
		in.Live["refs/heads/fix/merged"] = "drifted"
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAncestry)
	})
	t.Run("missing proof", func(t *testing.T) {
		in := gateFixture(t)
		delete(in.Ancestry, "fix/merged")
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAncestry)
	})
	t.Run("target head drifted", func(t *testing.T) {
		in := gateFixture(t)
		p := in.Ancestry["fix/merged"]
		p.TargetHead = "other-target"
		in.Ancestry["fix/merged"] = p
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAncestry)
	})
}

func TestGateProtectedListFailsClosed(t *testing.T) {
	t.Run("explicit protected candidate", func(t *testing.T) {
		in := gateFixture(t)
		in.Protected = []string{"refs/heads/fix/merged"}
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateProtected)
	})
	t.Run("list unavailable", func(t *testing.T) {
		in := gateFixture(t)
		in.Protected = nil
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateProtected)
	})
	t.Run("default protected marked deletable", func(t *testing.T) {
		in := gateFixture(t)
		for i := range in.Manifest.Candidates {
			if in.Manifest.Candidates[i].Branch == "main" {
				in.Manifest.Candidates[i].Deletable = true
			}
		}
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateProtected)
	})
}

func TestGateDenied403ListFailsClosed(t *testing.T) {
	t.Run("recorded 403 candidate", func(t *testing.T) {
		in := gateFixture(t)
		in.Denied = []DeniedRef{{Branch: "fix/merged", Status: 403, Reason: "delete-denied"}}
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateDenied403)
	})
	t.Run("list unavailable", func(t *testing.T) {
		in := gateFixture(t)
		in.Denied = nil
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateDenied403)
	})
}

func TestGateRollbackFailsClosed(t *testing.T) {
	t.Run("missing plan", func(t *testing.T) {
		in := gateFixture(t)
		delete(in.Rollback, "fix/merged")
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateRollback)
	})
	t.Run("head mismatch", func(t *testing.T) {
		in := gateFixture(t)
		r := in.Rollback["fix/merged"]
		r.Head = "other"
		in.Rollback["fix/merged"] = r
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateRollback)
	})
	t.Run("force command", func(t *testing.T) {
		in := gateFixture(t)
		r := in.Rollback["fix/merged"]
		r.Command = "git push --force origin merged1:refs/heads/fix/merged"
		in.Rollback["fix/merged"] = r
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateRollback)
	})
}

func TestGateAuditTrueRowsFailsClosed(t *testing.T) {
	t.Run("missing rows", func(t *testing.T) {
		in := gateFixture(t)
		in.AuditRows = nil
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAuditTrueRows)
	})
	t.Run("shadow row cannot authorize", func(t *testing.T) {
		in := gateFixture(t)
		in.AuditRows = append(in.AuditRows, AuditRow{
			Op: AuditOpTrueGate, Result: "shadow", ManifestID: in.Manifest.ManifestID,
			Branch: "fix/merged", ExpectedHead: "merged1", At: in.Now.Add(time.Minute),
		})
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAuditTrueRows)
	})
	t.Run("wrong manifest", func(t *testing.T) {
		in := gateFixture(t)
		in.AuditRows[0].ManifestID = "bdm_other"
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAuditTrueRows)
	})
	t.Run("future row", func(t *testing.T) {
		in := gateFixture(t)
		in.AuditRows[0].At = in.Now.Add(time.Hour)
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAuditTrueRows)
	})
	t.Run("head mismatch", func(t *testing.T) {
		in := gateFixture(t)
		in.AuditRows[0].ExpectedHead = "other"
		requireGateBlocked(t, EvaluateTrueSwitch(in), GateAuditTrueRows)
	})
}
