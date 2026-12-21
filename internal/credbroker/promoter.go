package credbroker

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// PromoterConfig is the broker-internal trusted promoter configuration. It is
// explicit opt-in: nil in Config means no /v1/promoter/* admin routes exist.
type PromoterConfig struct {
	Entry             string   `json:"entry"`
	CheckDB           string   `json:"check_db,omitempty"`
	CheckRegistryFile string   `json:"check_registry_file,omitempty"`
	PassMaxAgeSeconds int64    `json:"pass_max_age_seconds,omitempty"`
	RealPush          bool     `json:"real_push,omitempty"`
	RealPushRepos     []string `json:"real_push_repos,omitempty"`
	APIBase           string   `json:"api_base,omitempty"`
	AuditDB           string   `json:"audit_db,omitempty"`
}

const (
	DefaultPromoterPassMaxAgeSeconds = 6 * 60 * 60
	PromoterDrillRefPrefix           = "refs/heads/probe/ff-drill-"
	promoterPushTimeout              = 2 * time.Minute
)

func normalizePromoterConfig(cfg *PromoterConfig, stateDir string, entries map[string]Entry) error {
	cfg.Entry = strings.TrimSpace(cfg.Entry)
	if cfg.Entry == "" {
		return fmt.Errorf("cred-broker: promoter.entry is required")
	}
	entry, ok := entries[cfg.Entry]
	if !ok {
		return fmt.Errorf("cred-broker: promoter.entry %q does not exist", cfg.Entry)
	}
	if entry.KindOrDefault() != KindGit {
		return fmt.Errorf("cred-broker: promoter.entry %q must be a git entry", cfg.Entry)
	}
	if cfg.PassMaxAgeSeconds == 0 {
		cfg.PassMaxAgeSeconds = DefaultPromoterPassMaxAgeSeconds
	}
	if cfg.PassMaxAgeSeconds < 0 {
		return fmt.Errorf("cred-broker: promoter.pass_max_age_seconds must not be negative")
	}
	cfg.APIBase = strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if cfg.APIBase == "" {
		cfg.APIBase = "https://api.github.com"
	}
	u, err := url.Parse(cfg.APIBase)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("cred-broker: promoter.api_base must be an http(s) URL")
	}
	cfg.CheckDB = strings.TrimSpace(cfg.CheckDB)
	cfg.CheckRegistryFile = strings.TrimSpace(cfg.CheckRegistryFile)
	if cfg.CheckDB == "" && cfg.CheckRegistryFile == "" {
		return fmt.Errorf("cred-broker: promoter needs check_db or check_registry_file")
	}
	cfg.AuditDB = strings.TrimSpace(cfg.AuditDB)
	if cfg.AuditDB == "" {
		if strings.TrimSpace(stateDir) == "" {
			return fmt.Errorf("cred-broker: promoter.audit_db is required without a state_dir")
		}
		cfg.AuditDB = filepath.Join(stateDir, "promoter-audit.db")
	}
	seen := map[string]bool{}
	repos := make([]string, 0, len(cfg.RealPushRepos))
	for _, repo := range cfg.RealPushRepos {
		repo = strings.TrimSpace(repo)
		if repo == "" || !repoPattern.MatchString(repo) {
			return fmt.Errorf("cred-broker: promoter.real_push_repos entry %q must be owner/repo.git", repo)
		}
		if !seen[repo] {
			seen[repo] = true
			repos = append(repos, repo)
		}
	}
	cfg.RealPushRepos = repos
	if cfg.RealPush && len(cfg.RealPushRepos) == 0 {
		return fmt.Errorf("cred-broker: promoter.real_push requires a non-empty real_push_repos allowlist")
	}
	return nil
}

// Promoter is the trusted, admin-socket-only fast-forward promoter. It never
// accepts lane/capability inputs and never accepts a credential from a caller:
// it uses the broker's configured Entry exactly like GitRelay.
type Promoter struct {
	cfg     PromoterConfig
	server  *Server
	relay   *GitRelay
	entries map[string]Entry
	auditDB *sql.DB
	auditMu sync.Mutex
}

