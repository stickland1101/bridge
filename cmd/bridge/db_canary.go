package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/stateowner"
)

func dbDeployCanaryRecord(socket, dbPath, file string, jsonOut bool) {
	if file == "" {
		fmt.Fprintln(os.Stderr, "bridge db deploy-canary-record: 需要 -file PATH")
		os.Exit(2)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		dbCanaryErr("deploy-canary-record", err, jsonOut)
	}
	if len(raw) > 64<<10 {
		dbCanaryErr("deploy-canary-record", fmt.Errorf("结果文件超过 64KiB"), jsonOut)
	}
	var in bridgedb.DeployCanaryResult
	if err := json.Unmarshal(raw, &in); err != nil {
		dbCanaryErr("deploy-canary-record", fmt.Errorf("解析 JSON: %w", err), jsonOut)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out bridgedb.DeployCanaryResult
	if socket != "" {
		out, err = stateowner.NewClient(socket).RecordDeployCanary(ctx, in)
	} else {
		if dbPath == "" {
			dbPath = bridgedb.DefaultPath()
		}
		var store *bridgedb.Store
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
		if err == nil {
			defer store.Close()
			out, err = store.RecordDeployCanaryResult(ctx, in)
		}
	}
	if err != nil {
		dbCanaryErr("deploy-canary-record", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "result": out})
		return
	}
	fmt.Printf("recorded deploy canary %s overall=%s tag=%s sha256=%s\n",
		out.RunID, out.Overall, out.Tag, out.SHA256)
}

func dbDeployCanaryList(socket, dbPath string, limit int, jsonOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var (
		items []bridgedb.DeployCanaryResult
		err   error
	)
	if socket != "" {
		items, err = stateowner.NewClient(socket).ListDeployCanary(ctx, limit)
	} else {
		var store *bridgedb.Store
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli", ReadOnly: true, NoRegister: true})
		if err == nil {
			defer store.Close()
			items, err = store.ListDeployCanaryResults(ctx, limit)
		}
	}
	if err != nil {
		dbCanaryErr("deploy-canary-list", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "results": items})
		return
	}
	for _, rec := range items {
		fmt.Printf("%s %s tag=%s sha256=%s rollback=%t/%t\n",
			time.UnixMilli(rec.ObservedAtMS).UTC().Format(time.RFC3339), rec.Overall,
			rec.Tag, rec.SHA256, rec.Rollback.Attempted, rec.Rollback.OK)
	}
}

func dbCanaryErr(cmd string, err error, jsonOut bool) {
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": false, "command": cmd, "error": err.Error()})
	} else {
		fmt.Fprintf(os.Stderr, "bridge db %s: %v\n", cmd, err)
	}
	if errors.Is(err, bridgedb.ErrInvalid) || errors.Is(err, bridgedb.ErrConflict) {
		os.Exit(2)
	}
	os.Exit(1)
}
