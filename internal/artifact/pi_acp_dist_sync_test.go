package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPiACPDistSyncManifest guards the single source-level dist->consumers sync
// contract (manifest carries dist sha, generated bundle sha, and the five pins).
func TestPiACPDistSyncManifest(t *testing.T) {
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "deploy", "pi-acp-dist-sync.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m struct {
		Version int `json:"version"`
		Dist    struct {
			Path         string   `json:"path"`
			SHA256       string   `json:"sha256"`
			Markers      []string `json:"markers"`
			MinMaxTokens int      `json:"min_max_tokens"`
		} `json:"dist"`
		Bundle struct {
			Name   string `json:"name"`
			SHA256 string `json:"sha256"`
			URL    string `json:"url"`
		} `json:"bundle"`
		Publish struct {
			GitRemote string `json:"git_remote"`
			Branch    string `json:"branch"`
		} `json:"publish"`
		DockerRuntime struct {
			Dockerfile    string `json:"dockerfile"`
			Arg           string `json:"arg"`
			Source        string `json:"source"`
			ContainerPath string `json:"container_path"`
		} `json:"docker_runtime"`
		ConsumerPins []struct {
			ID   string `json:"id"`
			Root string `json:"root"`
			Path string `json:"path"`
			Kind string `json:"kind"`
		} `json:"consumer_pins"`
		RuntimeConsumers []struct {
			ID   string `json:"id"`
			Root string `json:"root"`
			Path string `json:"path"`
			Kind string `json:"kind"`
			Mode string `json:"mode"`
		} `json:"runtime_consumers"`
		ArtifactsBundle struct {
			Root string `json:"root"`
			Path string `json:"path"`
		} `json:"artifacts_bundle"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if m.Version != 1 {
		t.Fatalf("manifest version = %d, want 1", m.Version)
	}
	if len(m.ConsumerPins) != 5 {
		t.Fatalf("consumer_pins = %d, want five-piece set (5)", len(m.ConsumerPins))
	}
	if len(m.RuntimeConsumers) != 1 {
		t.Fatalf("runtime_consumers = %d, want live executor bundle copy (1)", len(m.RuntimeConsumers))
	}
	rc := m.RuntimeConsumers[0]
	if rc.ID != "work-pi-acp-bundle" || rc.Root != "runtime" || rc.Path != "pi-acp-pkg.cjs" ||
		rc.Kind != "bundle-file" || rc.Mode != "0755" {
		t.Fatalf("unexpected runtime consumer: %+v", rc)
	}
	if m.Bundle.Name != "pi-acp-pkg.cjs" || len(m.Bundle.SHA256) != 64 {
		t.Fatalf("unexpected bundle entry: %+v", m.Bundle)
	}
	if m.ArtifactsBundle.Root == "" || m.ArtifactsBundle.Path == "" {
		t.Fatalf("missing artifacts_bundle")
	}
	if m.Publish.GitRemote == "" || m.Publish.Branch == "" {
		t.Fatalf("missing publish target: %+v", m.Publish)
	}

	distBytes, err := os.ReadFile(filepath.Join(root, m.Dist.Path))
	if err != nil {
		t.Fatalf("read dist: %v", err)
	}
	sum := sha256.Sum256(distBytes)
	if got := hex.EncodeToString(sum[:]); got != m.Dist.SHA256 {
		t.Fatalf("dist sha mismatch: manifest=%s actual=%s", m.Dist.SHA256, got)
	}
	distText := string(distBytes)
	for _, marker := range m.Dist.Markers {
		if !strings.Contains(distText, marker) {
			t.Fatalf("dist missing marker %q", marker)
		}
	}
	if got := strings.Count(distText, "max_tokens"); got < m.Dist.MinMaxTokens {
		t.Fatalf("dist max_tokens count = %d, want >= %d", got, m.Dist.MinMaxTokens)
	}

	dockerBytes, err := os.ReadFile(filepath.Join(root, m.DockerRuntime.Dockerfile))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	dockerText := string(dockerBytes)
	argLine := "ARG " + m.DockerRuntime.Arg + "=" + m.Dist.SHA256
	if !strings.Contains(dockerText, argLine) {
		t.Fatalf("Dockerfile missing canonical dist sha arg: %s", argLine)
	}
	copyLine := "COPY " + m.DockerRuntime.Source + " " + m.DockerRuntime.ContainerPath
	if !strings.Contains(dockerText, copyLine) {
		t.Fatalf("Dockerfile missing source-level COPY: %s", copyLine)
	}
	if !strings.Contains(dockerText, "sha256sum -c -") {
		t.Fatalf("Dockerfile runtime consumer missing sha256sum -c gate")
	}
}
