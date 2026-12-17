//go:build linux

package dash

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
	"github.com/stickland1101/bridge/internal/enroll"
	"github.com/stickland1101/bridge/internal/keepersnap"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/stateowner"
	"golang.org/x/sys/unix"
)

type observerFile struct {
	mode  fs.FileMode
	size  int64
	mtime time.Time
	hash  [32]byte
}

func observerFiles(t *testing.T, dir string) map[string]observerFile {
	t.Helper()
	out := make(map[string]observerFile)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		v := observerFile{mode: info.Mode(), size: info.Size(), mtime: info.ModTime()}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			v.hash = sha256.Sum256(b)
		}
		out[path] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Watch successful writes, chmods, creates and renames, including transient
// sidecars or temp files that a before/after inventory alone could miss. Do
// not count atime or stdout/stderr; this watches the configured state tree.
func watchObserverWrites(t *testing.T, dir string) func() {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	const mask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_CLOSE_WRITE | unix.IN_MODIFY | unix.IN_ATTRIB
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_, err = unix.InotifyAddWatch(fd, path, mask)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		var buf [4096]byte
		for {
			n, err := unix.Read(fd, buf[:])
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if n > 0 || !errors.Is(err, unix.EAGAIN) {
				t.Fatalf("inotify found observer state mutations (n=%d, err=%v)", n, err)
			}
			return
		}
	}
}

func startObserverOwner(t *testing.T, socket, db string) (*stateowner.Client, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := stateowner.Serve(ctx, socket, bridgedb.Options{Path: db}); err != nil {
			t.Errorf("state owner: %v", err)
		}
	}()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	client := stateowner.NewClient(socket)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, err := client.ReadRelay(ctx)
		if err == nil || errors.Is(err, bridgedb.ErrNotFound) {
			return client, stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("state owner did not start")
	return nil, nil
}

