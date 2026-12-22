package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/featureflags"
)

// repeatableFlag collects -declare-flag / -trusted-actor without losing order.
type repeatableFlag []string

func (f *repeatableFlag) String() string { return strings.Join(*f, ",") }
func (f *repeatableFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

func cmdFlags(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, flagsUsage)
		os.Exit(2)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "register":
		flagsRegister(rest)
	case "list":
		flagsList(rest)
	case "show":
		flagsShow(rest)
	case "transition":
		flagsTransition(rest)
	case "kill-switch":
		flagsKillSwitch(rest)
	case "intake-check":
		flagsIntakeCheck(rest)
	case "eval":
		flagsEval(rest)
	case "snapshot":
		flagsSnapshot(rest)
	case "reconcile":
		flagsReconcile(rest)
	case "metrics":
		flagsMetrics(rest)
	case "events":
		flagsEvents(rest)
	case "cleanup":
		flagsCleanup(rest)
	case "help", "-h", "--help":
		fmt.Print(flagsUsage)
	default:
		fmt.Fprintf(os.Stderr, "bridge flags: unknown subcommand %q\n\n%s\n", sub, flagsUsage)
		os.Exit(2)
	}
}

const flagsUsage = `bridge flags - trunk feature flag registry

usage:
  bridge flags register -key K -type release|ops|experiment|permission -owner OWNER -expiry YYYY-MM-DD
                         [-default off] [-cleanup-lane flag-cleanup] [-plan PLAN.md] [-description TEXT]
  bridge flags list [-status STATUS] [-json]
  bridge flags show -key K [-json]
  bridge flags transition -key K -to off|shadow|canary|on|cleanup|removed -actor A -reason TEXT
  bridge flags kill-switch -key K -actor A -reason TEXT -trusted-actor A [-trusted-actor B]
  bridge flags intake-check -declare K[@YYYY-MM-DD] [-declare ...]
  bridge flags eval -key K [-ttl 30s] [-json]
  bridge flags snapshot export -out FILE
  bridge flags snapshot deploy -file FILE -deployment-id ID [-repo R] [-env beta] [-commit SHA]
  bridge flags reconcile [-dir .] [-json]
  bridge flags metrics [-record] [-json]
  bridge flags events [-key K] [-limit 50] [-json]
  bridge flags cleanup ensure -key K [-plan PLAN.md]

Every mutating command needs -db PATH (default BRIDGE_DB or the unified DB).
Registration always starts at off and appends a keeper-owned cleanup task to
PLAN; the state machine is off -> shadow -> canary -> on -> cleanup -> removed.
`

func flagDBPath(fs *flag.FlagSet, db *string) {
	fs.StringVar(db, "db", bridgedb.DefaultPath(), "unified SQLite DB path (BRIDGE_DB)")
}

func openFlagStore(path string, readOnly bool) *bridgedb.Store {
	ctx := context.Background()
	if readOnly {
		if _, err := os.Stat(path); err != nil {
			flagDie("read %s: %v", path, err)
		}
	}
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, Role: "flags", ReadOnly: readOnly, NoRegister: true})
	if err != nil {
		flagDie("open %s: %v", path, err)
	}
	return st
}

func flagDie(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "bridge flags: "+format+"\n", args...)
	os.Exit(1)
}

func defaultFlagPlanPath() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_PLAN")); v != "" {
		return v
	}
	if v := defaultPlanPath(); v != "" {
		return v
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "PLAN.md"
	}
	return filepath.Join(dir, "bridge", "PLAN.md")
}

func defaultFlagActor() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_ACTOR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("USER")); v != "" {
		return v
	}
	return "operator"
}

