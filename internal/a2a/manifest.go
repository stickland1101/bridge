package a2a

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// ManifestMediaType identifies a manifest DataPart.
const ManifestMediaType = "application/vnd.bridge.manifest+json"

var (
	ErrInvalidManifest  = errors.New("a2a: invalid manifest")
	ErrManifestNotFound = errors.New("a2a: artifact has no manifest DataPart")
)

// ManifestEntry is one logical file in a snapshot manifest.
type ManifestEntry struct {
	LogicalPath string `json:"logicalPath"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
}

// Manifest is the final artifact of a snapshot: enough information for the
// next runtime to decide what it is missing, without any file bytes.
type Manifest struct {
	Manifest []ManifestEntry `json:"manifest"`
}

// NewManifest validates and copies entries.
func NewManifest(entries []ManifestEntry) (*Manifest, error) {
	m := &Manifest{Manifest: append([]ManifestEntry(nil), entries...)}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// Validate checks paths, hashes, sizes and duplicate logical paths.
func (m *Manifest) Validate() error {
	if m == nil {
		return fmt.Errorf("%w: nil", ErrInvalidManifest)
	}
	seen := make(map[string]struct{}, len(m.Manifest))
	for i, e := range m.Manifest {
		if err := ValidateLogicalPath(e.LogicalPath); err != nil {
			return fmt.Errorf("%w: entry %d: %w", ErrInvalidManifest, i, err)
		}
		if !sha256Re.MatchString(e.SHA256) {
			return fmt.Errorf("%w: entry %d (%s): %w", ErrInvalidManifest, i, e.LogicalPath, ErrInvalidSHA256)
		}
		if e.Size < 0 {
			return fmt.Errorf("%w: entry %d (%s): negative size", ErrInvalidManifest, i, e.LogicalPath)
		}
		if _, dup := seen[e.LogicalPath]; dup {
			return fmt.Errorf("%w: duplicate logicalPath %q", ErrInvalidManifest, e.LogicalPath)
		}
		seen[e.LogicalPath] = struct{}{}
	}
	return nil
}

// Part renders the manifest as the DataPart {"manifest":[...]}.
func (m *Manifest) Part() (*a2a.Part, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	part := a2a.NewDataPart(m)
	part.MediaType = ManifestMediaType
	return part, nil
}

// Artifact wraps the manifest as a DataPart-only artifact.
func (m *Manifest) Artifact(id a2a.ArtifactID) (*a2a.Artifact, error) {
	part, err := m.Part()
	if err != nil {
		return nil, err
	}
	return &a2a.Artifact{ID: id, Name: "manifest", Parts: a2a.ContentParts{part}}, nil
}

// ManifestFromArtifact extracts the first DataPart manifest from an artifact.
func ManifestFromArtifact(a *a2a.Artifact) (*Manifest, error) {
	if a == nil {
		return nil, ErrManifestNotFound
	}
	for _, part := range a.Parts {
		if part == nil || part.Data() == nil {
			continue
		}
		raw, err := json.Marshal(part.Data())
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
		}
		if err := m.Validate(); err != nil {
			return nil, err
		}
		return &m, nil
	}
	return nil, ErrManifestNotFound
}

// ManifestFromFileMetas builds a deterministic manifest from file metadata.
func ManifestFromFileMetas(metas []FileMeta) (*Manifest, error) {
	entries := make([]ManifestEntry, 0, len(metas))
	for _, meta := range metas {
		if err := meta.Validate(); err != nil {
			return nil, err
		}
		entries = append(entries, ManifestEntry{
			LogicalPath: meta.LogicalPath,
			SHA256:      meta.SHA256,
			Size:        meta.Size,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].LogicalPath < entries[j].LogicalPath })
	return NewManifest(entries)
}

// MissingEntries returns the wanted entries that are absent locally or whose
// content hash differs. Present files with the same sha256 are not returned,
// which is what "fetch only missing files" needs. Order follows want.
func MissingEntries(local []ManifestEntry, want *Manifest) ([]ManifestEntry, error) {
	if err := want.Validate(); err != nil {
		return nil, err
	}
	have := make(map[string]string, len(local))
	for i, e := range local {
		if err := ValidateLogicalPath(e.LogicalPath); err != nil {
			return nil, fmt.Errorf("%w: local entry %d: %w", ErrInvalidManifest, i, err)
		}
		if !sha256Re.MatchString(e.SHA256) {
			return nil, fmt.Errorf("%w: local entry %d (%s): %w", ErrInvalidManifest, i, e.LogicalPath, ErrInvalidSHA256)
		}
		have[e.LogicalPath] = e.SHA256
	}
	missing := make([]ManifestEntry, 0)
	for _, e := range want.Manifest {
		if hash, ok := have[e.LogicalPath]; !ok || hash != e.SHA256 {
			missing = append(missing, e)
		}
	}
	return missing, nil
}
