package credtools

import (
	"os"
	"strings"
	"testing"
	"time"
)

// fakeFileInfo is a minimal os.FileInfo for stat-injected doctor tests.
type fakeFileInfo struct {
	name string
	mode os.FileMode
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

var _ os.FileInfo = fakeFileInfo{}

func statWith(paths map[string]os.FileMode) func(string) (os.FileInfo, error) {
	return func(path string) (os.FileInfo, error) {
		if mode, ok := paths[path]; ok {
			return fakeFileInfo{name: path, mode: mode}, nil
		}
		return nil, os.ErrNotExist
	}
}

// Fail-first guard for the renewal-path visibility gap: doctor used to say
// ready=true even with local lease renewal explicitly enabled but no admin
// socket, and ignored a configured-but-missing lease token file.
func TestDoctorRenewPathAndLeaseToken(t *testing.T) {
	helpers := []string{HelperName, LeaseName}
	gitVals := []string{"!cred-git-helper"}
	env := fullEnv(time.Now())

	// Default external-watcher lane: both checks are visible and skipped, not
	// failed; existing readiness is preserved.
	rep := Doctor(doctorFor(env, helpers, gitVals))
	rp, ok := checkByName(rep, "renew-path")
	if !ok || !rp.OK || !rp.Skipped {
		t.Fatalf("renew-path default = %+v, want skipped ok", rp)
	}
	lt, ok := checkByName(rep, "lease-token")
	if !ok || !lt.OK || !lt.Skipped {
		t.Fatalf("lease-token default = %+v, want skipped ok", lt)
	}
	if !rep.OK || !rep.Ready {
		t.Fatalf("default lane must stay ready: %+v", rep)
	}

	// Local renew explicitly enabled without an admin socket must fail closed.
	env["BRIDGE_CRED_LEASE_BOOTSTRAP"] = "on"
	rep = Doctor(doctorFor(env, helpers, gitVals))
	rp, _ = checkByName(rep, "renew-path")
	if rp.OK || !rp.Fatal || rep.OK || rep.Ready {
		t.Fatalf("bootstrap on without socket = check %+v rep.ok=%v ready=%v", rp, rep.OK, rep.Ready)
	}
	if !strings.Contains(rp.Detail, "BRIDGE_CRED_ADMIN_SOCKET") {
		t.Fatalf("detail should name the missing key: %q", rp.Detail)
	}

	// A private unix socket satisfies the local renew prerequisite.
	sock := "/run/cred-broker/admin.sock"
	opts := doctorFor(env, helpers, gitVals)
	opts.Getenv = fakeEnv(map[string]string{
		"BRIDGE_CRED_URL": env["BRIDGE_CRED_URL"], "BRIDGE_CRED_TOKEN": env["BRIDGE_CRED_TOKEN"],
		"BRIDGE_CRED_EXPIRES": env["BRIDGE_CRED_EXPIRES"], "BRIDGE_CRED_MAX_EXPIRES": env["BRIDGE_CRED_MAX_EXPIRES"],
		"BRIDGE_CRED_ID": env["BRIDGE_CRED_ID"], "BRIDGE_CRED_LANE": env["BRIDGE_CRED_LANE"],
		"BRIDGE_CRED_LEASE": env["BRIDGE_CRED_LEASE"], "BRIDGE_CRED_LEASE_BOOTSTRAP": "on",
		"BRIDGE_CRED_ADMIN_SOCKET": sock,
	})
	opts.Stat = statWith(map[string]os.FileMode{sock: os.ModeSocket | 0o600})
	rep = Doctor(opts)
	rp, _ = checkByName(rep, "renew-path")
	if !rp.OK || rp.Skipped || !rep.OK || !rep.Ready {
		t.Fatalf("valid socket check = %+v rep.ok=%v ready=%v", rp, rep.OK, rep.Ready)
	}

	// Too-permissive socket must fail closed.
	opts.Stat = statWith(map[string]os.FileMode{sock: os.ModeSocket | 0o666})
	rep = Doctor(opts)
	rp, _ = checkByName(rep, "renew-path")
	if rp.OK || !rp.Fatal || rep.OK {
		t.Fatalf("world-writable socket check = %+v rep.ok=%v", rp, rep.OK)
	}

	// Configured lease token file: missing and loose modes fail; 0600 passes.
	tpath := "/run/cred-broker/lease.token"
	env["BRIDGE_CRED_LEASE_BOOTSTRAP"] = "off"
	env["BRIDGE_CRED_LEASE_TOKEN_FILE"] = tpath
	rep = Doctor(doctorFor(env, helpers, gitVals))
	lt, _ = checkByName(rep, "lease-token")
	if lt.OK || !lt.Fatal || rep.OK {
		t.Fatalf("missing lease token check = %+v rep.ok=%v", lt, rep.OK)
	}

	opts = doctorFor(env, helpers, gitVals)
	opts.Stat = statWith(map[string]os.FileMode{tpath: 0o644})
	rep = Doctor(opts)
	lt, _ = checkByName(rep, "lease-token")
	if lt.OK || !lt.Fatal || rep.OK {
		t.Fatalf("loose lease token check = %+v rep.ok=%v", lt, rep.OK)
	}

	opts = doctorFor(env, helpers, gitVals)
	opts.Stat = statWith(map[string]os.FileMode{tpath: 0o600})
	rep = Doctor(opts)
	lt, _ = checkByName(rep, "lease-token")
	if !lt.OK || lt.Skipped || !rep.OK || !rep.Ready {
		t.Fatalf("valid lease token check = %+v rep.ok=%v ready=%v", lt, rep.OK, rep.Ready)
	}
	if strings.Contains(lt.Detail, env["BRIDGE_CRED_TOKEN"]) {
		t.Fatal("check detail leaked a token")
	}
}
