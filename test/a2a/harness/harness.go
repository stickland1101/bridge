// Package harness contains the client side of the A2A acceptance checks and
// the golden-task verdict logic. It deliberately re-declares the artifact
// payload types instead of importing the stub, so the verdict is a property
// of the A2A artifacts alone and keeps working when the stub is replaced by
// the real a2a-server backend.
package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
)

// ArtifactKindKey is the artifact metadata key the golden contract uses.
const ArtifactKindKey = "x-bridge-artifact"

// Artifact kinds.
const (
	ArtifactResult   = "golden-result"
	ArtifactPatch    = "patch"
	ArtifactManifest = "manifest"
)

// GoldenResult mirrors the golden-result artifact payload.
type GoldenResult struct {
	OK                   bool     `json:"ok"`
	Green                bool     `json:"green"`
	File                 string   `json:"file"`
	Changed              []string `json:"changed"`
	Resumed              bool     `json:"resumed"`
	PriorManifestPresent bool     `json:"priorManifestPresent"`
	PriorManifestIntact  bool     `json:"priorManifestIntact"`
	PriorMissing         []string `json:"priorMissing,omitempty"`
	TestOutput           string   `json:"testOutput"`
	Workspace            string   `json:"workspace"`
}

// Manifest maps one-to-one onto the manifest artifact payload.
type Manifest struct {
	Version     int     `json:"version"`
	ContextID   string  `json:"contextId,omitempty"`
	Files       []Entry `json:"files"`
	PatchSHA256 string  `json:"patchSha256,omitempty"`
}

// Entry is one file record in the manifest.
type Entry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// FetchCard downloads and decodes the agent card.
func FetchCard(ctx context.Context, cardURL string) (*a2a.AgentCard, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cardURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("card fetch: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var card a2a.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		return nil, fmt.Errorf("decode card: %w", err)
	}
	return &card, nil
}

// Dial builds an A2A client from the served agent card.
func Dial(ctx context.Context, cardURL string) (*a2aclient.Client, error) {
	card, err := FetchCard(ctx, cardURL)
	if err != nil {
		return nil, err
	}
	return a2aclient.NewFromCard(ctx, card)
}

// FindArtifact returns the first artifact of the given kind.
func FindArtifact(task *a2a.Task, kind string) (*a2a.Artifact, bool) {
	for _, art := range task.Artifacts {
		if art == nil || art.Metadata == nil {
			continue
		}
		if v, _ := art.Metadata[ArtifactKindKey].(string); v == kind {
			return art, true
		}
	}
	return nil, false
}

// DecodeDataPart decodes the first data part of an artifact into v.
func DecodeDataPart(art *a2a.Artifact, v any) error {
	for _, p := range art.Parts {
		if d, ok := p.Content.(a2a.Data); ok {
			data, err := json.Marshal(d.Value)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, v)
		}
	}
	return fmt.Errorf("artifact has no data part")
}

// ArtifactText concatenates the text parts of an artifact.
func ArtifactText(art *a2a.Artifact) string {
	var b strings.Builder
	for _, p := range art.Parts {
		b.WriteString(p.Text())
	}
	return b.String()
}

// Opts configures a golden-task verification.
type Opts struct {
	// PristineDir is a clean copy of the repository the task started from.
	PristineDir string
	// TestCmd is the command that must pass on the patched workspace.
	TestCmd string
	// ExpectedFile is the workspace-relative file the task must change.
	ExpectedFile string
}

// Check is one verdict line.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Verdict is the golden-task judgment. It is computed only from the A2A
// artifacts plus the pristine tree, never from stub internals.
type Verdict struct {
	OK     bool    `json:"ok"`
	Checks []Check `json:"checks"`
}

func (v *Verdict) add(name string, ok bool, detail string) {
	v.Checks = append(v.Checks, Check{Name: name, OK: ok, Detail: detail})
}

