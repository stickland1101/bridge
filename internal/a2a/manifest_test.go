package a2a

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func entry(path, data string) ManifestEntry {
	sum := sha256.Sum256([]byte(data))
	return ManifestEntry{LogicalPath: path, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
}

func TestManifestValidate(t *testing.T) {
	m, err := NewManifest([]ManifestEntry{entry("a.txt", "a"), entry("dir/b.txt", "b")})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}

	bad := []struct {
		name    string
		entries []ManifestEntry
	}{
		{"duplicate", []ManifestEntry{entry("a.txt", "a"), entry("a.txt", "b")}},
		{"absolute", []ManifestEntry{{LogicalPath: "/etc/passwd", SHA256: entry("x", "x").SHA256}}},
		{"escape", []ManifestEntry{{LogicalPath: "../x", SHA256: entry("x", "x").SHA256}}},
		{"bad hash", []ManifestEntry{{LogicalPath: "a", SHA256: "xyz"}}},
		{"negative size", []ManifestEntry{{LogicalPath: "a", SHA256: entry("x", "x").SHA256, Size: -1}}},
	}
	for _, tc := range bad {
		if _, err := NewManifest(tc.entries); err == nil {
			t.Errorf("%s: invalid manifest accepted", tc.name)
		}
	}
	var nilManifest *Manifest
	if err := nilManifest.Validate(); err == nil {
		t.Fatal("nil manifest accepted")
	}
}

func TestManifestDataPartRoundTrip(t *testing.T) {
	m, err := NewManifest([]ManifestEntry{entry("a.txt", "a"), entry("dir/b.txt", "b")})
	if err != nil {
		t.Fatal(err)
	}
	art, err := m.Artifact(a2a.ArtifactID("manifest-1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(art.Parts) != 1 || art.Parts[0].Data() == nil {
		t.Fatal("manifest is not a DataPart artifact")
	}
	if art.Parts[0].MediaType != ManifestMediaType {
		t.Fatalf("media type %q", art.Parts[0].MediaType)
	}
	got, err := ManifestFromArtifact(art)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Manifest) != 2 || got.Manifest[0] != m.Manifest[0] || got.Manifest[1] != m.Manifest[1] {
		t.Fatalf("round trip mismatch: %+v", got)
	}

	if _, err := ManifestFromArtifact(&a2a.Artifact{Parts: a2a.ContentParts{a2a.NewTextPart("x")}}); !errors.Is(err, ErrManifestNotFound) {
		t.Fatalf("missing manifest: %v", err)
	}
}

func TestManifestRejectsTamperedDataPart(t *testing.T) {
	part := a2a.NewDataPart(map[string]any{
		"manifest": []any{
			map[string]any{"logicalPath": "/etc/passwd", "sha256": entry("x", "x").SHA256, "size": 1},
		},
	})
	_, err := ManifestFromArtifact(&a2a.Artifact{Parts: a2a.ContentParts{part}})
	if err == nil {
		t.Fatal("absolute path inside manifest accepted")
	}
}

func TestMissingEntries(t *testing.T) {
	want, err := NewManifest([]ManifestEntry{
		entry("present.txt", "same"),
		entry("changed.txt", "new"),
		entry("absent.txt", "absent"),
	})
	if err != nil {
		t.Fatal(err)
	}
	local := []ManifestEntry{
		entry("present.txt", "same"),
		entry("changed.txt", "old"),
		entry("extra.txt", "extra"),
	}
	missing, err := MissingEntries(local, want)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 2 {
		t.Fatalf("missing %d entries: %+v", len(missing), missing)
	}
	if missing[0].LogicalPath != "changed.txt" || missing[1].LogicalPath != "absent.txt" {
		t.Fatalf("unexpected missing set: %+v", missing)
	}

	all, err := MissingEntries(nil, want)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("empty local should miss everything, got %d", len(all))
	}
}

func TestManifestFromFileMetasSorted(t *testing.T) {
	a := testMeta(t, "z.txt", []byte("z"))
	b := testMeta(t, "a.txt", []byte("a"))
	m, err := ManifestFromFileMetas([]FileMeta{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Manifest) != 2 || m.Manifest[0].LogicalPath != "a.txt" || m.Manifest[1].LogicalPath != "z.txt" {
		t.Fatalf("not sorted: %+v", m.Manifest)
	}
}