func flagsRegister(args []string) {
	fs := flag.NewFlagSet("flags register", flag.ExitOnError)
	key := fs.String("key", "", "flag key")
	typ := fs.String("type", bridgedb.FlagTypeRelease, "release|ops|experiment|permission")
	owner := fs.String("owner", "", "owner chain/name")
	expiry := fs.String("expiry", "", "YYYY-MM-DD or RFC3339")
	def := fs.String("default", "off", "default value")
	lane := fs.String("cleanup-lane", "flag-cleanup", "cleanup lane")
	plan := fs.String("plan", defaultFlagPlanPath(), "PLAN pointer file")
	desc := fs.String("description", "", "description")
	actor := fs.String("actor", defaultFlagActor(), "audit actor")
	reason := fs.String("reason", "register flag", "audit reason")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	if *key == "" || *owner == "" || *expiry == "" {
		flagDie("register needs -key, -owner and -expiry")
	}
	expiresMS, err := featureflags.ParseExpiry(*expiry)
	if err != nil {
		flagDie("%v", err)
	}
	st := openFlagStore(db, false)
	defer st.Close()
	f, ev, err := featureflags.RegisterWithCleanup(context.Background(), st, bridgedb.FlagRegisterInput{
		Key: *key, Type: *typ, Owner: *owner, DefaultValue: *def, ExpiresAtMS: expiresMS,
		CleanupLane: *lane, Description: *desc, Actor: *actor, Reason: *reason,
	}, *plan)
	if err != nil {
		flagDie("register %s: %v", *key, err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "flag": f, "event": ev, "plan": *plan})
		return
	}
	fmt.Printf("flag: %s\ntype: %s\nowner: %s\nstatus: %s\nexpires: %s\ncleanup: %s\nplan: %s\nevent: %d %s\n",
		f.Key, f.Type, f.Owner, f.Status, f.ExpiresAt(), f.CleanupPointer, *plan, ev.EventID, ev.Kind)
}

func flagsList(args []string) {
	fs := flag.NewFlagSet("flags list", flag.ExitOnError)
	status := fs.String("status", "", "filter status")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	st := openFlagStore(db, true)
	defer st.Close()
	items, err := st.ListFlags(context.Background(), *status)
	if err != nil {
		flagDie("list: %v", err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "flags": items})
		return
	}
	fmt.Printf("db: %s\n", db)
	if len(items) == 0 {
		fmt.Println("no flags")
		return
	}
	fmt.Println("KEY\tTYPE\tSTATUS\tOWNER\tEXPIRES\tCLEANUP")
	for _, f := range items {
		fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n", f.Key, f.Type, f.Status, f.Owner, f.ExpiresAt(), f.CleanupPointer)
	}
}

func flagsShow(args []string) {
	fs := flag.NewFlagSet("flags show", flag.ExitOnError)
	key := fs.String("key", "", "flag key")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	if *key == "" && fs.NArg() > 0 {
		*key = fs.Arg(0)
	}
	if *key == "" {
		flagDie("show needs -key")
	}
	st := openFlagStore(db, true)
	defer st.Close()
	f, err := st.GetFlag(context.Background(), *key)
	if err != nil {
		flagDie("show %s: %v", *key, err)
	}
	events, _ := st.ListFlagEvents(context.Background(), *key, 20)
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "flag": f, "events": events})
		return
	}
	fmt.Printf("flag: %s\nstatus: %s\ntype: %s\nowner: %s\nexpires: %s\ncleanup: %s\n",
		f.Key, f.Status, f.Type, f.Owner, f.ExpiresAt(), f.CleanupPointer)
	for _, e := range events {
		fmt.Printf("event %d: %s %s->%s actor=%s reason=%s\n", e.EventID, e.Kind, e.FromStatus, e.ToStatus, e.Actor, e.Reason)
	}
}

