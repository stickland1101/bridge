// Package stubserver implements a minimal A2A server used only by the
// test/a2a acceptance harness. It is a fake executor: it does not talk to any
// ACP agent. It exposes exactly the A2A 1.0 surface needed to validate the
// conformance harness and the golden-task verdict logic before the real
// a2a-server backend exists.
package stubserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ManifestVersion is the schema version of the manifest artifact.
const ManifestVersion = 1

// ManifestDir is where the stub keeps its manifest inside a workspace.
const ManifestDir = ".a2a"

// Entry describes one file produced or modified by a golden task.
type Entry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest is the artifact a golden task must return so a control plane can
// verify the patch actually reproduces the declared workspace state.
type Manifest struct {
	Version     int     `json:"version"`
	ContextID   string  `json:"contextId,omitempty"`
	Files       []Entry `json:"files"`
	PatchSHA256 string  `json:"patchSha256,omitempty"`
}

// HashFile returns the hex sha256 and size of a file.
func HashFile(path string) (string, int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data)), nil
}

// Verify checks that every manifest entry still matches the workspace content.
// It returns the list of paths that are missing or whose hash drifted.
func (m *Manifest) Verify(root string) []string {
	var bad []string
	for _, e := range m.Files {
		got, _, err := HashFile(filepath.Join(root, filepath.FromSlash(e.Path)))
		if err != nil || got != e.SHA256 {
			bad = append(bad, e.Path)
		}
	}
	sort.Strings(bad)
	return bad
}

func manifestPath(root string) string {
	return filepath.Join(root, ManifestDir, "manifest.json")
}

// LoadManifest reads the manifest persisted in a workspace, if any.
func LoadManifest(root string) (*Manifest, error) {
	data, err := os.ReadFile(manifestPath(root))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	return &m, nil
}

// SaveManifest persists the manifest inside the workspace so a new lease that
// restores the same workspace can pick it up (rotation/resume acceptance).
func SaveManifest(root string, m *Manifest) error {
	if err := os.MkdirAll(filepath.Join(root, ManifestDir), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(manifestPath(root), append(data, '\n'), 0o644)
}

// MergeEntries replaces entries with the same path and returns a sorted copy.
func MergeEntries(dst []Entry, add ...Entry) []Entry {
	byPath := make(map[string]Entry, len(dst)+len(add))
	for _, e := range dst {
		byPath[e.Path] = e
	}
	for _, e := range add {
		byPath[e.Path] = e
	}
	out := make([]Entry, 0, len(byPath))
	for _, e := range byPath {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// UnifiedDiff renders a whole-file unified diff for one path. The result is
// a valid `git apply -p1` / `patch -p1` input. Paths are slash-separated and
// relative to the workspace root.
func UnifiedDiff(relPath string, oldData, newData []byte) string {
	oldLines, oldNL := splitLines(string(oldData))
	newLines, newNL := splitLines(string(newData))
	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n", relPath)
	fmt.Fprintf(&b, "+++ b/%s\n", relPath)
	fmt.Fprintf(&b, "@@ -1,%d +1,%d @@\n", len(oldLines), len(newLines))
	for i, l := range oldLines {
		b.WriteString("-")
		b.WriteString(l)
		b.WriteString("\n")
		if i == len(oldLines)-1 && !oldNL {
			b.WriteString("\\ No newline at end of file\n")
		}
	}
	for i, l := range newLines {
		b.WriteString("+")
		b.WriteString(l)
		b.WriteString("\n")
		if i == len(newLines)-1 && !newNL {
			b.WriteString("\\ No newline at end of file\n")
		}
	}
	return b.String()
}

// splitLines splits on \n and reports whether the input ended with a newline.
func splitLines(s string) ([]string, bool) {
	if s == "" {
		return nil, false
	}
	trailingNL := strings.HasSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	if trailingNL {
		lines = lines[:len(lines)-1]
	}
	return lines, trailingNL
}

// SHA256Hex hashes bytes to hex, used for the patch digest in the manifest.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
