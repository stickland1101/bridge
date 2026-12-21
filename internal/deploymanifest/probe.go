package deploymanifest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// probePinnedComponent observes one component through its explicit pin source
// and returns the observed version/tag and sha256. Any unavailable probe is an
// error so precheck grades the item UNKNOWN with probe evidence instead of PASS.
func probePinnedComponent(name string, pin *Pin) (string, string, error) {
	if pin == nil {
		return "", "", errors.New("pin missing")
	}
	if err := validatePin(name, pin); err != nil {
		return "", "", err
	}
	switch pin.Probe {
	case "docker-image":
		return probeDockerImage(name, pin.Source)
	case "file":
		return probeFileArtifact(name, expandPinHome(pin.Source))
	default:
		return "", "", fmt.Errorf("unsupported probe %q", pin.Probe)
	}
}

func expandPinHome(source string) string {
	if source != "~" && !strings.HasPrefix(source, "~/") {
		return source
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return source
	}
	if source == "~" {
		return home
	}
	return filepath.Join(home, source[2:])
}

func probeDockerImage(name, ref string) (string, string, error) {
	if name != "bridge_image" {
		return "", "", errors.New("docker-image probe only supports bridge_image")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return "", "", errors.New("docker unavailable in PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, docker, "image", "inspect", "--format", "{{.Id}}", ref)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", "", errors.New("docker image inspect timed out")
		}
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		if len(detail) > 240 {
			detail = detail[:240] + "..."
		}
		return "", "", fmt.Errorf("docker image inspect failed: %s", detail)
	}
	digest := strings.TrimSpace(string(out))
	digest = strings.TrimPrefix(digest, "sha256:")
	if !sha256Re.MatchString(digest) {
		return "", "", errors.New("docker image inspect returned invalid sha256")
	}
	return ref, digest, nil
}

func probeFileArtifact(name, path string) (string, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", fmt.Errorf("artifact missing: %s", path)
		}
		return "", "", fmt.Errorf("artifact unreadable: %s: %v", path, err)
	}
	var digest string
	isDir := info.IsDir()
	switch {
	case isDir:
		digest, err = hashDir(path)
	case info.Mode().IsRegular():
		digest, err = hashFile(path)
	default:
		return "", "", fmt.Errorf("artifact is not a regular file or directory: %s", path)
	}
	if err != nil {
		return "", "", fmt.Errorf("artifact unreadable: %s: %v", path, err)
	}
	version := readPinVersionSidecar(path, isDir)
	if version == "" && !isDir {
		if name == "acp_remote" {
			version = inferPinAcpVersion(path)
		}
		if version == "" {
			args := []string{"version"}
			if name == "acp_remote" {
				args = []string{"--version"}
			}
			version = executableVersion(path, args...)
		}
	}
	if version == "" {
		return "", "", fmt.Errorf("version/tag unverifiable at %s (observed sha256=%s)", path, digest)
	}
	return version, digest, nil
}

func readPinVersionSidecar(path string, isDir bool) string {
	candidates := []string{path + ".version"}
	if isDir {
		candidates = []string{
			filepath.Join(path, "VERSION"),
			filepath.Join(path, "version"),
			path + ".version",
		}
	}
	for _, candidate := range candidates {
		f, err := os.Open(candidate)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(f, 4096))
		_ = f.Close()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if value := strings.TrimSpace(line); value != "" {
				return value
			}
		}
	}
	return ""
}

func inferPinAcpVersion(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	parent := filepath.Dir(abs)
	if !strings.HasPrefix(filepath.Base(parent), "linux-") {
		return ""
	}
	version := filepath.Base(filepath.Dir(parent))
	if version == "" || version == "." || version == string(filepath.Separator) {
		return ""
	}
	return version
}

func executableVersion(path string, args ...string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if value := strings.TrimSpace(line); value != "" {
			return value
		}
	}
	return ""
}

// hashDir must stay byte-for-byte compatible with the Python reference
// deploy/deploy-manifest.py::_sha256_dir. os.walk hashes every file in the
// current directory (sorted) before descending into subdirectories (sorted);
// filepath.WalkDir's lexical depth-first order differs whenever a directory
// name sorts before a sibling file. A directory pin produced by one tool is
// then compared by the other, so the traversal order is part of the contract.
func hashDir(root string) (string, error) {
	h := sha256.New()
	var walk func(string) error
	walk = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		// Files first, in name order, exactly like os.walk's filenames list.
		for _, d := range entries {
			if d.IsDir() {
				continue
			}
			path := filepath.Join(dir, d.Name())
			// os.walk classifies a symlink-to-directory as a directory but,
			// with followlinks=False, neither hashes nor descends into it.
			if d.Type()&fs.ModeSymlink != 0 {
				if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
					continue
				}
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			sum, err := hashFile(path)
			if err != nil {
				return err
			}
			h.Write([]byte(filepath.ToSlash(rel)))
			h.Write([]byte{0})
			h.Write([]byte(sum))
			h.Write([]byte("\n"))
		}
		// Then subdirectories, in name order, like os.walk's dirnames list.
		for _, d := range entries {
			if !d.IsDir() {
				continue
			}
			if err := walk(filepath.Join(dir, d.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