func flagsTransition(args []string) {
	fs := flag.NewFlagSet("flags transition", flag.ExitOnError)
	key := fs.String("key", "", "flag key")
	to := fs.String("to", "", "target status")
	actor := fs.String("actor", defaultFlagActor(), "audit actor")
	reason := fs.String("reason", "", "audit reason")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	if *key == "" || *to == "" {
		flagDie("transition needs -key and -to")
	}
	if strings.TrimSpace(*reason) == "" {
		flagDie("transition needs -reason (audited)")
	}
	st := openFlagStore(db, false)
	defer st.Close()
	f, ev, err := st.TransitionFlag(context.Background(), bridgedb.FlagTransitionInput{
		Key: *key, To: *to, Actor: *actor, Reason: *reason,
	})
	if err != nil {
		flagDie("transition %s -> %s: %v", *key, *to, err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "flag": f, "event": ev})
		return
	}
	fmt.Printf("flag: %s\nstatus: %s\nevent: %d %s->%s\n", f.Key, f.Status, ev.EventID, ev.FromStatus, ev.ToStatus)
}

func flagsKillSwitch(args []string) {
	fs := flag.NewFlagSet("flags kill-switch", flag.ExitOnError)
	key := fs.String("key", "", "flag key")
	actor := fs.String("actor", "", "trusted audit actor")
	reason := fs.String("reason", "", "incident reason (required)")
	var trusted repeatableFlag
	fs.Var(&trusted, "trusted-actor", "trusted identity (repeatable; env BRIDGE_TRUSTED_FLAG_ACTORS)")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	if len(trusted) == 0 {
		for _, a := range strings.Split(os.Getenv("BRIDGE_TRUSTED_FLAG_ACTORS"), ",") {
			if a = strings.TrimSpace(a); a != "" {
				trusted = append(trusted, a)
			}
		}
	}
	okTrusted := false
	for _, a := range trusted {
		if a == *actor && *actor != "" {
			okTrusted = true
		}
	}
	if *key == "" || *actor == "" || *reason == "" {
		flagDie("kill-switch needs -key, -actor, -reason")
	}
	if !okTrusted {
		flagDie("kill-switch actor %q is not trusted (use -trusted-actor or BRIDGE_TRUSTED_FLAG_ACTORS)", *actor)
	}
	st := openFlagStore(db, false)
	defer st.Close()
	f, ev, err := st.KillSwitchFlag(context.Background(), bridgedb.FlagKillSwitchInput{
		Key: *key, Actor: *actor, Reason: *reason, Trusted: true,
	})
	if err != nil {
		flagDie("kill-switch %s: %v", *key, err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "flag": f, "event": ev})
		return
	}
	fmt.Printf("flag: %s\nstatus: %s\nevent: %d kill_switch actor=%s\n", f.Key, f.Status, ev.EventID, ev.Actor)
}

func flagsIntakeCheck(args []string) {
	fs := flag.NewFlagSet("flags intake-check", flag.ExitOnError)
	var decls repeatableFlag
	fs.Var(&decls, "declare", "declared new flag K[@YYYY-MM-DD] (repeatable)")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	parsed := make([]featureflags.Declaration, 0, len(decls))
	for _, raw := range decls {
		d, err := featureflags.ParseDeclaration(raw)
		if err != nil {
			flagDie("%v", err)
		}
		parsed = append(parsed, d)
	}
	st := openFlagStore(db, true)
	defer st.Close()
	err := featureflags.CheckIntake(context.Background(), st, parsed)
	if *jsonOut {
		out := map[string]any{"ok": err == nil, "declarations": parsed}
		if err != nil {
			out["error"] = err.Error()
		}
		writeJSON(os.Stdout, out)
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "intake rejected: %v\n", err)
	} else {
		fmt.Printf("intake ok: %d declaration(s)\n", len(parsed))
	}
	if err != nil {
		os.Exit(5)
	}
}

func flagsEval(args []string) {
	fs := flag.NewFlagSet("flags eval", flag.ExitOnError)
	key := fs.String("key", "", "flag key")
	ttl := fs.Duration("ttl", 30*time.Second, "runtime cache TTL")
	refresh := fs.Bool("refresh", false, "check event watermark before read")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	if *key == "" {
		flagDie("eval needs -key")
	}
	st := openFlagStore(db, true)
	defer st.Close()
	rt := featureflags.NewRuntime(st, *ttl)
	if *refresh {
		if _, err := rt.Refresh(context.Background()); err != nil {
			flagDie("refresh: %v", err)
		}
	}
	f, err := rt.Get(context.Background(), *key)
	if err != nil {
		flagDie("eval %s: %v", *key, err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "flag": f})
		return
	}
	fmt.Printf("%s=%s status=%s type=%s owner=%s\n", f.Key, f.DefaultValue, f.Status, f.Type, f.Owner)
}

