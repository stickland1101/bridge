// Package selfuninstall removes the local registration state of a bridge serve
// process after the control plane has permanently revoked it (device deleted,
// policy removed, or token rotated/revoked).
//
// The control plane is the source of truth. This package only runs after relay
// returns an explicit permanent rejection; temporary network/5xx failures keep
// the existing reconnect/backoff loop untouched.
package selfuninstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// installMeta is the subset of deploy/windows/install-bridge.ps1 install.json
// that identifies the local install. PowerShell 5.1 writes this file as UTF-8
// with BOM; decodeInstallMeta tolerates it.
type installMeta struct {
	Name       string `json:"name"`
	InstallDir string `json:"install_dir"`
	TaskName   string `json:"task_name"`
}

func decodeInstallMeta(raw []byte) (installMeta, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var meta installMeta
	err := json.Unmarshal(raw, &meta)
	return meta, err
}

// ErrSuperseded means the token file on disk no longer belongs to this process:
// a newer enrollment/install has already replaced it. The caller should exit
// without deleting any local state, otherwise an old process could uninstall a
// freshly reinstalled device.
var ErrSuperseded = errors.New("local registration belongs to a newer token")

// Options describes the local state owned by one serve process.
type Options struct {
	// Name is the relay/device name (policy filename without .json).
	Name string
	// Token is the token this process loaded at startup. It is compared with
	// on-disk files so a newer enrollment is never deleted by an old process.
	Token string
	// TokenFile is the explicit -token-file path. Empty when the token came
	// only from an environment variable (nothing to delete).
	TokenFile string
	// ConfigDir is the bridge config directory (enroll/env metadata). Optional.
	ConfigDir string
	// Executable overrides os.Executable for tests. Empty means use the real one.
	Executable string
	// Logf is optional; nil uses log.Printf.
	Logf func(string, ...any)
}

// Cleanup removes the token, enroll/env metadata and platform autostart owned
// by opts. It is idempotent: missing files/tasks are success. If the token file
// now contains a different token, it returns ErrSuperseded and leaves every
// local file alone.
func Cleanup(opts Options) error {
	logf := opts.Logf
	if logf == nil {
		logf = log.Printf
	}
	name := strings.TrimSpace(opts.Name)
	token := strings.TrimSpace(opts.Token)
	if name == "" {
		return fmt.Errorf("selfuninstall: empty device name")
	}
	if token == "" {
		return fmt.Errorf("selfuninstall: empty device token")
	}

	// Generation guard first: never touch an install that has already been
	// replaced by a newer token (e.g. reinstall while the old process is still
	// shutting down). A missing token file means the control plane/dash already
	// removed it, so cleanup may proceed.
	if opts.TokenFile != "" {
		raw, err := os.ReadFile(opts.TokenFile)
		switch {
		case err == nil:
			onDisk := strings.TrimSpace(string(raw))
			if onDisk != "" && onDisk != token {
				logf("self-uninstall: %s now contains a newer token; keep local state and exit", opts.TokenFile)
				return ErrSuperseded
			}
		case !os.IsNotExist(err):
			return fmt.Errorf("selfuninstall: read token file %s: %w", opts.TokenFile, err)
		}
	}

	var errs []error
	if opts.TokenFile != "" {
		if err := removeFile(opts.TokenFile, logf); err != nil {
			errs = append(errs, err)
		}
	}
	if opts.ConfigDir != "" {
		if err := removeEnvForToken(filepath.Join(opts.ConfigDir, name+".env"), token, logf); err != nil {
			errs = append(errs, err)
		}
		if err := removeEnrollMeta(filepath.Join(opts.ConfigDir, "enroll", name+".json"), name, opts.TokenFile, logf); err != nil {
			errs = append(errs, err)
		}
	}
	if err := cleanupPlatform(opts, logf); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func removeFile(path string, logf func(string, ...any)) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", path, err)
	} else if err == nil {
		logf("self-uninstall: removed %s", path)
	}
	return nil
}

// removeEnvForToken removes <name>.env only when it still carries this
// process's BRIDGE_TOKEN. The file is written by `bridge enroll` and contains
// the same secret as the token file; deleting a newer one would break a
// re-enrolled serve process.
func removeEnvForToken(path, token string, logf func(string, ...any)) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	match := false
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(k) == "BRIDGE_TOKEN" && strings.TrimSpace(v) == token {
			match = true
			break
		}
	}
	if !match {
		logf("self-uninstall: %s belongs to another token; keep it", path)
		return nil
	}
	return removeFile(path, logf)
}

// removeEnrollMeta removes enroll/<name>.json only when its token_file matches
// this process's token file. The metadata has no token value, so token_file is
// the ownership link. Unknown/malformed metadata is left untouched.
func removeEnrollMeta(path, name, tokenFile string, logf func(string, ...any)) error {
	if tokenFile == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	var meta struct {
		Name      string `json:"name"`
		TokenFile string `json:"token_file"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		logf("self-uninstall: malformed %s; keep it: %v", path, err)
		return nil
	}
	if meta.Name != "" && !strings.EqualFold(meta.Name, name) {
		logf("self-uninstall: %s belongs to %q; keep it", path, meta.Name)
		return nil
	}
	if meta.TokenFile == "" || !samePath(meta.TokenFile, tokenFile) {
		logf("self-uninstall: %s token_file does not match; keep it", path)
		return nil
	}
	if err := removeFile(path, logf); err != nil {
		return err
	}
	// Remove the enroll directory only when empty; never recurse.
	_ = os.Remove(filepath.Dir(path))
	return nil
}

func samePath(a, b string) bool {
	ca, errA := filepath.Abs(filepath.Clean(a))
	cb, errB := filepath.Abs(filepath.Clean(b))
	if errA != nil || errB != nil {
		ca, cb = filepath.Clean(a), filepath.Clean(b)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// preservedLogFile is intentionally kept after self-uninstall so operators can
// inspect why the device was removed and confirm no further reconnect happened.
const preservedLogFile = "serve.log"

// deferredDeleteFiles lists the install-owned files removed by the detached
// Windows helper after bridge.exe exits. serve.log is deliberately absent and
// the install directory itself is never recursively removed (-InstallDir may be
// shared; keeping the log should leave the directory in place).
func deferredDeleteFiles(exe, installDir string) []string {
	return []string{
		exe,
		filepath.Join(installDir, "serve.cmd"),
		filepath.Join(installDir, "install.json"),
		filepath.Join(installDir, "bridge.token"),
	}
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// deferredCleanupScript builds the detached PowerShell helper script. It waits
// for the running process to exit, retries task removal, and deletes only the
// known install-owned files. Keeping this builder in the portable file lets the
// Linux test suite verify that logs/directories are preserved.
func deferredCleanupScript(exe, installDir, task string) string {
	var quoted []string
	for _, f := range deferredDeleteFiles(exe, installDir) {
		quoted = append(quoted, psQuote(f))
	}
	return fmt.Sprintf(`Start-Sleep -Seconds 3
$t = Get-ScheduledTask -TaskName %s -ErrorAction SilentlyContinue
if ($t) { Unregister-ScheduledTask -TaskName %s -Confirm:$false -ErrorAction SilentlyContinue }
$svc = Get-Service -Name %s -ErrorAction SilentlyContinue
if ($svc) { & sc.exe stop %s | Out-Null; & sc.exe delete %s | Out-Null }
$files = @(%s)
foreach ($f in $files) { Remove-Item -LiteralPath $f -Force -ErrorAction SilentlyContinue }
`, psQuote(task), psQuote(task), psQuote(task), psQuote(task), psQuote(task), strings.Join(quoted, ", "))
}