// NewPromoter validates config and opens the promoter audit database.
func NewPromoter(srv *Server, cfg PromoterConfig, stateDir string) (*Promoter, error) {
	if err := normalizePromoterConfig(&cfg, stateDir, srv.entries); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.AuditDB), 0o700); err != nil {
		return nil, fmt.Errorf("cred-broker: promoter audit dir: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(cfg.AuditDB) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("cred-broker: open promoter audit db: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS promoter_audit (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		ts TEXT NOT NULL,
		repo TEXT NOT NULL,
		old_sha TEXT NOT NULL DEFAULT '',
		new_sha TEXT NOT NULL DEFAULT '',
		check_row_ref TEXT NOT NULL DEFAULT '',
		mode TEXT NOT NULL,
		result TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("cred-broker: promoter audit schema: %w", err)
	}
	_ = os.Chmod(cfg.AuditDB, 0o600)
	return &Promoter{cfg: cfg, server: srv, relay: srv.Git, entries: srv.entries, auditDB: db}, nil
}

func (p *Promoter) Close() {
	if p != nil && p.auditDB != nil {
		_ = p.auditDB.Close()
	}
}

func (p *Promoter) now() time.Time {
	if p.server != nil && p.server.Store != nil {
		return p.server.Store.clock().UTC()
	}
	return time.Now().UTC()
}

type promoterAuditRow struct {
	TS          string `json:"ts"`
	Repo        string `json:"repo"`
	OldSHA      string `json:"old_sha"`
	NewSHA      string `json:"new_sha"`
	CheckRowRef string `json:"check_row_ref"`
	Mode        string `json:"mode"`
	Result      string `json:"result"`
	Reason      string `json:"reason,omitempty"`
}

func (p *Promoter) insertAudit(row promoterAuditRow) (int64, error) {
	if row.TS == "" {
		row.TS = p.now().Format(time.RFC3339Nano)
	}
	p.auditMu.Lock()
	defer p.auditMu.Unlock()
	res, err := p.auditDB.Exec(`INSERT INTO promoter_audit
		(ts, repo, old_sha, new_sha, check_row_ref, mode, result, reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		row.TS, row.Repo, row.OldSHA, row.NewSHA, row.CheckRowRef, row.Mode, row.Result, row.Reason)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (p *Promoter) updateAudit(id int64, result, reason string) error {
	p.auditMu.Lock()
	defer p.auditMu.Unlock()
	_, err := p.auditDB.Exec(`UPDATE promoter_audit SET result=?, reason=? WHERE id=?`, result, reason, id)
	return err
}

func (p *Promoter) queryAudit(repo string, limit int) ([]promoterAuditRow, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	q := `SELECT ts, repo, old_sha, new_sha, check_row_ref, mode, result, reason FROM promoter_audit`
	args := []any{}
	if strings.TrimSpace(repo) != "" {
		q += ` WHERE repo=?`
		args = append(args, strings.TrimSpace(repo))
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := p.auditDB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]promoterAuditRow, 0)
	for rows.Next() {
		var r promoterAuditRow
		if err := rows.Scan(&r.TS, &r.Repo, &r.OldSHA, &r.NewSHA, &r.CheckRowRef, &r.Mode, &r.Result, &r.Reason); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type promoteRequest struct {
	Repo      string `json:"repo"`
	TargetSHA string `json:"target_sha"`
	RealPush  bool   `json:"real_push"`
}

type promoteResponse struct {
	OK                 bool   `json:"ok"`
	Mode               string `json:"mode,omitempty"`
	Result             string `json:"result,omitempty"`
	Repo               string `json:"repo,omitempty"`
	OldSHA             string `json:"old_sha,omitempty"`
	NewSHA             string `json:"new_sha,omitempty"`
	CheckRowRef        string `json:"check_row_ref,omitempty"`
	WouldFastForwardTo string `json:"would_fast_forward_to,omitempty"`
	Pushed             bool   `json:"pushed"`
}

type promoterRefusal struct {
	Status  int
	Code    string
	Message string
}

func promoterRefuse(status int, code, msg string) *promoterRefusal {
	return &promoterRefusal{Status: status, Code: code, Message: msg}
}

func fullPromoterSHA(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 40 {
		return "", false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return s, true
}

func (p *Promoter) allowlistedRealPush(repo string) bool {
	for _, r := range p.cfg.RealPushRepos {
		if r == repo {
			return true
		}
	}
	return false
}

// Promote executes one fast-forward promotion. Inputs are the admin request and
// the check ledger only; there is no lane/capability parameter.
func (p *Promoter) Promote(ctx context.Context, req promoteRequest) (promoteResponse, *promoterRefusal) {
	repo := strings.TrimSpace(req.Repo)
	target, ok := fullPromoterSHA(req.TargetSHA)
	mode := "shadow"
	if req.RealPush {
		mode = "real"
	}
	resp := promoteResponse{OK: true, Mode: mode, Repo: repo, NewSHA: target}
	var oldMain, checkRef string
	refuse := func(status int, code, msg string) (promoteResponse, *promoterRefusal) {
		row := promoterAuditRow{Repo: repo, OldSHA: oldMain, NewSHA: target, CheckRowRef: checkRef, Mode: mode, Result: "refused", Reason: code + ": " + msg}
		_, _ = p.insertAudit(row)
		_ = p.server.Audit.Write(Event{
			Actor: "promoter", Event: "promote", Op: "promote", Repo: repo, Ref: "refs/heads/main",
			Decision: "deny", Result: "denied", Code: code,
			Detail: fmt.Sprintf("%s old=%s new=%s check=%s", msg, oldMain, target, checkRef),
		})
		return promoteResponse{OK: false, Mode: mode, Repo: repo}, promoterRefuse(status, code, msg)
	}
	if !repoPattern.MatchString(repo) {
		return refuse(http.StatusBadRequest, "bad-request", "repo must be owner/repo.git")
	}
	if !ok {
		return refuse(http.StatusBadRequest, "bad-request", "target_sha must be a full 40-hex commit SHA")
	}
	if req.RealPush {
		if !p.cfg.RealPush {
			return refuse(http.StatusForbidden, "real-push-disabled", "explicit real_push switch is off (shadow mode)")
		}
		if !p.allowlistedRealPush(repo) {
			return refuse(http.StatusForbidden, "repo-not-allowlisted", "repo is not in promoter.real_push_repos")
		}
	}
	entry, exists := p.entries[p.cfg.Entry]
	if !exists || entry.KindOrDefault() != KindGit {
		return refuse(http.StatusInternalServerError, "config-error", "promoter entry missing or not git")
	}
	secret, err := entry.Secret()
	if err != nil {
		return refuse(http.StatusBadGateway, "upstream-error", "upstream credential unavailable")
	}
	p.server.Audit.AddSecret(secret)
	env := promoterGitEnv(entry, secret)
	repoURL := strings.TrimSuffix(entry.Upstream, "/") + "/" + repo

	tmp, err := os.MkdirTemp("", "cred-broker-promoter-*")
	if err != nil {
		return refuse(http.StatusInternalServerError, "promoter-error", "cannot create temp mirror")
	}
	defer os.RemoveAll(tmp)
	if _, err := p.relay.runGitTimeout(ctx, 0, tmp, env, nil, "init", "--bare", "-q"); err != nil {
		return refuse(http.StatusBadGateway, "upstream-error", "cannot initialize temp mirror")
	}
	oldMain, err = p.relay.remoteTip(ctx, tmp, env, repoURL, "refs/heads/main")
	if err != nil {
		return refuse(http.StatusBadGateway, "upstream-error", "cannot read upstream main")
	}
	if oldMain == "" {
		return refuse(http.StatusConflict, "main-missing", "upstream main ref is missing")
	}
	resp.OldSHA = oldMain
	betaHead, err := p.relay.remoteTip(ctx, tmp, env, repoURL, "refs/heads/beta")
	if err != nil {
		return refuse(http.StatusBadGateway, "upstream-error", "cannot read upstream beta")
	}
	if betaHead == "" {
		return refuse(http.StatusConflict, "beta-missing", "upstream beta ref is missing")
	}
	// Fetch the three commits (and commit-only history) needed for ancestry.
	if !p.relay.fetchSingleRefAt(ctx, tmp, tmp, env, repoURL, "refs/heads/main", oldMain, "refs/promoter/main", commitOnlyFetchVariants()) {
		return refuse(http.StatusBadGateway, "upstream-error", "cannot fetch main for ancestry")
	}
	if !p.relay.fetchSingleRefAt(ctx, tmp, tmp, env, repoURL, "refs/heads/beta", betaHead, "refs/promoter/beta", commitOnlyFetchVariants()) {
		return refuse(http.StatusBadGateway, "upstream-error", "cannot fetch beta for ancestry")
	}
	if !p.relay.objectPresent(ctx, tmp, target) {
		p.relay.fetchOIDs(ctx, tmp, tmp, env, repoURL, []string{target})
	}
	if !p.relay.objectPresent(ctx, tmp, target) {
		return refuse(http.StatusConflict, "target-unknown", "target_sha is not present in upstream")
	}
	if !strings.EqualFold(target, betaHead) {
		okAnc, err := p.proveAncestor(ctx, tmp, env, repoURL, target, betaHead)
		if err != nil || !okAnc {
			return refuse(http.StatusConflict, "not-ancestor-of-beta", "target_sha is not beta head or an ancestor of beta")
		}
	}
	idempotent := strings.EqualFold(oldMain, target)
	if !idempotent {
		okAnc, err := p.proveAncestor(ctx, tmp, env, repoURL, oldMain, target)
		if err != nil || !okAnc {
			return refuse(http.StatusConflict, "non-fast-forward", "main is not an ancestor of target_sha")
		}
	}
	checkRef, refusal := p.lookupPassRow(ctx, repo, target)
	if refusal != nil {
		return refuse(refusal.Status, refusal.Code, refusal.Message)
	}
	resp.CheckRowRef = checkRef
	if idempotent {
		row := promoterAuditRow{Repo: repo, OldSHA: oldMain, NewSHA: target, CheckRowRef: checkRef, Mode: mode, Result: "idempotent"}
		if _, err := p.insertAudit(row); err != nil {
			return refuse(http.StatusInternalServerError, "audit-unavailable", "cannot write promoter audit")
		}
		_ = p.server.Audit.Write(Event{
			Actor: "promoter", Event: "promote", Op: "promote", Repo: repo, Ref: "refs/heads/main",
			Decision: "allow", Result: "idempotent",
			Detail: fmt.Sprintf("already at target %s check=%s", target, checkRef),
		})
		resp.Result = "idempotent"
		resp.Pushed = false
		return resp, nil
	}
	if req.RealPush {
		rowID, err := p.insertAudit(promoterAuditRow{
			Repo: repo, OldSHA: oldMain, NewSHA: target, CheckRowRef: checkRef,
			Mode: mode, Result: "pushing",
		})
		if err != nil {
			return promoteResponse{OK: false, Mode: mode, Repo: repo}, promoterRefuse(http.StatusInternalServerError, "audit-unavailable", "cannot write promoter audit")
		}
		if err := p.pushFastForward(ctx, tmp, env, repoURL, target, "refs/heads/main"); err != nil {
			_ = p.updateAudit(rowID, "push-failed", "upstream rejected fast-forward push")
			_ = p.server.Audit.Write(Event{
				Actor: "promoter", Event: "promote", Op: "promote", Repo: repo, Ref: "refs/heads/main",
				Decision: "deny", Result: "push-failed",
				Detail: fmt.Sprintf("old=%s new=%s check=%s", oldMain, target, checkRef),
			})
			return promoteResponse{OK: false, Mode: mode, Repo: repo}, promoterRefuse(http.StatusBadGateway, "upstream-error", "upstream rejected fast-forward push")
		}
		gotMain, err := p.relay.remoteTip(ctx, tmp, env, repoURL, "refs/heads/main")
		if err != nil || !strings.EqualFold(gotMain, target) {
			_ = p.updateAudit(rowID, "push-failed", "remote main does not match target after push")
			return promoteResponse{OK: false, Mode: mode, Repo: repo}, promoterRefuse(http.StatusBadGateway, "upstream-error", "remote main does not match target after push")
		}
		if err := p.updateAudit(rowID, "fast-forwarded", ""); err != nil {
			return promoteResponse{OK: false, Mode: mode, Repo: repo}, promoterRefuse(http.StatusInternalServerError, "audit-unavailable", "cannot finalize promoter audit")
		}
		_ = p.server.Audit.Write(Event{
			Actor: "promoter", Event: "promote", Op: "promote", Repo: repo, Ref: "refs/heads/main",
			Decision: "allow", Result: "fast-forwarded",
			Detail: fmt.Sprintf("real push fast-forwarded main from %s to %s check=%s", oldMain, target, checkRef),
		})
		resp.Result = "fast-forwarded"
		resp.Pushed = true
		return resp, nil
	}
	if _, err := p.insertAudit(promoterAuditRow{
		Repo: repo, OldSHA: oldMain, NewSHA: target, CheckRowRef: checkRef,
		Mode: mode, Result: "would-fast-forward",
	}); err != nil {
		return promoteResponse{OK: false, Mode: mode, Repo: repo}, promoterRefuse(http.StatusInternalServerError, "audit-unavailable", "cannot write promoter audit")
	}
	_ = p.server.Audit.Write(Event{
		Actor: "promoter", Event: "promote", Op: "promote", Repo: repo, Ref: "refs/heads/main",
		Decision: "allow", Result: "shadow",
		Detail: fmt.Sprintf("shadow would fast-forward to %s from %s check=%s", target, oldMain, checkRef),
	})
	resp.Result = "would-fast-forward"
	resp.WouldFastForwardTo = target
	resp.Pushed = false
	return resp, nil
}

func promoterGitEnv(entry Entry, secret string) []string {
	user := entry.Username
	if user == "" {
		user = "x-access-token"
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))
	return append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	)
}

func (p *Promoter) proveAncestor(ctx context.Context, tmp string, env []string, repoURL, ancestor, descendant string) (bool, error) {
	for attempt := 0; attempt < 6; attempt++ {
		outcome, missing := p.relay.walkIsAncestor(ctx, tmp, ancestor, descendant)
		switch outcome {
		case walkProven:
			return true, nil
		case walkDisproven:
			return false, nil
		}
		if len(missing) == 0 || attempt == 5 {
			return false, fmt.Errorf("ancestry inconclusive")
		}
		if !p.relay.fetchOIDs(ctx, tmp, tmp, env, repoURL, missing) {
			return false, fmt.Errorf("ancestry fetch failed")
		}
	}
	return false, fmt.Errorf("ancestry inconclusive")
}

func (p *Promoter) pushFastForward(ctx context.Context, tmp string, env []string, repoURL, target, remoteRef string) error {
	if _, err := p.relay.runGitTimeout(ctx, 0, tmp, nil, nil, "update-ref", "refs/promoter/target", target); err != nil {
		return err
	}
	if p.relay.gitBin == "" {
		return fmt.Errorf("git binary unavailable")
	}
	_, err := p.relay.runGitTimeout(ctx, promoterPushTimeout, tmp, env, nil,
		"push", "--porcelain", repoURL, "refs/promoter/target:"+remoteRef)
	return err
}

// checkPassRow is the verified PASS ledger row used by a promotion.
type checkPassRow struct {
	RunID        string
	Repo         string
	Head         string
	Conclusion   string
	StartedAtMS  int64
	FinishedAtMS int64
	Source       string
}

func repoCandidates(repo string) []string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	out := []string{repo}
	trim := strings.TrimSuffix(repo, ".git")
	if trim != repo {
		out = append(out, trim)
	}
	if i := strings.LastIndex(trim, "/"); i >= 0 && i+1 < len(trim) {
		out = append(out, trim[i+1:])
	}
	seen := map[string]bool{}
	filtered := out[:0]
	for _, v := range out {
		if v != "" && !seen[v] {
			seen[v] = true
			filtered = append(filtered, v)
		}
	}
	return filtered
}

func (p *Promoter) lookupPassRow(ctx context.Context, repo, head string) (string, *promoterRefusal) {
	nowMS := p.now().UnixMilli()
	maxAgeMS := p.cfg.PassMaxAgeSeconds * 1000
	if p.cfg.CheckDB != "" {
		if _, err := os.Stat(p.cfg.CheckDB); err == nil {
			row, found, dbErr := p.lookupDBPassRow(ctx, repo, head)
			if dbErr == nil {
				if !found {
					return "", promoterRefuse(http.StatusConflict, "untested-sha", "no PASS check row for target_sha")
				}
				return p.validatePassRow(row, nowMS, maxAgeMS, "check_runs:")
			}
			if !strings.Contains(strings.ToLower(dbErr.Error()), "no such table") {
				return "", promoterRefuse(http.StatusServiceUnavailable, "check-source-unavailable", "check database unavailable")
			}
		}
	}
	if p.cfg.CheckRegistryFile == "" {
		if _, err := os.Stat(p.cfg.CheckDB); err != nil {
			return "", promoterRefuse(http.StatusServiceUnavailable, "check-source-unavailable", "check database unavailable and no registry fallback configured")
		}
		return "", promoterRefuse(http.StatusServiceUnavailable, "check-source-unavailable", "check_runs table unavailable and no registry fallback configured")
	}
	row, found, err := p.lookupRegistryPassRow(repo, head)
	if err != nil {
		return "", promoterRefuse(http.StatusServiceUnavailable, "check-source-unavailable", "check registry unreadable")
	}
	if !found {
		return "", promoterRefuse(http.StatusConflict, "untested-sha", "no PASS check row for target_sha")
	}
	return p.validatePassRow(row, nowMS, maxAgeMS, "registry:")
}

func (p *Promoter) validatePassRow(row checkPassRow, nowMS, maxAgeMS int64, refPrefix string) (string, *promoterRefusal) {
	ref := refPrefix + row.RunID
	if !strings.EqualFold(row.Conclusion, "PASS") {
		return "", promoterRefuse(http.StatusConflict, "not-pass", "latest check row is not PASS")
	}
	// Expiry source: check_runs.finished_at_ms (the time the PASS run finished)
	// plus promoter.pass_max_age_seconds.
	if row.FinishedAtMS <= 0 || nowMS-row.FinishedAtMS > maxAgeMS {
		return "", promoterRefuse(http.StatusConflict, "expired-pass", "latest PASS row is older than pass_max_age_seconds")
	}
	return ref, nil
}

func (p *Promoter) lookupDBPassRow(ctx context.Context, repo, head string) (checkPassRow, bool, error) {
	dsn := "file:" + filepath.ToSlash(p.cfg.CheckDB) + "?mode=ro&_pragma=busy_timeout(2000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return checkPassRow{}, false, err
	}
	defer db.Close()
	cands := repoCandidates(repo)
	placeholders := make([]string, len(cands))
	args := []any{strings.ToLower(head)}
	for i, c := range cands {
		placeholders[i] = "?"
		args = append(args, c)
	}
	q := `SELECT run_id, repo, head_sha, conclusion, started_at_ms, finished_at_ms
		FROM check_runs
		WHERE lower(head_sha)=? AND lower(repo) IN (` + strings.Join(placeholders, ",") + `)
		ORDER BY started_at_ms DESC, finished_at_ms DESC, run_id DESC LIMIT 1`
	row := db.QueryRowContext(ctx, q, args...)
	var out checkPassRow
	err = row.Scan(&out.RunID, &out.Repo, &out.Head, &out.Conclusion, &out.StartedAtMS, &out.FinishedAtMS)
	if err == sql.ErrNoRows {
		return checkPassRow{}, false, nil
	}
	if err != nil {
		return checkPassRow{}, false, err
	}
	out.Source = "check_runs"
	if strings.EqualFold(out.Conclusion, "PASS") {
		var bad int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM check_cases WHERE run_id=? AND conclusion IN ('FAIL','UNKNOWN')`, out.RunID).Scan(&bad)
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return checkPassRow{}, false, err
		}
		if bad > 0 {
			out.Conclusion = "FAIL"
		}
	}
	return out, true, nil
}