// VerifyGolden applies the judgment rules:
//  1. result artifact is present and reports the expected changed file;
//  2. patch artifact is present and its sha256 matches manifest.patchSha256;
//  3. manifest lists the expected file and every entry has a sha256;
//  4. the patch applies cleanly to a pristine copy;
//  5. the post-apply file hashes match the manifest;
//  6. the test command passes on the patched tree.
func VerifyGolden(opts Opts, result *GoldenResult, manifest *Manifest, patch string) *Verdict {
	v := &Verdict{}

	if result == nil {
		v.add("result.present", false, "golden-result artifact missing")
		v.OK = false
		return v
	}
	v.add("result.present", true, "")
	changed := false
	for _, f := range result.Changed {
		if filepath.ToSlash(f) == filepath.ToSlash(opts.ExpectedFile) {
			changed = true
		}
	}
	v.add("result.reportsChanged", changed, fmt.Sprintf("changed=%v want=%s", result.Changed, opts.ExpectedFile))
	v.add("result.green", result.Green, result.TestOutput)

	patchOK := strings.TrimSpace(patch) != ""
	v.add("artifact.patch.present", patchOK, "")

	var manifestOK bool
	if manifest == nil {
		v.add("artifact.manifest.present", false, "manifest artifact missing")
	} else {
		v.add("artifact.manifest.present", true, "")
		manifestOK = true
	}

	if manifestOK && patchOK {
		got := sha256Hex([]byte(patch))
		v.add("manifest.patchHash", got == manifest.PatchSHA256,
			fmt.Sprintf("patch sha256=%s manifest=%s", short(got), short(manifest.PatchSHA256)))
	} else {
		v.add("manifest.patchHash", false, "missing patch or manifest")
	}

	if manifestOK {
		hasFile := false
		allHashed := len(manifest.Files) > 0
		for _, e := range manifest.Files {
			if e.Path == filepath.ToSlash(opts.ExpectedFile) {
				hasFile = true
			}
			if len(e.SHA256) != 64 {
				allHashed = false
			}
		}
		v.add("manifest.hasExpectedFile", hasFile, opts.ExpectedFile)
		v.add("manifest.entriesHashed", allHashed, fmt.Sprintf("%d entries", len(manifest.Files)))
	} else {
		v.add("manifest.hasExpectedFile", false, "no manifest")
		v.add("manifest.entriesHashed", false, "no manifest")
	}

	if !patchOK || !manifestOK {
		v.OK = false
		return v
	}

	tmp, err := os.MkdirTemp("", "golden-verify-")
	if err != nil {
		v.add("patch.applies", false, err.Error())
		v.OK = false
		return v
	}
	defer os.RemoveAll(tmp)

	if err := copyTree(opts.PristineDir, tmp); err != nil {
		v.add("patch.applies", false, "copy pristine: "+err.Error())
		v.OK = false
		return v
	}
	patchFile := filepath.Join(tmp, "golden.patch")
	if err := os.WriteFile(patchFile, []byte(patch), 0o644); err != nil {
		v.add("patch.applies", false, err.Error())
		v.OK = false
		return v
	}
	applyOut, err := runIn(tmp, "git", "apply", "-p1", "golden.patch")
	v.add("patch.applies", err == nil, strings.TrimSpace(applyOut))
	if err != nil {
		v.OK = false
		return v
	}

	var bad []string
	for _, e := range manifest.Files {
		p := filepath.Join(tmp, filepath.FromSlash(e.Path))
		got, _, err := hashFile(p)
		if err != nil || got != e.SHA256 {
			bad = append(bad, e.Path)
		}
	}
	sort.Strings(bad)
	v.add("manifest.hashesMatch", len(bad) == 0, fmt.Sprintf("mismatched=%v", bad))

	if opts.TestCmd != "" {
		out, err := runIn(tmp, "sh", "-c", opts.TestCmd)
		v.add("tests.green", err == nil, lastLines(out, 20))
	} else {
		v.add("tests.green", false, "no test command configured")
	}

	v.OK = true
	for _, c := range v.Checks {
		if !c.OK {
			v.OK = false
		}
	}
	return v
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func hashFile(path string) (string, int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data)), nil
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func runIn(dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}
