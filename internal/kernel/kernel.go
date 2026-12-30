// Package kernel is the Delivery Kernel machine verifier surface
// tying C1 (evidence registry), C3 (true-row verifier) and C7
// (fake-done structural guard) into one three-state issuance:
//
//   - C1: evidence handles land in DB, identical evidence dedupes
//     to one row (same evidence, same verdict, judged once).
//   - C3: deliverable only on run success + manifest 200 + digest
//     alignment; reports never participate (see funnel/c3).
//   - C7: bounded 3-round state machine — every round must bring a
//     new handle; 3 rounds without one auto-expires to blocked.
//     There is no fourth "still running" state.
//
// v2 (B4 gate衔接): Advance never swallows blocked; dependency wait
// does not consume rounds; successor generations reopen terminal
// rows without resurrecting them; handles are Canon-normalized with
// ts/run_id/state/report stripped, so probe reruns dedup instead of
// minting rounds. Shadow-first: nothing here flips flags.
package kernel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/evidence"
	"github.com/stickland1101/bridge/internal/funnel/c3"
	"github.com/stickland1101/bridge/internal/verdict"
)

//go:embed schema.sql
var Schema string

const MaxRounds = 3

type State = c3.State

const (
	Deliverable = c3.Deliverable
	Blocked     = c3.Blocked
	Unverified  = c3.Unverified
)

// EvidenceHash is the dedup identity of one evidence payload.
// JSON payloads are Canon-normalized (key order/whitespace/number
// literal irrelevant) with volatile and self-judgement keys
// stripped (B4-6/7): same snapshot rerun = same handle.
func EvidenceHash(kind string, payload []byte) string {
	body := payload
	if m, err := evidence.Decode(payload); err == nil {
		clean := evidence.StripSelfJudgement(evidence.StripVolatile(m))
		if cm, ok := clean.(map[string]any); ok {
			for _, k := range []string{"ts", "ts_utc", "run_id", "report_claim", "ReportClaim"} {
				delete(cm, k)
			}
			body = []byte(evidence.Canon(cm))
		}
	}
	h := sha256.Sum256(append([]byte(kind+"\x00"), body...))
	return hex.EncodeToString(h[:])
}

type Kernel struct {
	db  *sql.DB
	Now func() time.Time
}

func New(db *sql.DB) *Kernel { return &Kernel{db: db, Now: time.Now} }

func (k *Kernel) Migrate(ctx context.Context) error {
	if _, err := k.db.ExecContext(ctx, Schema); err != nil {
		return err
	}
	if _, err := k.db.ExecContext(ctx, c3.Schema); err != nil {
		return err
	}
	// v2 columns for pre-v2 kernel_items (B4-5).
	for _, col := range []string{"owner", "deadline", "reasons", "blocked_by"} {
		if err := k.addColumn(ctx, "kernel_items", col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return k.addColumn(ctx, "kernel_items", "generation", "INTEGER NOT NULL DEFAULT 0")
}

func (k *Kernel) addColumn(ctx context.Context, table, col, decl string) error {
	rows, err := k.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil && name == col {
			return nil
		}
	}
	_, err = k.db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+col+` `+decl)
	return err
}

func (k *Kernel) now() string { return k.Now().UTC().Format(time.RFC3339) }

