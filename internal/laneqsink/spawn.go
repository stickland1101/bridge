package laneqsink

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type spawnBaseline struct {
	MaxConversationID int64
	TranscriptSizes   map[string]int64
}

type spawnProof struct {
	Verified       bool
	ExternalID     string
	ConversationID int64
	Transcript     string
	BaselineBytes  int64
	CurrentBytes   int64
	Reason         string
}

type convRow struct {
	ID         int64
	Title      string
	ExternalID string
	GitBranch  string
	Folder     int
}

func takeSpawnBaseline(dbPath, transcriptDir string) spawnBaseline {
	b := spawnBaseline{TranscriptSizes: map[string]int64{}}
	if maxID, err := maxConversationID(dbPath); err == nil {
		b.MaxConversationID = maxID
	}
	if entries, err := os.ReadDir(transcriptDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
				continue
			}
			if info, err := ent.Info(); err == nil {
				b.TranscriptSizes[ent.Name()] = info.Size()
			}
		}
	}
	return b
}

func sqliteReadDSN(path string) string {
	return "file:" + filepath.ToSlash(path) + "?mode=ro&_pragma=busy_timeout(1000)"
}

type conversationSchema struct {
	table    string
	hasID    bool
	title    string
	external string
	branch   string
	folder   string
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// detectConversationSchema adapts to codeg's actual table/column names instead
// of assuming optional columns (e.g. git_branch/folder) exist. It accepts
// either singular conversation or plural conversations and only requires an id
// column; missing optional columns are read as empty/zero.
func detectConversationSchema(db *sql.DB) (conversationSchema, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND lower(name) IN ('conversation','conversations')`)
	if err != nil {
		return conversationSchema{}, err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return conversationSchema{}, err
		}
		names = append(names, name)
	}
	if err := rows.Close(); err != nil {
		return conversationSchema{}, err
	}
	if err := rows.Err(); err != nil {
		return conversationSchema{}, err
	}
	if len(names) == 0 {
		return conversationSchema{}, fmt.Errorf("conversation table not found")
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.EqualFold(names[i], "conversation") && !strings.EqualFold(names[j], "conversation")
	})
	sch := conversationSchema{table: names[0]}
	cols, err := db.Query(`PRAGMA table_info(` + quoteIdent(sch.table) + `)`)
	if err != nil {
		return conversationSchema{}, err
	}
	for cols.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := cols.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			cols.Close()
			return conversationSchema{}, err
		}
		switch strings.ToLower(name) {
		case "id":
			sch.hasID = true
		case "title":
			sch.title = name
		case "external_id":
			sch.external = name
		case "git_branch", "branch":
			if sch.branch == "" {
				sch.branch = name
			}
		case "folder", "folder_id", "folderid":
			if sch.folder == "" {
				sch.folder = name
			}
		}
	}
	if err := cols.Close(); err != nil {
		return conversationSchema{}, err
	}
	if err := cols.Err(); err != nil {
		return conversationSchema{}, err
	}
	if !sch.hasID {
		return conversationSchema{}, fmt.Errorf("conversation table %s has no id column", sch.table)
	}
	return sch, nil
}

func (sch conversationSchema) expr(col, fallback string) string {
	if col == "" {
		return fallback
	}
	return "COALESCE(" + quoteIdent(col) + ", " + fallback + ")"
}

func maxConversationID(dbPath string) (int64, error) {
	if strings.TrimSpace(dbPath) == "" {
		return 0, fmt.Errorf("codeg DB path is empty")
	}
	db, err := sql.Open("sqlite", sqliteReadDSN(dbPath))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	sch, err := detectConversationSchema(db)
	if err != nil {
		return 0, err
	}
	var maxID sql.NullInt64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id),0) FROM ` + quoteIdent(sch.table)).Scan(&maxID); err != nil {
		return 0, err
	}
	return maxID.Int64, nil
}

