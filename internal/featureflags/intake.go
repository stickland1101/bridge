package featureflags

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

var (
	// ErrUnregisteredFlag rejects a change that declares a flag absent from
	// the registry.
	ErrUnregisteredFlag = errors.New("featureflags: unregistered flag")
	// ErrExpiryMismatch rejects a declaration whose date disagrees with the
	// registry (the registry is the single source of truth).
	ErrExpiryMismatch = errors.New("featureflags: declared expiry does not match registry")
	// ErrIntakeUnavailable fails closed when the registry cannot be read.
	ErrIntakeUnavailable = errors.New("featureflags: registry unavailable at intake")
)

// FlagLookup is the read surface needed by intake.
type FlagLookup interface {
	GetFlag(context.Context, string) (bridgedb.Flag, error)
}

// Declaration is one new flag declared by a queued change.
type Declaration struct {
	Key         string
	ExpiresAtMS int64
	Raw         string
}

// ParseDeclaration accepts "key" or "key@YYYY-MM-DD". The date is interpreted
// as the end of that UTC day, matching ParseExpiry.
func ParseDeclaration(raw string) (Declaration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Declaration{}, errors.New("featureflags: empty flag declaration")
	}
	key, date, hasDate := strings.Cut(raw, "@")
	d := Declaration{Key: strings.TrimSpace(key), Raw: raw}
	if err := bridgedb.ValidateFlagKey(d.Key); err != nil {
		return Declaration{}, err
	}
	if hasDate {
		ms, err := ParseExpiry(date)
		if err != nil {
			return Declaration{}, err
		}
		d.ExpiresAtMS = ms
	}
	return d, nil
}

// ParseExpiry accepts YYYY-MM-DD (end of UTC day) or RFC3339.
func ParseExpiry(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, bridgedb.ErrFlagExpiryRequired
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC().UnixMilli(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC().Add(24*time.Hour - time.Millisecond).UnixMilli(), nil
	}
	return 0, fmt.Errorf("%w: expiry %q (want YYYY-MM-DD or RFC3339)", bridgedb.ErrInvalid, raw)
}

// CheckIntake is the gate hook: a declared new flag must be registered and
// carry an expiry date. A missing/unreadable registry fails closed.
func CheckIntake(ctx context.Context, lookup FlagLookup, decls []Declaration) error {
	if len(decls) == 0 {
		return nil
	}
	if lookup == nil {
		return ErrIntakeUnavailable
	}
	for _, d := range decls {
		if err := bridgedb.ValidateFlagKey(d.Key); err != nil {
			return err
		}
		f, err := lookup.GetFlag(ctx, d.Key)
		if errors.Is(err, bridgedb.ErrNotFound) {
			return fmt.Errorf("%w: %s (register it with an expiry first)", ErrUnregisteredFlag, d.Key)
		}
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrIntakeUnavailable, d.Key, err)
		}
		if f.ExpiresAtMS <= 0 {
			return fmt.Errorf("%w: %s", bridgedb.ErrFlagExpiryRequired, d.Key)
		}
		if f.Status == bridgedb.FlagStatusRemoved {
			return fmt.Errorf("%w: %s is removed", ErrUnregisteredFlag, d.Key)
		}
		if d.ExpiresAtMS > 0 && !sameUTCDay(d.ExpiresAtMS, f.ExpiresAtMS) {
			return fmt.Errorf("%w: %s declared %s registry %s", ErrExpiryMismatch, d.Key,
				time.UnixMilli(d.ExpiresAtMS).UTC().Format("2006-01-02"),
				time.UnixMilli(f.ExpiresAtMS).UTC().Format("2006-01-02"))
		}
	}
	return nil
}

func sameUTCDay(a, b int64) bool {
	return time.UnixMilli(a).UTC().Format("2006-01-02") == time.UnixMilli(b).UTC().Format("2006-01-02")
}