type registryRun struct {
	RunID        string `json:"run_id"`
	Repo         string `json:"repo"`
	HeadSHA      string `json:"head_sha"`
	Head         string `json:"head"`
	Suite        string `json:"suite"`
	StartedAtMS  int64  `json:"started_at_ms"`
	FinishedAtMS int64  `json:"finished_at_ms"`
	Conclusion   string `json:"conclusion"`
	SourceRef    string `json:"source_ref"`
}

func (p *Promoter) lookupRegistryPassRow(repo, head string) (checkPassRow, bool, error) {
	f, err := os.Open(p.cfg.CheckRegistryFile)
	if err != nil {
		if os.IsNotExist(err) {
			return checkPassRow{}, false, nil
		}
		return checkPassRow{}, false, err
	}
	defer f.Close()
	cands := map[string]bool{}
	for _, c := range repoCandidates(repo) {
		cands[c] = true
	}
	var best checkPassRow
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r registryRun
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return checkPassRow{}, false, err
		}
		h := r.HeadSHA
		if h == "" {
			h = r.Head
		}
		if !strings.EqualFold(h, head) || !cands[strings.ToLower(strings.TrimSpace(r.Repo))] {
			continue
		}
		cand := checkPassRow{
			RunID: r.RunID, Repo: r.Repo, Head: h, Conclusion: r.Conclusion,
			StartedAtMS: r.StartedAtMS, FinishedAtMS: r.FinishedAtMS, Source: "registry",
		}
		if !found || cand.StartedAtMS > best.StartedAtMS || (cand.StartedAtMS == best.StartedAtMS && cand.FinishedAtMS > best.FinishedAtMS) {
			best = cand
			found = true
		}
	}
	if err := sc.Err(); err != nil {
		return checkPassRow{}, false, err
	}
	return best, found, nil
}

