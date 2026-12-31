package main

import (
	"fmt"
	"strings"

	"github.com/stickland1101/bridge/internal/artifact"
)

// spawnProbeReport is the production probe for plan-df391f85: it judges
// the spawn artifact override exit on the embedded manifest without
// touching any file. ready only when source == embedded pi-acp-pkg sha,
// keep when source still publishes the old override sha, unknown on
// invalid source (never delete). ensure re-checks the embedded spec.
func spawnProbeReport() string {
	embedded, err := artifact.DefaultAgents()
	if err != nil {
		return "spawn-probe override_exit=unknown keep=unknown unknown=unknown ensure=embedded_spec_missing can_delete=false"
	}
	ready, keep, unknown := spawnProbeStates(embedded)
	ensure := "embedded_spec_ok"
	if err := verifyEmbeddedOverrideArtifact(); err != nil {
		ensure = "embedded_spec_missing"
	}
	return fmt.Sprintf("spawn-probe override_exit=%s keep=%s unknown=%s ensure=%s can_delete=%v",
		ready.State, keep.State, unknown.State, ensure, ready.CanDelete)
}

func spawnProbeStates(embedded *artifact.Manifest) (ready, keep, unknown artifact.OverrideExitVerdict) {
	var embSHA string
	override := *embedded
	override.Artifacts = append([]artifact.Spec(nil), embedded.Artifacts...)
	for _, s := range embedded.Artifacts {
		if s.Name == artifact.OverrideArtifactName {
			embSHA = s.SHA256
		}
	}
	oldSHA := strings.Repeat("0", 64)
	if oldSHA == embSHA {
		oldSHA = strings.Repeat("1", 64)
	}
	for i := range override.Artifacts {
		if override.Artifacts[i].Name == artifact.OverrideArtifactName {
			override.Artifacts[i].SHA256 = oldSHA
		}
	}
	return artifact.JudgeOverrideExit(embedded, &override, embSHA),
		artifact.JudgeOverrideExit(embedded, &override, oldSHA),
		artifact.JudgeOverrideExit(embedded, &override, "invalid")
}
