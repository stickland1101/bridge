package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/spawnverdict"
)

func dbSpawnVerdictRecord(socket, dbPath, file string, jsonOut bool) {
	if file == "" {
		fmt.Fprintln(os.Stderr, "bridge db spawn-verdict-record: 需要 -spawn-file PATH")
		os.Exit(2)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		dbSpawnVerdictErr("spawn-verdict-record", err, jsonOut)
	}
	if len(raw) > spawnverdict.MaxBody {
		dbSpawnVerdictErr("spawn-verdict-record", fmt.Errorf("verdict 文件超过 %d 字节", spawnverdict.MaxBody), jsonOut)
	}
	var in spawnverdict.Verdict
	if err := json.Unmarshal(raw, &in); err != nil {
		dbSpawnVerdictErr("spawn-verdict-record", fmt.Errorf("解析 JSON: %w", err), jsonOut)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out spawnverdict.Verdict
	if socket != "" {
		out, err = spawnverdict.NewClient(socket).Record(ctx, in)
	} else {
		if dbPath == "" {
			dbPath = bridgedb.DefaultPath()
		}
		var store *bridgedb.Store
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
		if err == nil {
			defer store.Close()
			out, err = store.RecordSpawnVerdict(ctx, in)
		}
	}
	if err != nil {
		dbSpawnVerdictErr("spawn-verdict-record", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "verdict": out})
		return
	}
	fmt.Printf("recorded spawn verdict %s trace=%s outcome=%s external=%t dur_ms=%d candidates=%s\n",
		out.VerdictID, out.TraceID, out.Outcome, out.ExternalPresent, out.DurMS,
		spawnverdict.CandidateSummary(out.CandidateBackends))
}

func dbSpawnVerdictList(socket, dbPath, trace string, limit int, jsonOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var (
		items []spawnverdict.Verdict
		err   error
	)
	if socket != "" {
		items, err = spawnverdict.NewClient(socket).List(ctx, trace, limit)
	} else {
		var store *bridgedb.Store
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli", ReadOnly: true, NoRegister: true})
		if err == nil {
			defer store.Close()
			items, err = store.ListSpawnVerdicts(ctx, trace, limit)
		}
	}
	if err != nil {
		dbSpawnVerdictErr("spawn-verdict-list", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "verdicts": items})
		return
	}
	for _, v := range items {
		fmt.Printf("%s %s trace=%s outcome=%s external=%t dur_ms=%d backend=%s failure=%s candidates=%s\n",
			time.UnixMilli(v.ObservedAtMS).UTC().Format(time.RFC3339), v.VerdictID, v.TraceID,
			v.Outcome, v.ExternalPresent, v.DurMS, v.SelectedBackend, v.FailureType,
			spawnverdict.CandidateSummary(v.CandidateBackends))
	}
}

func dbSpawnVerdictErr(cmd string, err error, jsonOut bool) {
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": false, "command": cmd, "error": err.Error()})
	} else {
		fmt.Fprintf(os.Stderr, "bridge db %s: %v\n", cmd, err)
	}
	if errors.Is(err, bridgedb.ErrInvalid) || errors.Is(err, bridgedb.ErrConflict) ||
		errors.Is(err, spawnverdict.ErrInvalid) || errors.Is(err, spawnverdict.ErrConflict) {
		os.Exit(2)
	}
	os.Exit(1)
}