// ---- Admin handlers -------------------------------------------------------

func promoterAuthGuard(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.Header.Get("X-Capability")) != "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok": false, "code": "lane-capability-not-accepted",
			"error": "promoter accepts admin-socket requests only, never lane capability tokens",
		})
		return false
	}
	return true
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing json")
	}
	return nil
}

func (s *Server) handlePromoterPromote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !promoterAuthGuard(w, r) {
		return
	}
	var req promoteRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "bad-request", "error": "invalid promoter request (unknown fields such as lane/capability are refused)"})
		return
	}
	resp, refusal := s.Promoter.Promote(r.Context(), req)
	if refusal != nil {
		writeJSON(w, refusal.Status, map[string]any{"ok": false, "code": refusal.Code, "error": refusal.Message})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePromoterProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
		return
	}
	if !promoterAuthGuard(w, r) {
		return
	}
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if r.Method == http.MethodPost {
		var req struct {
			Repo string `json:"repo"`
		}
		if err := decodeStrictJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "bad-request", "error": "invalid probe request"})
			return
		}
		repo = strings.TrimSpace(req.Repo)
	}
	if !repoPattern.MatchString(repo) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "bad-request", "error": "repo must be owner/repo.git"})
		return
	}
	out, status, code, msg := s.Promoter.Probe(r.Context(), repo)
	if code != "" {
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": msg})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type probeResponse struct {
	OK                  bool              `json:"ok"`
	ReadOnly            bool              `json:"read_only"`
	Repo                string            `json:"repo"`
	TS                  string            `json:"ts"`
	MainBranchProtected string            `json:"main_branch_protected"` // yes|no|unknown
	MainBranchNote      string            `json:"main_branch_note,omitempty"`
	PATKind             string            `json:"pat_kind"` // classic|fine_grained|unknown
	PATPermissions      map[string]string `json:"pat_permissions"`
	FFDrillGuard        map[string]any    `json:"ff_drill_guard"`
}

