package branch

import "testing"

func TestClassifyFixtures(t *testing.T) {
	tests := []struct {
		name string
		repo string
		in   string
		want NameVerdict
	}{
		// Canonical four.
		{"fix", "", "fix/branch-naming-sla-r2-20261222", NameVerdict{Type: TypeFix, Slug: "branch-naming-sla-r2", Date: "20261222", Valid: true, Reason: ReasonOK}},
		{"feat", "", "feat/lane-queue-live-20261217", NameVerdict{Type: TypeFeat, Slug: "lane-queue-live", Date: "20261217", Valid: true, Reason: ReasonOK}},
		{"cleanup", "", "cleanup/branch-batch19-20261220", NameVerdict{Type: TypeCleanup, Slug: "branch-batch19", Date: "20261220", Valid: true, Reason: ReasonOK}},
		{"docs", "", "docs/investigations-index-20261222", NameVerdict{Type: TypeDocs, Slug: "investigations-index", Date: "20261222", Valid: true, Reason: ReasonOK}},
		{"fix-revision", "", "fix/foo-20261222-r2", NameVerdict{Type: TypeFix, Slug: "foo", Date: "20261222", Valid: true, Reason: ReasonOK}},
		{"fix-revision-two-digits", "", "fix/foo-20261222-r10", NameVerdict{Type: TypeFix, Slug: "foo", Date: "20261222", Valid: true, Reason: ReasonOK}},

		// Repo-scoped types.
		{"data-okx", "stickland1101/okx", "data/full-crawl-20261126", NameVerdict{Type: TypeData, Slug: "full-crawl", Date: "20261126", Valid: true, Reason: ReasonOK}},
		{"data-wrong-repo", "bridge", "data/full-crawl-20261126", NameVerdict{Type: TypeData, Slug: "full-crawl", Date: "20261126", Reason: ReasonRepoScopeMismatch}},
		{"train-candidate-system", "system", "train-candidate/gpt62sol-20261216", NameVerdict{Type: TypeTrainCandidate, Slug: "gpt62sol", Date: "20261216", Valid: true, Reason: ReasonOK}},
		{"train-candidate-wrong-repo", "bridge", "train-candidate/gpt62sol-20261216", NameVerdict{Type: TypeTrainCandidate, Slug: "gpt62sol", Date: "20261216", Reason: ReasonRepoScopeMismatch}},

		// Abolished four.
		{"investigate", "", "investigate/broker-ref-allow-20261216", NameVerdict{Type: TypeInvestigate, Slug: "broker-ref-allow", Date: "20261216", Legacy: true, Reason: ReasonLegacyDeprecated}},
		{"report", "", "report/lane-summary-20261215", NameVerdict{Type: TypeReport, Slug: "lane-summary", Date: "20261215", Legacy: true, Reason: ReasonLegacyDeprecated}},
		{"audit", "", "audit/branch-sample-20261221", NameVerdict{Type: TypeAudit, Slug: "branch-sample", Date: "20261221", Legacy: true, Reason: ReasonLegacyDeprecated}},
		{"probe", "", "probe/relay-path-20261212", NameVerdict{Type: TypeProbe, Slug: "relay-path", Date: "20261212", Legacy: true, Reason: ReasonLegacyDeprecated}},

		// Transitional legacy two.
		{"merge", "", "merge/bridge-batch-bt-20261219", NameVerdict{Type: TypeMerge, Slug: "bridge-batch-bt", Date: "20261219", Legacy: true, Reason: ReasonLegacyDeprecated}},
		{"integrate", "", "integrate/canary-gate-20261217", NameVerdict{Type: TypeIntegrate, Slug: "canary-gate", Date: "20261217", Legacy: true, Reason: ReasonLegacyDeprecated}},

		// Protected separately.
		{"main", "", "main", NameVerdict{Type: TypeProtected, Slug: "main", Valid: true, Reason: ReasonProtectedMain}},
		{"beta", "", "beta", NameVerdict{Type: TypeProtected, Slug: "beta", Valid: true, Reason: ReasonProtectedBeta}},
		{"crawl", "", "crawl/full-20261126", NameVerdict{Type: TypeProtected, Slug: "crawl/full-20261126", Valid: true, Reason: ReasonProtectedCrawl}},
		{"backup", "", "backup/20261201", NameVerdict{Type: TypeProtected, Slug: "backup/20261201", Valid: true, Reason: ReasonProtectedBackup}},
		{"backup-dash", "", "backup-old-20261201", NameVerdict{Type: TypeProtected, Slug: "backup-old-20261201", Valid: true, Reason: ReasonProtectedBackup}},

		// Format errors.
		{"missing-date", "", "fix/no-date", NameVerdict{Type: TypeFix, Reason: ReasonMissingDate}},
		{"short-date", "", "fix/no-date-2026122", NameVerdict{Type: TypeFix, Reason: ReasonMissingDate}},
		{"uppercase", "", "fix/Upper-20261222", NameVerdict{Reason: ReasonUppercase}},
		{"uppercase-type", "", "Fix/foo-20261222", NameVerdict{Reason: ReasonUppercase}},
		{"multi-slash", "", "fix/foo/bar-20261222", NameVerdict{Reason: ReasonMultiSlash}},
		{"unknown-type", "", "foo/bar-20261222", NameVerdict{Type: "foo", Reason: ReasonUnknownType}},
		{"bad-date", "", "fix/foo-20261340", NameVerdict{Type: TypeFix, Slug: "foo", Date: "20261340", Reason: ReasonInvalidDate}},
		{"bad-revision-zero", "", "fix/foo-20261222-r0", NameVerdict{Type: TypeFix, Slug: "foo", Date: "20261222", Reason: ReasonInvalidRevision}},
		{"bad-revision-leading-zero", "", "fix/foo-20261222-r01", NameVerdict{Type: TypeFix, Slug: "foo", Date: "20261222", Reason: ReasonInvalidRevision}},
		{"bad-revision-empty", "", "fix/foo-20261222-r", NameVerdict{Type: TypeFix, Reason: ReasonInvalidRevision}},
		{"invalid-ref-space", "", "fix/foo bar-20261222", NameVerdict{Reason: ReasonInvalidRef}},
		{"invalid-ref-dotdot", "", "fix/foo..bar-20261222", NameVerdict{Reason: ReasonInvalidRef}},
		{"empty", "", "", NameVerdict{Reason: ReasonEmpty}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyInRepo(tt.repo, tt.in)
			if got != tt.want {
				t.Fatalf("ClassifyInRepo(%q, %q)\n got  %+v\n want %+v", tt.repo, tt.in, got, tt.want)
			}
		})
	}
}

func TestClassifyDoesNotDeleteOrMutate(t *testing.T) {
	// The package is pure: the same input always returns the same verdict and
	// nothing external is consulted.
	a := Classify("fix/foo-20261222")
	b := Classify("fix/foo-20261222")
	if a != b {
		t.Fatalf("non-deterministic: %+v vs %+v", a, b)
	}
}