func newConversationRows(dbPath string, afterID int64) ([]convRow, error) {
	db, err := sql.Open("sqlite", sqliteReadDSN(dbPath))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	sch, err := detectConversationSchema(db)
	if err != nil {
		return nil, err
	}
	q := `SELECT id, ` +
		sch.expr(sch.title, "''") + `, ` +
		sch.expr(sch.external, "''") + `, ` +
		sch.expr(sch.branch, "''") + `, ` +
		sch.expr(sch.folder, "0") + `
		FROM ` + quoteIdent(sch.table) + ` WHERE id > ? ORDER BY id ASC`
	rows, err := db.Query(q, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []convRow
	for rows.Next() {
		var r convRow
		if err := rows.Scan(&r.ID, &r.Title, &r.ExternalID, &r.GitBranch, &r.Folder); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func runePrefix(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

func chooseConversationRow(rows []convRow, prompt string, snap sessionSnapshot) (convRow, bool) {
	if len(rows) == 0 {
		return convRow{}, false
	}
	if snap.ConversationID != "" {
		if id, err := strconv.ParseInt(snap.ConversationID, 10, 64); err == nil {
			for _, r := range rows {
				if r.ID == id {
					return r, true
				}
			}
		}
	}
	if snap.ExternalID != "" {
		for _, r := range rows {
			if r.ExternalID == snap.ExternalID {
				return r, true
			}
		}
	}
	prefix := runePrefix(prompt, 24)
	if prefix != "" {
		for _, r := range rows {
			if strings.HasPrefix(strings.TrimSpace(r.Title), prefix) {
				return r, true
			}
		}
	}
	if len(rows) == 1 {
		return rows[0], true
	}
	return convRow{}, false
}

func fileSizeIfExists(path string) (int64, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return 0, false
	}
	return info.Size(), true
}

func checkSpawnOnce(dbPath, transcriptDir string, baseline spawnBaseline, prompt string, snap sessionSnapshot) spawnProof {
	rows, err := newConversationRows(dbPath, baseline.MaxConversationID)
	if err != nil {
		return spawnProof{Reason: "conversation DB not verifiable yet: " + err.Error()}
	}
	row, ok := chooseConversationRow(rows, prompt, snap)
	if !ok {
		if len(rows) == 0 {
			return spawnProof{Reason: "no new conversation row"}
		}
		return spawnProof{Reason: "new conversation row does not match this dispatch"}
	}
	proof := spawnProof{ConversationID: row.ID, ExternalID: strings.TrimSpace(row.ExternalID)}

	// Candidate transcript external ids: DB row first, then snapshot.
	var candidates []string
	addCandidate := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		for _, x := range candidates {
			if x == v {
				return
			}
		}
		candidates = append(candidates, v)
	}
	addCandidate(row.ExternalID)
	addCandidate(snap.ExternalID)
	for _, ext := range candidates {
		name := ext + ".jsonl"
		size, exists := fileSizeIfExists(filepath.Join(transcriptDir, name))
		base := baseline.TranscriptSizes[name]
		if exists && size > 0 && size > base {
			proof.Verified = true
			proof.ExternalID = ext
			proof.Transcript = filepath.Join(transcriptDir, name)
			proof.BaselineBytes = base
			proof.CurrentBytes = size
			return proof
		}
		proof.Reason = fmt.Sprintf("conversation row %d found, transcript %s has not grown (base=%d now=%d)", row.ID, name, base, size)
	}

	// Fallback: one newly grown transcript file (useful when DB external_id is
	// also null). Ambiguous growth is not proof.
	type grown struct {
		ext  string
		size int64
		base int64
	}
	var grew []grown
	if entries, err := os.ReadDir(transcriptDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
				continue
			}
			info, err := ent.Info()
			if err != nil {
				continue
			}
			base := baseline.TranscriptSizes[ent.Name()]
			if info.Size() > 0 && info.Size() > base {
				ext := strings.TrimSuffix(ent.Name(), ".jsonl")
				already := false
				for _, c := range candidates {
					if c == ext {
						already = true
					}
				}
				if !already {
					grew = append(grew, grown{ext: ext, size: info.Size(), base: base})
				}
			}
		}
	}
	sort.Slice(grew, func(i, j int) bool { return grew[i].ext < grew[j].ext })
	if len(grew) == 1 {
		proof.Verified = true
		proof.ExternalID = grew[0].ext
		proof.Transcript = filepath.Join(transcriptDir, grew[0].ext+".jsonl")
		proof.BaselineBytes = grew[0].base
		proof.CurrentBytes = grew[0].size
		return proof
	}
	if len(grew) > 1 {
		proof.Reason = fmt.Sprintf("conversation row %d found, transcript growth ambiguous (%d files)", row.ID, len(grew))
	} else if proof.Reason == "" {
		proof.Reason = fmt.Sprintf("conversation row %d found, no transcript growth", row.ID)
	}
	return proof
}

func verifySpawn(cfg Config, prompt string, snap sessionSnapshot, baseline spawnBaseline) spawnProof {
	timeout := cfg.SpawnVerifyTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	interval := cfg.SpawnPollInterval
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	var last spawnProof
	for {
		last = checkSpawnOnce(cfg.CodegDBPath, cfg.TranscriptDir, baseline, prompt, snap)
		if last.Verified {
			return last
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			last.Verified = false
			if last.Reason == "" {
				last.Reason = "spawn proof timed out"
			}
			return last
		}
		sleep := interval
		if sleep > remaining {
			sleep = remaining
		}
		time.Sleep(sleep)
	}
}