func classifyPromoterPAT(secret string) string {
	s := strings.TrimSpace(secret)
	switch {
	case strings.HasPrefix(s, "github_pat_"):
		return "fine_grained"
	case strings.HasPrefix(s, "ghp_"), strings.HasPrefix(s, "gho_"), strings.HasPrefix(s, "ghu_"), strings.HasPrefix(s, "ghs_"), strings.HasPrefix(s, "ghr_"):
		return "classic"
	default:
		return "unknown"
	}
}

func patPermissionShape(kind string, scopesHeader string) map[string]string {
	out := map[string]string{"contents_write": "unknown", "pull_requests_write": "unknown"}
	if kind != "classic" || strings.TrimSpace(scopesHeader) == "" {
		if kind == "classic" && strings.TrimSpace(scopesHeader) == "" {
			out["note"] = "classic PAT scopes header absent; write permissions unknown"
		}
		if kind == "fine_grained" {
			out["note"] = "fine-grained token permissions are not exposed by read-only GitHub API"
		}
		return out
	}
	hasRepo := false
	for _, part := range strings.Split(scopesHeader, ",") {
		scope := strings.ToLower(strings.TrimSpace(part))
		if scope == "repo" || scope == "public_repo" {
			hasRepo = true
		}
	}
	if hasRepo {
		out["contents_write"] = "granted"
		out["pull_requests_write"] = "granted"
	} else {
		out["contents_write"] = "denied"
		out["pull_requests_write"] = "denied"
	}
	return out
}

