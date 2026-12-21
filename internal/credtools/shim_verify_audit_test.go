package credtools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Audit-true-verify: doctor must read the credential tool targets, not just
// trust LookPath. A stale generated shim (pointing at a missing/old bridge) or
// an unreadable target is NOT a healthy helper.
func TestDoctorHelpersReadContentAndFailClosed(t *testing.T) {
	env := fullEnv(time.Now())
	helpers := []string{HelperName, LeaseName}
	helperVals := []string{"!cred-git-helper"}

	t.Run("stale generated shim fails", func(t *testing.T) {
		opts := doctorFor(env, helpers, helperVals)
		opts.ReadFile = func(path string) ([]byte, error) {
			switch filepath.Base(path) {
			case HelperName:
				return []byte(ShimContent("/nonexistent/old-bridge", "cred git-helper")), nil
			case LeaseName:
				return []byte(ShimContent("/nonexistent/old-bridge", "cred lease")), nil
			}
			return nil, errors.New("unexpected read")
		}
		rep := Doctor(opts)
		c, _ := checkByName(rep, "helpers")
		if c.OK || rep.Ready {
			t.Fatalf("stale shim falsely reported OK: check=%+v ready=%v", c, rep.Ready)
		}
	})

	t.Run("unreadable target fails", func(t *testing.T) {
		opts := doctorFor(env, helpers, helperVals)
		opts.ReadFile = func(string) ([]byte, error) { return nil, os.ErrNotExist }
		rep := Doctor(opts)
		c, _ := checkByName(rep, "helpers")
		if c.OK || rep.Ready {
			t.Fatalf("unreadable helper falsely reported OK: check=%+v ready=%v", c, rep.Ready)
		}
	})

	t.Run("valid generated shims pass", func(t *testing.T) {
		dir := t.TempDir()
		bridge := filepath.Join(dir, "bridge")
		if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		opts := doctorFor(env, helpers, helperVals)
		opts.ReadFile = func(path string) ([]byte, error) {
			switch filepath.Base(path) {
			case HelperName:
				return []byte(ShimContent(bridge, "cred git-helper")), nil
			case LeaseName:
				return []byte(ShimContent(bridge, "cred lease")), nil
			}
			return nil, errors.New("unexpected read")
		}
		opts.Stat = os.Stat
		rep := Doctor(opts)
		c, _ := checkByName(rep, "helpers")
		if !c.OK || !rep.Ready || !rep.OK {
			t.Fatalf("valid shims rejected: check=%+v rep=%+v", c, rep)
		}
	})

	t.Run("non-shell standalone binary still passes", func(t *testing.T) {
		opts := doctorFor(env, helpers, helperVals)
		opts.ReadFile = func(string) ([]byte, error) { return []byte("\x7fELF real standalone binary"), nil }
		rep := Doctor(opts)
		c, _ := checkByName(rep, "helpers")
		if !c.OK {
			t.Fatalf("standalone binary must still count: %+v", c)
		}
	})
}

// Audit-true-verify: SelfInstall's already-ok shortcut trusted Find() alone.
// A stale generated shim whose body does not point at the current bridge must
// be repaired, while a real standalone binary stays authoritative.
func TestSelfInstallRepairsStaleGeneratedShim(t *testing.T) {
	dir := t.TempDir()
	bridge := filepath.Join(dir, "bridge")
	if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	installDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(installDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldBridge := filepath.Join(dir, "old-bridge")
	if err := os.WriteFile(oldBridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(installDir, HelperName)
	leasePath := filepath.Join(installDir, LeaseName)
	if err := os.WriteFile(helperPath, []byte(ShimContent(oldBridge, "cred git-helper")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leasePath, []byte(ShimContent(oldBridge, "cred lease")), 0o755); err != nil {
		t.Fatal(err)
	}
	var logs []string
	ok := SelfInstallWith(SelfInstallConfig{
		Getenv: fakeEnv(map[string]string{"BRIDGE_CRED_DISPATCH": "on"}),
		Exe:    bridge,
		Dirs:   []string{installDir},
		Find: func(name string) string {
			if name == HelperName {
				return helperPath
			}
			return leasePath
		},
		Logf: func(f string, a ...any) { logs = append(logs, f) },
	})
	realBridge, err := filepath.EvalSymlinks(bridge)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("SelfInstall kept stale generated shim: logs=%v", logs)
	}
	hb, _ := os.ReadFile(helperPath)
	lb, _ := os.ReadFile(leasePath)
	if string(hb) != ShimContent(realBridge, "cred git-helper") || !strings.Contains(string(hb), realBridge) {
		t.Fatalf("helper shim not repaired: %q", hb)
	}
	if string(lb) != ShimContent(realBridge, "cred lease") {
		t.Fatalf("lease shim not repaired: %q", lb)
	}
}
