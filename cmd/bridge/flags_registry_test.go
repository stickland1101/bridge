package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/featureflags"
)

func TestCheckFlagDeclarationsFailsClosed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")

	if err := checkFlagDeclarations(ctx, dbPath, []string{"missing.flag"}); !errors.Is(err, featureflags.ErrIntakeUnavailable) {
		t.Fatalf("missing registry err=%v want ErrIntakeUnavailable", err)
	}

	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := checkFlagDeclarations(ctx, dbPath, []string{"missing.flag"}); !errors.Is(err, featureflags.ErrUnregisteredFlag) {
		t.Fatalf("unregistered err=%v want ErrUnregisteredFlag", err)
	}

	exp := time.Now().UTC().Add(48 * time.Hour)
	if _, _, err := st.RegisterFlag(ctx, bridgedb.FlagRegisterInput{
		Key: "intake.flag", Type: bridgedb.FlagTypeRelease, Owner: "laneq",
		DefaultValue: "off", ExpiresAtMS: exp.UnixMilli(), CleanupLane: "flag-cleanup",
		Actor: "test", Reason: "fixture",
	}); err != nil {
		t.Fatal(err)
	}
	if err := checkFlagDeclarations(ctx, dbPath, []string{"intake.flag@" + exp.Format("2006-01-02")}); err != nil {
		t.Fatalf("registered declaration: %v", err)
	}
}
