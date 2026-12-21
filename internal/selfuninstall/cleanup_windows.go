//go:build windows

package selfuninstall

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// cleanupPlatform removes the Windows Scheduled Task (and a same-name legacy
// SCM service, if one exists) and schedules the running bridge.exe plus its
// registration files for deletion after this process exits. serve.log is kept.
//
// A running executable cannot delete itself on Windows. We therefore:
//  1. unregister the Scheduled Task immediately (stops future autostart/restart),
//  2. remove install.json now so a later run cannot resurrect the old install,
//  3. ask a detached PowerShell helper to delete the files after the process exits,
//  4. additionally register MoveFileEx(MOVEFILE_DELAY_UNTIL_REBOOT) as fallback.
func cleanupPlatform(opts Options, logf func(string, ...any)) error {
	exe := opts.Executable
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return fmt.Errorf("selfuninstall: locate executable: %w", err)
		}
		if exe == "" {
			return errors.New("selfuninstall: empty executable path")
		}
	}
	if !strings.EqualFold(filepath.Base(exe), "bridge.exe") {
		logf("self-uninstall: running binary is %s, not bridge.exe; skip Windows autostart removal", exe)
		return nil
	}
	installDir := filepath.Dir(exe)
	metaPath := filepath.Join(installDir, "install.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		if os.IsNotExist(err) {
			logf("self-uninstall: %s not found; portable run, skip Scheduled Task removal", metaPath)
			return nil
		}
		return fmt.Errorf("selfuninstall: read %s: %w", metaPath, err)
	}
	meta, err := decodeInstallMeta(raw)
	if err != nil {
		// Unknown install metadata: fail closed, do not delete a task/binary we
		// cannot positively associate with this process's device name.
		return fmt.Errorf("selfuninstall: parse %s: %w", metaPath, err)
	}
	if meta.Name != "" && !strings.EqualFold(meta.Name, opts.Name) {
		logf("self-uninstall: install.json belongs to %q, not %q; skip Windows uninstall", meta.Name, opts.Name)
		return nil
	}
	if meta.InstallDir != "" && !samePath(meta.InstallDir, installDir) {
		logf("self-uninstall: install.json install_dir=%s, exe dir=%s; skip Windows uninstall", meta.InstallDir, installDir)
		return nil
	}
	task := strings.TrimSpace(meta.TaskName)
	if task == "" {
		task = "bridge-serve"
	}

	var errs []error
	if err := removeScheduledTask(task, logf); err != nil {
		errs = append(errs, err)
	}
	if err := removeWindowsService(task, logf); err != nil {
		errs = append(errs, err)
	}
	if err := removeFile(metaPath, logf); err != nil {
		errs = append(errs, err)
	}
	// serve.cmd may still be open by the cmd.exe wrapper; the detached helper
	// retries it after exit. install.json above is already gone, so a failed
	// wrapper delete cannot keep autostart alive.
	if err := scheduleSelfDelete(exe, installDir, task, logf); err != nil {
		errs = append(errs, err)
	}
	if err := markDeleteOnReboot(exe, logf); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// removeScheduledTask first queries then deletes. A missing task is success, so
// duplicate logout/cleanup is idempotent. Running as SYSTEM, schtasks.exe is
// available and independent of PowerShell profiles.
func removeScheduledTask(task string, logf func(string, ...any)) error {
	query := exec.Command("schtasks.exe", "/Query", "/TN", task)
	query.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := query.Run(); err != nil {
		// Missing task is the common idempotent case. If the query failed for
		// another reason, the detached helper retries Unregister-ScheduledTask.
		logf("self-uninstall: Scheduled Task %q not present (query: %v)", task, err)
		return nil
	}
	del := exec.Command("schtasks.exe", "/Delete", "/TN", task, "/F")
	del.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := del.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		return fmt.Errorf("selfuninstall: delete Scheduled Task %q: %w (%s)", task, err, msg)
	}
	logf("self-uninstall: unregistered Scheduled Task %q", task)
	return nil
}

// removeWindowsService removes a legacy/same-name SCM service if present. The
// current installer only creates a Scheduled Task, so a missing service (exit
// code 1060) is success; 1072 means deletion is already pending.
func removeWindowsService(name string, logf func(string, ...any)) error {
	stop := exec.Command("sc.exe", "stop", name)
	stop.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = stop.Run() // already stopped / not present is fine; delete below is authoritative
	del := exec.Command("sc.exe", "delete", name)
	del.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := del.CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && (ee.ExitCode() == 1060 || ee.ExitCode() == 1072) {
			return nil
		}
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		return fmt.Errorf("selfuninstall: delete legacy service %q: %w (%s)", name, err, msg)
	}
	logf("self-uninstall: removed legacy service %q", name)
	return nil
}

// scheduleSelfDelete starts a detached PowerShell helper that waits for this
// process to exit, retries task removal, then deletes the known install files.
// It deliberately keeps serve.log and does not remove the install directory,
// because -InstallDir can point at a shared directory.
func scheduleSelfDelete(exe, installDir, task string, logf func(string, ...any)) error {
	script := deferredCleanupScript(exe, installDir, task)
	// Task Scheduler runs serve.cmd/bridge.exe inside a job object. Without
	// CREATE_BREAKAWAY_FROM_JOB the detached helper can be killed as soon as
	// the task's root process exits, leaving bridge.exe behind. Try breakaway
	// first; some hardened jobs deny it (ACCESS_DENIED), so fall back to the
	// plain detached flags and rely on MoveFileEx delete-on-reboot.
	start := func(flags uint32) (*exec.Cmd, error) {
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		err := cmd.Start()
		return cmd, err
	}
	const createBreakawayFromJob = 0x01000000
	baseFlags := uint32(windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP)
	cmd, err := start(baseFlags | createBreakawayFromJob)
	if err != nil {
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return fmt.Errorf("selfuninstall: start deferred cleanup: %w", err)
		}
		cmd, err = start(baseFlags)
		if err != nil {
			return fmt.Errorf("selfuninstall: start deferred cleanup (no breakaway): %w", err)
		}
	}
	go func() { _ = cmd.Wait() }()
	logf("self-uninstall: deferred file cleanup started (pid=%d)", cmd.Process.Pid)
	return nil
}

// markDeleteOnReboot is the fallback when the detached helper is blocked by a
// job object/permission policy: Windows deletes bridge.exe on next boot.
func markDeleteOnReboot(path string, logf func(string, ...any)) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("selfuninstall: UTF16 path: %w", err)
	}
	if err := windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT); err != nil {
		return fmt.Errorf("selfuninstall: mark %s for delete-on-reboot: %w", path, err)
	}
	logf("self-uninstall: marked %s for deletion on reboot (fallback)", path)
	return nil
}