func flagsSnapshot(args []string) {
	if len(args) == 0 {
		flagDie("snapshot needs export|deploy")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "export":
		fs := flag.NewFlagSet("flags snapshot export", flag.ExitOnError)
		out := fs.String("out", "", "output file (empty=stdout)")
		jsonOut := fs.Bool("json", false, "JSON summary")
		var db string
		flagDBPath(fs, &db)
		fs.Parse(rest)
		st := openFlagStore(db, true)
		defer st.Close()
		snap, raw, err := featureflags.ExportSnapshot(context.Background(), st, 0)
		if err != nil {
			flagDie("snapshot export: %v", err)
		}
		if *out != "" {
			if err := os.WriteFile(*out, raw, 0o644); err != nil {
				flagDie("write %s: %v", *out, err)
			}
		}
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "version": snap.Version, "flags": len(snap.Flags), "out": *out})
		} else if *out == "" {
			os.Stdout.Write(raw)
		} else {
			fmt.Printf("snapshot: %s\nversion: %s\nflags: %d\n", *out, snap.Version, len(snap.Flags))
		}
	case "deploy":
		fs := flag.NewFlagSet("flags snapshot deploy", flag.ExitOnError)
		file := fs.String("file", "", "snapshot JSON file")
		id := fs.String("deployment-id", "", "deployment identity")
		repo := fs.String("repo", "", "deploying repo")
		env := fs.String("env", "", "environment")
		commit := fs.String("commit", "", "deployed commit")
		by := fs.String("applied-by", defaultFlagActor(), "audit actor")
		jsonOut := fs.Bool("json", false, "JSON output")
		var db string
		flagDBPath(fs, &db)
		fs.Parse(rest)
		if *file == "" || *id == "" {
			flagDie("snapshot deploy needs -file and -deployment-id")
		}
		raw, err := os.ReadFile(*file)
		if err != nil {
			flagDie("read %s: %v", *file, err)
		}
		snap, err := featureflags.DecodeSnapshot(raw)
		if err != nil {
			flagDie("decode snapshot: %v", err)
		}
		dep, err := featureflags.DeploymentFor(snap, *id, *repo, *env, *commit, *by, time.Now().UTC().UnixMilli())
		if err != nil {
			flagDie("build deployment: %v", err)
		}
		st := openFlagStore(db, false)
		defer st.Close()
		got, err := st.RecordDeployment(context.Background(), dep)
		if err != nil {
			flagDie("record deployment: %v", err)
		}
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "deployment": got})
			return
		}
		fmt.Printf("deployment: %s\nrepo: %s env: %s\nflag_snapshot_version: %s\n", got.DeploymentID, got.Repo, got.Environment, got.FlagSnapshotVersion)
	default:
		flagDie("snapshot: unknown subcommand %q", sub)
	}
}

func flagsReconcile(args []string) {
	fs := flag.NewFlagSet("flags reconcile", flag.ExitOnError)
	dir := fs.String("dir", ".", "code root to scan")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	st := openFlagStore(db, true)
	defer st.Close()
	flags, err := st.ListFlags(context.Background(), "")
	if err != nil {
		flagDie("list registry: %v", err)
	}
	refs, err := featureflags.ScanReferences(*dir)
	if err != nil {
		flagDie("scan %s: %v", *dir, err)
	}
	rep := featureflags.Reconcile(flags, refs, time.Now().UTC().UnixMilli())
	if *jsonOut {
		writeJSON(os.Stdout, rep)
	} else {
		fmt.Printf("registry: %d  references: %d  alerts: %d\n", len(rep.Registry), len(rep.References), len(rep.Alerts))
		for _, a := range rep.Alerts {
			fmt.Println(a)
		}
	}
	if !rep.OK {
		os.Exit(1)
	}
}