// RegisterEvidence lands one handle in DB (C1). Identical evidence
// returns inserted=false — carryover never recounts a round.
func (k *Kernel) RegisterEvidence(ctx context.Context, kind string, payload []byte) (hash string, inserted bool, err error) {
	hash = EvidenceHash(kind, payload)
	res, err := k.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO kernel_evidence(hash,kind,payload,registered_at) VALUES(?,?,?,?)`,
		hash, kind, string(payload), k.now())
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return hash, n > 0, nil
}

// Item is one bounded task row (C7). Owner/Deadline/Reasons make
// blocked nameable (B4-5); BlockedBy marks dependency wait (B4-4);
// Generation distinguishes successor rows (B4-2).
type Item struct {
	ID         string
	State      State
	Round      int // rounds consumed without a new handle
	LastHandle string
	Owner      string
	Deadline   string
	Reasons    []string
	BlockedBy  string
	Generation int
}

// Advance applies one round:
//   - terminal rows never resurrect (use Successor);
//   - a blocked verdict lands blocked the same round, with reasons,
//     whether or not the handle is new (B4-2: never swallowed into
//     unverified, never resets the clock);
//   - dependency wait (BlockedBy set, verdict not deliverable)
//     consumes no round (B4-4);
//   - a new handle resets the counter; deliverable only via C3
//     deliverable in the same round as a new handle;
//   - same/absent handle consumes a round; MaxRounds expires blocked.
func Advance(it Item, newHandle string, v c3.Verdict) Item {
	return advanceState(it, newHandle, v.State, v.Reasons)
}

func advanceState(it Item, newHandle string, state State, reasons []string) Item {
	if it.State == Deliverable || it.State == Blocked {
		return it
	}
	if state == Blocked {
		it.State = Blocked
		it.Reasons = reasons
		if newHandle != "" {
			it.LastHandle = newHandle
		}
		return it
	}
	if it.BlockedBy != "" && state != Deliverable {
		it.State = Unverified
		it.Reasons = []string{"dependency_wait:" + it.BlockedBy}
		return it
	}
	if newHandle != "" && newHandle != it.LastHandle {
		it.LastHandle = newHandle
		it.Round = 0
		it.Reasons = reasons
		if state == Deliverable {
			it.State = Deliverable
			return it
		}
		it.State = Unverified
		return it
	}
	it.Round++
	it.Reasons = reasons
	if it.Round >= MaxRounds {
		it.State = Blocked
		if len(it.Reasons) == 0 {
			it.Reasons = []string{"expired_no_new_handle_3_rounds"}
		}
		return it
	}
	it.State = Unverified
	return it
}

// Successor opens the next generation of a terminal item (B4-2):
// base stale / enforce false are fixable by new evidence, but the
// terminal row stays terminal for audit. ID gains a #genN suffix.
func Successor(it Item) Item {
	base := it.ID
	if i := strings.LastIndex(base, "#gen"); i >= 0 {
		if _, err := strconv.Atoi(base[i+4:]); err == nil {
			base = base[:i]
		}
	}
	gen := it.Generation + 1
	return Item{
		ID: fmt.Sprintf("%s#gen%d", base, gen), State: Unverified,
		Owner: it.Owner, Deadline: it.Deadline, Generation: gen,
	}
}

// GuardState maps kernel issuance to c7 guard state (B4-5), one-way:
// deliverable->done is the only done channel; unverified never
// reaches done directly.
func GuardState(s State) string {
	switch s {
	case Deliverable:
		return "done"
	case Blocked:
		return "blocked"
	default:
		return "running"
	}
}

// Issue registers evidence (deduped), runs C3, records the verdict
// once per evidence hash, and advances the item. ReportClaim is
// stripped before hashing: reports are not evidence.
func (k *Kernel) Issue(ctx context.Context, it Item, in c3.Input) (Item, c3.Verdict, error) {
	in.ReportClaim = ""
	payload, err := json.Marshal(in)
	if err != nil {
		return it, c3.Verdict{}, err
	}
	hash, inserted, err := k.RegisterEvidence(ctx, "c3_input", payload)
	if err != nil {
		return it, c3.Verdict{}, err
	}
	v := c3.Verify(in)
	reasons, _ := json.Marshal(v.Reasons)
	if _, err := k.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO c3_verdicts(evidence_hash,head_sha,state,reasons,issued_at) VALUES(?,?,?,?,?)`,
		hash, in.HeadSHA, string(v.State), string(reasons), k.now()); err != nil {
		return it, c3.Verdict{}, err
	}
	handle := ""
	if inserted {
		handle = hash
	}
	it = Advance(it, handle, v)
	itemReasons, _ := json.Marshal(it.Reasons)
	if _, err := k.db.ExecContext(ctx,
		`INSERT INTO kernel_items(id,state,round,last_handle,updated_at,owner,deadline,reasons,blocked_by,generation)
		 VALUES(?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET state=excluded.state,round=excluded.round,
		   last_handle=excluded.last_handle,updated_at=excluded.updated_at,
		   owner=excluded.owner,deadline=excluded.deadline,reasons=excluded.reasons,
		   blocked_by=excluded.blocked_by,generation=excluded.generation`,
		it.ID, string(it.State), it.Round, it.LastHandle, k.now(),
		it.Owner, it.Deadline, string(itemReasons), it.BlockedBy, it.Generation); err != nil {
		return it, c3.Verdict{}, fmt.Errorf("kernel item upsert: %w", err)
	}
	return it, v, nil
}

// JudgeClaim is the decouple-4 caller: verdict.Sign is the single
// three-state judging entry and verdict.Fingerprint the evidence-set
// identity. The fingerprint is the round handle, so identical
// evidence is judged once and a repeat consumes a bounded round
// instead of minting progress. Reports never sign deliverable.
func JudgeClaim(it Item, c verdict.Claim) (Item, verdict.Verdict) {
	v := verdict.Sign(c)
	return advanceState(it, v.Fingerprint, State(v.State), v.Reasons), v
}