func passiveGET(t *testing.T, h http.Handler, path string, status int, out any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.SetBasicAuth("admin", "pw")
	r.Header.Set("X-Bridge-Dash", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("GET %s = %d, want %d: %s", path, w.Code, status, w.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
	}
}

func TestTwoPassiveDashboardsLeaveStateUntouched(t *testing.T) {
	root, err := os.MkdirTemp("", "bridge-observe-") // short Unix socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("BRIDGE_STATE_DIR", root)
	t.Setenv("BRIDGE_AFFINITY", filepath.Join(root, "affinity.json"))
	t.Setenv(bridgedb.ReadEnv, "relay,lane_queue")
	t.Setenv("BRIDGE_DB", "")
	p := func(name string) string { return filepath.Join(root, name) }

	// Create and close two real WAL stores so opening either in mode=ro on a
	// reader would be able to create sidecars. Keep the relay owner separate.
	cred, err := credevents.Open(context.Background(), credevents.Options{Path: p("creds.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := cred.Close(); err != nil {
		t.Fatal(err)
	}
	lane, err := lanequeue.Open(lanequeue.Options{Path: p("lane.db"), LedgerPath: p("dispatches.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	if err := lane.Close(); err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{"creds.db", "lane.db"} {
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(p(db + suffix)); !os.IsNotExist(err) {
				t.Fatalf("fixture is not cold: %s%s: %v", db, suffix, err)
			}
		}
	}
	client, _ := startObserverOwner(t, p("state.sock"), p("bridge.db"))
	if _, err := client.PublishRelay(context.Background(), bridgedb.RelaySnapshot{
		ObservedAtMS: time.Now().UnixMilli(), Groups: []bridgedb.ObservedRelayGroup{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := credbroker.GenerateKeyMaster(p("master.key")); err != nil {
		t.Fatal(err)
	}
	policy, leases := writeSchedBase(t, root)
	for name, body := range map[string]string{
		"affinity.json":      `{"version":1,"entries":{}}`,
		"enroll.json":        `{"codes":[]}`,
		"devices.json":       `{"version":1,"hidden":{}}`,
		"executors.json":     `{"updated":1,"backends":[{"name":"old-backend"}]}`,
		"relay-control.json": `{"version":1,"groups":{}}`,
		"sessions.jsonl":     "",
		"exec-queue.json":    `{"version":1,"updated":1,"waiters":[{"id":"old","pid":1,"enqueued_at":1}]}`,
		"tasks.jsonl":        "{\"phase\":\"start\",\"trace\":\"old-task\",\"kind\":\"exec\",\"started_at\":1}\n{\"phase\":\"end\",\"trace\":\"old-task\",\"exit_code\":0,\"ended_at\":2}\n",
		"history.jsonl":      "{\"name\":\"local\",\"ts\":1,\"mem\":30}\n",
	} {
		writeFile(t, p(name), body)
	}
	for _, name := range []string{"enroll.json", "devices.json"} {
		if err := os.Chmod(p(name), 0o640); err != nil { // load used to chmod to 0600
			t.Fatal(err)
		}
	}
	admin, err := NewAdminStore("", p("dash-audit.jsonl"), "admin", "pw")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		AdminStore: admin, StatePath: p("history.jsonl"), ProcsLimit: -1,
		LocalSys:        func() proto.SysInfo { return proto.SysInfo{OK: true, Name: "local"} },
		RelayStatusPath: p("relay-status.json"), RelayControlPath: p("relay-control.json"),
		BridgeDBSocket: p("state.sock"), BridgeDBPath: p("bridge.db"),
		TasksPath: p("tasks.jsonl"), TasksN: 10,
		ExecQueuePath: p("exec-queue.json"), LaneQueuePath: p("lane.db"),
		SchedPolicyPath: policy, LeasesPath: leases, LeaseParamsPath: p("lease-params.json"),
		DeviceStatePath: p("devices.json"), ExecutorsPath: p("executors.json"),
		ExecutorDeadPath: p("executor-dead.json"), ExecutorPolicyDir: p("policies"),
		SessionEventsPath: p("sessions.jsonl"), TranscriptsDir: p("transcripts"),
		CredsDBPath: p("creds.db"), CredsStorePath: p("keystore"), CredsKeyFile: p("master.key"),
		CodegAPI:       &fakeCodegConns{},
		KeeperSnapshot: &keepersnap.Config{DiskPath: root, StateDir: root, TranscriptsPath: p("transcripts"), InboxPath: p("lane-inbox")},
	}
	isolateColabStatePaths(t, &cfg)
	before := observerFiles(t, root)
	assertUnwritten := watchObserverWrites(t, root)
	dashes := make([]*Collector, 2)
	handlers := make([]http.Handler, 2)
	for i := range dashes {
		cfg.EnrollStore, err = enroll.OpenPassive(p("enroll.json"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.CodegAPI = &fakeCodegConns{}
		c := New(loadRouter(t, `{"name":"local","local":true}`), cfg)
		c.schedUsage = func() sched.LocalUsage { return sched.LocalUsage{} }
		dashes[i], handlers[i] = c, c.Handler("admin:pw")
	}

	// Same number of collection opportunities as two 10s observers in one
	// hour, accelerated with no publishers running during the measurement.
	const rounds = 360
	for i := 0; i < rounds; i++ {
		for j, c := range dashes {
			c.Refresh(context.Background())
			h := handlers[j]
			var full Snapshot
			passiveGET(t, h, "/api/state?full=1", 200, &full)
			if full.Rev <= 0 || full.ExecQueueStatus != DataSourceStatusOK || len(full.ExecQueue) != 1 || full.ExecQueue[0].ID != "old" {
				t.Fatalf("queue must retain the publisher's expired ticket: %+v", full.ExecQueue)
			}
			if full.TasksErr != "" || len(full.Tasks) != 1 || full.Tasks[0].Trace != "old-task" || full.Tasks[0].Phase != "end" {
				t.Fatalf("task history changed or unreadable: err=%q tasks=%+v", full.TasksErr, full.Tasks)
			}
			if full.Sched == nil || full.Sched.LeasesStatus != DataSourceStatusOK || full.Sched.AffinitiesStatus != DataSourceStatusOK {
				t.Fatalf("scheduler views not observed: %+v", full.Sched)
			}
			if full.LaneQueueErr == "" || full.LaneQueue != nil {
				t.Fatalf("live lane queue must be unavailable: %+v %q", full.LaneQueue, full.LaneQueueErr)
			}
			if full.SessionReconcile == nil || !full.SessionReconcile.OK {
				t.Fatalf("independent observed zeros should reconcile: %+v", full.SessionReconcile)
			}
			var delta stateHeartbeat
			passiveGET(t, h, fmt.Sprintf("/api/state?rev=%d", full.Rev), 200, &delta)
			if !delta.Unchanged || delta.Rev != full.Rev || delta.RelayLive == nil {
				t.Fatalf("expected a delta at rev=%d", full.Rev)
			}
			var relay RelayState
			passiveGET(t, h, "/api/relay/groups", 200, &relay)
			if !relay.OK || !relay.Observed || relay.Source != "owner" || len(relay.Groups) != 0 {
				t.Fatalf("owner's empty observation not preserved: %+v", relay)
			}
			var meta credsView
			passiveGET(t, h, "/api/creds", 200, &meta)
			if !meta.OK || !meta.MissingStore {
				t.Fatalf("unpublished keystore must be marked missing: %+v", meta)
			}
			for _, api := range []string{"events", "audit", "denials", "renewals"} {
				passiveGET(t, h, "/api/creds/"+api, 503, nil)
			}
			if i == 0 {
				passiveGET(t, h, "/api/keeper/snapshot", 200, nil)
				passiveGET(t, h, "/api/keeper/inbox-wake", 200, nil)
				passiveGET(t, h, "/api/devices/enroll/list", 200, nil)
			}
		}
	}
	assertUnwritten()
	after := observerFiles(t, root)
	if !reflect.DeepEqual(before, after) {
		for path, file := range after {
			if v, ok := before[path]; !ok || v != file {
				t.Errorf("observer created/changed %s", path)
			}
		}
		for path := range before {
			if _, ok := after[path]; !ok {
				t.Errorf("observer removed %s", path)
			}
		}
	}
	t.Logf("measured %d refreshes and %d full/delta GETs: zero state-tree mutations across passive observers (exec-queue + tasks log)", 2*rounds, 4*rounds)
}

func TestRelayPilotProvenanceAndDelta(t *testing.T) {
	dir, err := os.MkdirTemp("", "bridge-relay-observe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket, legacy := filepath.Join(dir, "state.sock"), filepath.Join(dir, "status.json")
	client, stop := startObserverOwner(t, socket, filepath.Join(dir, "bridge.db"))
	c := New(loadRouter(t, ""), Config{BridgeDBSocket: socket, RelayStatusPath: legacy})
	h := c.Handler("admin:pw")
	get := func() RelayState {
		var out RelayState
		passiveGET(t, h, "/api/relay/groups", 200, &out)
		return out
	}
	publish := func(st *relayctl.StatusFile, withLegacy bool) {
		if withLegacy {
			if err := relayctl.WriteStatus(legacy, st); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := client.PublishRelay(context.Background(), relayctl.OwnerSnapshot(st, st.Updated*1000)); err != nil {
			t.Fatal(err)
		}
	}
	if got := get(); got.Observed || !got.OK || got.Fallback != "owner: no_data" {
		t.Fatalf("unpublished relay: %+v", got)
	}
	now := time.Now().Unix()
	publish(&relayctl.StatusFile{Updated: now - 60}, false)
	if got := get(); !got.Observed || !got.Stale || got.Source != "owner" {
		t.Fatalf("stale observed zero: %+v", got)
	}
	writeFile(t, legacy, "null")
	if got := get(); got.OK || got.Observed || got.Error == "" || got.Source != "legacy_json" {
		t.Fatalf("corrupt fallback: %+v", got)
	}

	g := relayctl.GroupStatus{ID: "18881", Enabled: true, Agents: 1, Members: []string{"node-a"},
		BackendStates: []relayctl.BackendStatus{{Name: "node-a", Error: "bind failed"}}}
	st := &relayctl.StatusFile{Updated: now - 2, Groups: []relayctl.GroupStatus{g}}
	publish(st, true)
	if got := get(); got.Source != "owner" || !got.Observed || got.Stale || len(got.Groups) != 1 || len(got.Groups[0].BackendStates) != 1 {
		t.Fatalf("corroborated owner must retain legacy diagnostics: %+v", got)
	}
	first := c.Refresh(context.Background())
	st.Updated++
	st.Groups[0].Updated = st.Updated
	publish(st, true)
	c.Refresh(context.Background())
	var delta stateHeartbeat
	passiveGET(t, h, fmt.Sprintf("/api/state?rev=%d", first.Rev), 200, &delta)
	if !delta.Unchanged || delta.RelayLive == nil || delta.RelayLive.GroupUpdated[g.ID] != st.Updated {
		t.Fatalf("publisher heartbeat should update times without full refresh: %+v", delta)
	}

	// Same-second structural JSON change, representing a failed mirror write.
	st.Groups[0].Agents = 0
	if err := relayctl.WriteStatus(legacy, st); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.Source != "legacy_json" || got.Fallback != "owner: behind_or_differs" || got.Groups[0].Agents != 0 {
		t.Fatalf("authoritative JSON must win over a fresh but divergent mirror: %+v", got)
	}
	c.Refresh(context.Background())
	var full Snapshot
	passiveGET(t, h, fmt.Sprintf("/api/state?rev=%d", first.Rev), 200, &full)
	if full.Rev == first.Rev || full.Relay == nil || full.Relay.Source != "legacy_json" {
		t.Fatalf("structural/provenance change must advance dash revision: %+v", full.Relay)
	}
	stop()
	if got := get(); !got.OK || !got.Observed || got.Source != "legacy_json" || got.Fallback != "owner: unavailable" {
		t.Fatalf("legacy fallback after owner disconnect: %+v", got)
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.OK || got.Observed || got.Error == "" {
		t.Fatalf("unavailable owner with no fallback: %+v", got)
	}
}
