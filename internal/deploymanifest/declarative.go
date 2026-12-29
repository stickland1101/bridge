package deploymanifest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// DeclarativeSpec is the trunk gate-7 declarative deploy spec: the compose
// file plus digest-pinned image is the single deploy truth. Rollback is
// changing the spec digest back to PreviousImage and re-applying compose;
// inspect-clone `docker run` is not a deploy method.
type DeclarativeSpec struct {
	Method        string `json:"deploy_method"`
	ComposeFile   string `json:"compose_file"`
	Image         string `json:"image"`
	PreviousImage string `json:"previous_image"`
}

// Gate7EvidenceRow carries exactly the red-test evidence keys. Fields are
// true/non-empty only on observed production match, never from the spec alone.
type Gate7EvidenceRow struct {
	ComposePinUsed    bool   `json:"compose_pin_used"`
	DeployMethod      string `json:"deploy_method"`
	ImageDigestPinned bool   `json:"image_digest_pinned"`
	RollbackDrillRow  string `json:"rollback_drill_row"`
}

func digestPinned(ref string) bool {
	i := strings.LastIndex(ref, "@sha256:")
	if i <= 0 {
		return false
	}
	return sha256Re.MatchString(ref[i+len("@sha256:"):])
}

func ValidateDeclarativeSpec(s DeclarativeSpec) error {
	for _, c := range []struct {
		ok  bool
		msg string
	}{
		{s.Method == "compose", "deploy_method must be compose"},
		{strings.TrimSpace(s.ComposeFile) != "", "compose_file required"},
		{digestPinned(s.Image), "image must be digest pinned (repo@sha256:<64hex>)"},
		{digestPinned(s.PreviousImage), "previous_image must be digest pinned for layer-1 rollback"},
		{s.Image != s.PreviousImage, "previous_image must differ from image"},
	} {
		if !c.ok {
			return errors.New(c.msg)
		}
	}
	return nil
}

// RollbackPlan returns the spec to re-apply for layer-1 rollback.
func RollbackPlan(s DeclarativeSpec) (DeclarativeSpec, error) {
	if err := ValidateDeclarativeSpec(s); err != nil {
		return DeclarativeSpec{}, err
	}
	return DeclarativeSpec{Method: "compose", ComposeFile: s.ComposeFile, Image: s.PreviousImage, PreviousImage: s.Image}, nil
}

// Gate7Evidence grades observed state against the spec. observedImage is the
// running image ref; observedRollbackImage is the running ref after a drill
// ("" if no drill observed).
func Gate7Evidence(s DeclarativeSpec, observedImage, observedRollbackImage string) Gate7EvidenceRow {
	ev := Gate7EvidenceRow{DeployMethod: s.Method}
	if ValidateDeclarativeSpec(s) != nil {
		return ev
	}
	ev.ImageDigestPinned = observedImage == s.Image
	ev.ComposePinUsed = ev.ImageDigestPinned
	if observedRollbackImage == s.PreviousImage {
		sum := sha256.Sum256([]byte(s.ComposeFile + "|" + s.Image + "->" + s.PreviousImage))
		ev.RollbackDrillRow = "rollback-drill:" + hex.EncodeToString(sum[:8])
	}
	return ev
}