func (p *Promoter) Probe(ctx context.Context, repo string) (probeResponse, int, string, string) {
	out := probeResponse{
		OK: true, ReadOnly: true, Repo: repo, TS: p.now().Format(time.RFC3339Nano),
		MainBranchProtected: "unknown", PATKind: "unknown",
		PATPermissions: map[string]string{"contents_write": "unknown", "pull_requests_write": "unknown"},
	}
	out.FFDrillGuard = map[string]any{
		"drill_ref_prefix": PromoterDrillRefPrefix,
		"main_rejected":    validatePromoterDrillRef("refs/heads/main") != nil,
		"beta_rejected":    validatePromoterDrillRef("refs/heads/beta") != nil,
	}
	entry, ok := p.entries[p.cfg.Entry]
	if !ok || entry.KindOrDefault() != KindGit {
		return out, http.StatusInternalServerError, "config-error", "promoter entry missing or not git"
	}
	secret, err := entry.Secret()
	if err != nil {
		return out, http.StatusBadGateway, "upstream-error", "upstream credential unavailable"
	}
	p.server.Audit.AddSecret(secret)
	out.PATKind = classifyPromoterPAT(secret)
	base := strings.TrimSuffix(repo, ".git")
	parts := strings.SplitN(base, "/", 2)
	if len(parts) != 2 {
		return out, http.StatusBadRequest, "bad-request", "repo must be owner/repo.git"
	}
	apiURL := p.cfg.APIBase + "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil}}
	doGet := func(rawURL string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "cred-broker-promoter-probe")
		return client.Do(req)
	}
	scopesHeader := ""
	resp, err := doGet(apiURL + "/branches/main")
	if err != nil {
		out.MainBranchNote = "github branch lookup failed"
	} else {
		if h := resp.Header.Get("X-OAuth-Scopes"); h != "" {
			scopesHeader = h
		}
		switch resp.StatusCode {
		case http.StatusOK:
			var br struct {
				Protected bool `json:"protected"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&br)
			if br.Protected {
				out.MainBranchProtected = "yes"
			} else {
				out.MainBranchProtected = "no"
			}
		default:
			out.MainBranchProtected = "unknown"
			out.MainBranchNote = fmt.Sprintf("github branch API returned status %d", resp.StatusCode)
		}
		_ = resp.Body.Close()
	}
	resp2, err := doGet(apiURL)
	if err == nil {
		if scopesHeader == "" {
			scopesHeader = resp2.Header.Get("X-OAuth-Scopes")
		}
		_ = resp2.Body.Close()
	}
	out.PATPermissions = patPermissionShape(out.PATKind, scopesHeader)
	return out, 0, "", ""
}

func validatePromoterDrillRef(ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return fmt.Errorf("drill ref is required")
	}
	if protectedPush(ref) || protectedDelete(ref) {
		return fmt.Errorf("drill ref is protected and refused")
	}
	if !strings.HasPrefix(ref, PromoterDrillRefPrefix) || len(ref) == len(PromoterDrillRefPrefix) {
		return fmt.Errorf("drill ref must start with %s", PromoterDrillRefPrefix)
	}
	if strings.ContainsAny(ref, " ~^:?*[\\") || strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") {
		return fmt.Errorf("drill ref is not a valid safe branch name")
	}
	return nil
}

type promoterDrillRequest struct {
	Repo      string `json:"repo"`
	DrillRef  string `json:"drill_ref"`
	TargetSHA string `json:"target_sha"`
}

func (s *Server) handlePromoterDrill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !promoterAuthGuard(w, r) {
		return
	}
	var req promoterDrillRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "bad-request", "error": "invalid drill request"})
		return
	}
	repo := strings.TrimSpace(req.Repo)
	drillRef := strings.TrimSpace(req.DrillRef)
	target, ok := fullPromoterSHA(req.TargetSHA)
	if !repoPattern.MatchString(repo) || !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "bad-request", "error": "repo and full target_sha are required"})
		return
	}
	if err := validatePromoterDrillRef(drillRef); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "drill-ref-denied", "error": err.Error()})
		return
	}
	out, status, code, msg := s.Promoter.DrillUpdateRef(r.Context(), repo, drillRef, target)
	if code != "" {
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": msg})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (p *Promoter) DrillUpdateRef(ctx context.Context, repo, drillRef, target string) (map[string]any, int, string, string) {
	if err := validatePromoterDrillRef(drillRef); err != nil {
		return nil, http.StatusForbidden, "drill-ref-denied", err.Error()
	}
	entry, ok := p.entries[p.cfg.Entry]
	if !ok || entry.KindOrDefault() != KindGit {
		return nil, http.StatusInternalServerError, "config-error", "promoter entry missing or not git"
	}
	secret, err := entry.Secret()
	if err != nil {
		return nil, http.StatusBadGateway, "upstream-error", "upstream credential unavailable"
	}
	p.server.Audit.AddSecret(secret)
	env := promoterGitEnv(entry, secret)
	repoURL := strings.TrimSuffix(entry.Upstream, "/") + "/" + repo
	tmp, err := os.MkdirTemp("", "cred-broker-promoter-drill-*")
	if err != nil {
		return nil, http.StatusInternalServerError, "promoter-error", "cannot create temp mirror"
	}
	defer os.RemoveAll(tmp)
	if _, err := p.relay.runGitTimeout(ctx, 0, tmp, env, nil, "init", "--bare", "-q"); err != nil {
		return nil, http.StatusBadGateway, "upstream-error", "cannot initialize temp mirror"
	}
	p.relay.fetchOIDs(ctx, tmp, tmp, env, repoURL, []string{target})
	if !p.relay.objectPresent(ctx, tmp, target) {
		return nil, http.StatusConflict, "target-unknown", "target_sha is not present in upstream"
	}
	oldTip, err := p.relay.remoteTip(ctx, tmp, env, repoURL, drillRef)
	if err != nil {
		return nil, http.StatusBadGateway, "upstream-error", "cannot read drill ref"
	}
	if err := p.pushFastForward(ctx, tmp, env, repoURL, target, drillRef); err != nil {
		return nil, http.StatusConflict, "non-fast-forward", "drill ref update refused by upstream"
	}
	got, err := p.relay.remoteTip(ctx, tmp, env, repoURL, drillRef)
	if err != nil || !strings.EqualFold(got, target) {
		return nil, http.StatusBadGateway, "upstream-error", "drill ref does not match target after push"
	}
	_ = p.server.Audit.Write(Event{
		Actor: "promoter", Event: "promote.drill", Op: "promote-drill", Repo: repo, Ref: drillRef,
		Decision: "allow", Result: "drill-updated",
		Detail: fmt.Sprintf("drill update-ref old=%s new=%s (main/beta never targeted)", oldTip, target),
	})
	return map[string]any{
		"ok": true, "mode": "drill", "result": "drill-updated", "repo": repo,
		"drill_ref": drillRef, "old_sha": oldTip, "target_sha": target,
		"pushed": true, "read_only": false,
	}, 0, "", ""
}

func (s *Server) handlePromoterAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !promoterAuthGuard(w, r) {
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err == nil {
			limit = n
		}
	}
	rows, err := s.Promoter.queryAudit(r.URL.Query().Get("repo"), limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "audit-unavailable", "error": "cannot read promoter audit"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rows": rows, "count": len(rows)})
}