func flagsMetrics(args []string) {
	fs := flag.NewFlagSet("flags metrics", flag.ExitOnError)
	record := fs.Bool("record", false, "write metrics into metrics_samples")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	st := openFlagStore(db, !*record)
	defer st.Close()
	var m bridgedb.FlagMetrics
	var err error
	if *record {
		m, err = st.RecordFlagMetrics(context.Background(), 0)
	} else {
		m, err = st.FlagMetrics(context.Background(), 0)
	}
	if err != nil {
		flagDie("metrics: %v", err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "metrics": m})
		return
	}
	fmt.Printf("total=%d live=%d active=%d expired=%d cleanup_pending=%d\n", m.Total, m.Live, m.Active, m.Expired, m.CleanupPending)
	for k, v := range m.ByStatus {
		fmt.Printf("status[%s]=%d\n", k, v)
	}
}

func flagsEvents(args []string) {
	fs := flag.NewFlagSet("flags events", flag.ExitOnError)
	key := fs.String("key", "", "flag key (empty=all)")
	limit := fs.Int("limit", 50, "max events")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args)
	st := openFlagStore(db, true)
	defer st.Close()
	events, err := st.ListFlagEvents(context.Background(), *key, *limit)
	if err != nil {
		flagDie("events: %v", err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "events": events})
		return
	}
	for _, e := range events {
		fmt.Printf("%d %s %s %s->%s actor=%s reason=%s\n", e.EventID,
			time.UnixMilli(e.CreatedAtMS).UTC().Format(time.RFC3339), e.Kind, e.FromStatus, e.ToStatus, e.Actor, e.Reason)
	}
}

func flagsCleanup(args []string) {
	if len(args) == 0 || args[0] != "ensure" {
		flagDie("cleanup needs ensure -key K")
	}
	fs := flag.NewFlagSet("flags cleanup ensure", flag.ExitOnError)
	key := fs.String("key", "", "flag key")
	plan := fs.String("plan", defaultFlagPlanPath(), "PLAN pointer file")
	jsonOut := fs.Bool("json", false, "JSON output")
	var db string
	flagDBPath(fs, &db)
	fs.Parse(args[1:])
	if *key == "" {
		flagDie("cleanup ensure needs -key")
	}
	st := openFlagStore(db, true)
	defer st.Close()
	f, err := st.GetFlag(context.Background(), *key)
	if err != nil {
		flagDie("cleanup %s: %v", *key, err)
	}
	pointer, appended, err := featureflags.EnsureCleanupTask(*plan, f)
	if err != nil {
		flagDie("cleanup %s: %v", *key, err)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "pointer": pointer, "appended": appended, "plan": *plan})
		return
	}
	fmt.Printf("pointer: %s\nappended: %v\nplan: %s\n", pointer, appended, *plan)
}

// checkFlagDeclarations is the laneq intake hook. With no declarations it is a
// no-op; with declarations a missing/unreadable registry fails closed.
func checkFlagDeclarations(ctx context.Context, dbPath string, raws []string) error {
	if len(raws) == 0 {
		return nil
	}
	decls := make([]featureflags.Declaration, 0, len(raws))
	for _, raw := range raws {
		d, err := featureflags.ParseDeclaration(raw)
		if err != nil {
			return err
		}
		decls = append(decls, d)
	}
	if strings.TrimSpace(dbPath) == "" {
		return featureflags.ErrIntakeUnavailable
	}
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("%w: %s: %v", featureflags.ErrIntakeUnavailable, dbPath, err)
	}
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "laneq-intake", ReadOnly: true, NoRegister: true})
	if err != nil {
		return fmt.Errorf("%w: %s: %v", featureflags.ErrIntakeUnavailable, dbPath, err)
	}
	defer st.Close()
	return featureflags.CheckIntake(ctx, st, decls)
}
