package main

// Wiring regression test (plan-bb4cd5cb R5/R6 successor): cmd/audit-redact
// exists and internal/auditredact+sessionguard are wired into it, but the
// control image never shipped the binary, so the production caller was
// missing ("unknown command" in the deployed control container, envelope
// 2245). The Dockerfile must build ./cmd/audit-redact in the compile stage
// and ship it in the control stage only, with a build-time smoke, without
// baking any credential switch, and without dropping the binaries the
// control stage already ships.
//
// Scenario table (then_hash c1b4a01f, frozen):
//   S1 happy:      compile stage builds audit-redact; control COPYs it to
//                  /usr/local/bin.
//   S2 boundary:   exactly one build and exactly one control COPY mention
//                  audit-redact (no duplicate layers/binaries).
//   S3 error:      audit-redact stays out of relay/executor/lane/a2a-server;
//                  control bakes no cred-git-helper / credential env.
//   S4 wiring:     control chmods it 0755, test -x and --help smoke it at
//                  image build time (missing/broken binary fails build).
//   S5 regression: bridge/cred-key/cred-broker/cred-lease/acp-remote are
//                  still built and copied into control.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func dockerfileStages(t *testing.T) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "docker", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	stages := map[string][]string{}
	current := ""
	buf := ""
	flush := func() {
		line := strings.TrimSpace(buf)
		buf = ""
		if line == "" {
			return
		}
		if strings.HasPrefix(strings.ToUpper(line), "FROM ") {
			m := regexp.MustCompile(`(?i)\bAS\s+([\w.-]+)\s*$`).FindStringSubmatch(line)
			current = ""
			if m != nil {
				current = strings.ToLower(m[1])
			}
		}
		if current != "" {
			stages[current] = append(stages[current], line)
		}
	}
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimRight(rawLine, " \t\r")
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.HasSuffix(line, `\`) {
			buf += strings.TrimSuffix(line, `\`) + " "
			continue
		}
		buf += line
		flush()
	}
	flush()
	if len(stages["control"]) == 0 {
		t.Fatalf("control stage not found in Dockerfile; stages=%v", keys(stages))
	}
	return stages
}

func keys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func linesContaining(lines []string, subs ...string) []string {
	var out []string
	for _, line := range lines {
		ok := true
		for _, sub := range subs {
			if !strings.Contains(line, sub) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, line)
		}
	}
	return out
}

func buildLines(stages map[string][]string) []string {
	return append(append([]string{}, stages["compile-src"]...), stages["build"]...)
}

func TestAuditRedactShippedInControlImage(t *testing.T) {
	stages := dockerfileStages(t)
	build := buildLines(stages)
	control := stages["control"]

	// S1 happy + S2 boundary: exactly one build, exactly one control COPY.
	builds := linesContaining(build, "-o /out/audit-redact", "./cmd/audit-redact")
	if len(builds) != 1 {
		t.Errorf("S1/S2: compile stage must build ./cmd/audit-redact to /out/audit-redact exactly once, got %d: %v", len(builds), builds)
	}
	copies := linesContaining(control, "COPY", "/out/audit-redact", "/usr/local/bin")
	if len(copies) != 1 {
		t.Errorf("S1/S2: control stage must COPY /out/audit-redact into /usr/local/bin exactly once, got %d: %v", len(copies), copies)
	}

	// S4 wiring: executable bit + build-time smoke in the control stage.
	if got := linesContaining(control, "chmod 0755", "audit-redact"); len(got) == 0 {
		// COPY --chmod=0755 on the audit-redact COPY is an equivalent wiring.
		if got := linesContaining(control, "COPY", "--chmod=0755", "audit-redact"); len(got) == 0 {
			t.Errorf("S4: control stage must chmod 0755 /usr/local/bin/audit-redact (or COPY --chmod=0755)")
		}
	}
	joined := strings.Join(control, "\n")
	if !strings.Contains(joined, "test -x /usr/local/bin/audit-redact") {
		t.Errorf("S4: control stage must smoke test -x /usr/local/bin/audit-redact at build time")
	}
	if !strings.Contains(joined, "/usr/local/bin/audit-redact --help") {
		t.Errorf("S4: control stage must smoke /usr/local/bin/audit-redact --help at build time")
	}
}

func TestAuditRedactControlOnlyNoCredentialBaked(t *testing.T) {
	stages := dockerfileStages(t)
	// S3 error/leak guard: control-only binary, no credential material.
	for _, stage := range []string{"relay", "executor", "lane", "a2a-server"} {
		if got := linesContaining(stages[stage], "audit-redact"); len(got) != 0 {
			t.Errorf("S3: audit-redact must stay out of %s stage, got %v", stage, got)
		}
	}
	control := stages["control"]
	for _, forbidden := range []string{"cred-git-helper", "BRIDGE_CRED_TOKEN", "credential.helper"} {
		if got := linesContaining(control, forbidden); len(got) != 0 {
			t.Errorf("S3: control stage must not bake %q, got %v", forbidden, got)
		}
	}
}

func TestControlImageExistingBinariesRegression(t *testing.T) {
	stages := dockerfileStages(t)
	build := buildLines(stages)
	control := stages["control"]
	// S5 regression: previously shipped control binaries stay shipped.
	for _, name := range []string{"bridge", "cred-key", "cred-broker", "cred-lease", "acp-remote"} {
		if got := linesContaining(build, "-o /out/"+name); len(got) == 0 {
			t.Errorf("S5: compile stage no longer builds /out/%s", name)
		}
		if got := linesContaining(control, "COPY", "/out/"+name, "/usr/local/bin"); len(got) == 0 {
			t.Errorf("S5: control stage no longer COPYs /out/%s into /usr/local/bin", name)
		}
	}
}
