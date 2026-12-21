package dynconc

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// collectDemand aggregates every ready-depth candidate, then picks the
// authoritative one. During the shadow transition the queue wins as soon as it
// really runs; legacy plan/ledger/keeper/lane sources stay for reconciliation.
func (c *Collector) collectDemand(ctx context.Context) DemandMetrics {
	pol := c.policy()
	nowMS := c.nowMS()
	out := DemandMetrics{Status: StatusUnknown, Source: SourceUnknown, Transition: "no_source"}
	var sources []DemandSource

	if src, ok := c.readDBQueue(ctx, "queue", nowMS, pol); ok {
		sources = append(sources, src)
	} else if src, ok := c.readLaneQueueFile(ctx, nowMS, pol); ok {
		sources = append(sources, src)
	} else {
		sources = append(sources, DemandSource{Name: "queue", Detail: "no queue source"})
	}
	if c.PlanPath != "" {
		sources = append(sources, readItemFile(c.PlanPath, SourcePlan, nowMS, pol))
	}
	if c.LedgerPath != "" {
		sources = append(sources, readLedgerFile(c.LedgerPath, nowMS, pol))
	}
	if c.KeeperReadyPath != "" {
		sources = append(sources, readItemFile(c.KeeperReadyPath, SourceKeeper, nowMS, pol))
	}
	if src, ok := c.readLaneRows(ctx, nowMS, pol); ok {
		sources = append(sources, src)
	}

	for _, s := range sources {
		if !s.Available {
			out.MissingSources = append(out.MissingSources, s.Name)
		}
	}
	out.Sources = sources

	chosen, transition, ok := selectDemandSource(sources, pol)
	out.Transition = transition
	if !ok {
		out.Status = StatusUnknown
		return out
	}
	out.Source = chosen.Name
	out.Ready = ptrInt(chosen.Ready)
	out.P0 = ptrInt(chosen.P0)
	out.PriorityMax = ptrInt(chosen.PriorityMax)
	out.WeightedReady = ptrFloat(chosen.WeightedReady)
	if chosen.HeadWaitS != nil {
		out.HeadWaitS = chosen.HeadWaitS
	}
	if chosen.P95WaitS != nil {
		out.P95WaitS = chosen.P95WaitS
	}
	out.ObservedAtMS = chosen.ObservedAtMS
	out.Known = chosen.Fresh
	out.Status = StatusOK
	if !chosen.Fresh {
		// Numbers are kept for reconciliation, but stale demand is UNKNOWN:
		// it must not raise concurrency nor justify a baseline restore.
		out.Status = StatusStale
	}
	out.WeightSources = chosen.WeightSources
	return out
}

// selectDemandSource applies the queue-truth transition:
//   - on:   queue only (missing queue = UNKNOWN)
//   - off:  first available legacy source
//   - auto: queue if it has rows or is fresh, else first available legacy
func selectDemandSource(sources []DemandSource, pol Policy) (DemandSource, string, bool) {
	var queue *DemandSource
	for i := range sources {
		if sources[i].Name == "queue" {
			queue = &sources[i]
			break
		}
	}
	legacy := func() (DemandSource, bool) {
		for _, s := range sources {
			if s.Name == "queue" || !s.Available || !s.Fresh {
				continue
			}
			return s, true
		}
		for _, s := range sources {
			if s.Name == "queue" || !s.Available {
				continue
			}
			return s, true
		}
		return DemandSource{}, false
	}
	switch pol.QueueTruth {
	case "on":
		if queue != nil && queue.Available {
			queue.Authoritative = true
			return *queue, "queue_explicit", true
		}
		return DemandSource{}, "queue_missing", false
	case "off":
		if s, ok := legacy(); ok {
			s.Authoritative = true
			return s, "legacy_explicit_" + s.Name, true
		}
		return DemandSource{}, "legacy_missing", false
	default:
		if queue != nil && queue.Available && (queue.Ready > 0 || queue.Fresh) {
			queue.Authoritative = true
			return *queue, "queue_truth", true
		}
		if s, ok := legacy(); ok {
			s.Authoritative = true
			return s, "fallback_" + s.Name, true
		}
		return DemandSource{}, "no_source", false
	}
}

// readDBQueue reads the unified lane_queue table. An empty DB is Available but
// neither Fresh nor authoritative: its max(updated_at) is absent.
func (c *Collector) readDBQueue(ctx context.Context, name string, nowMS int64, pol Policy) (DemandSource, bool) {
	db := c.sqlDB()
	if !c.tableExists(ctx, db, "lane_queue") {
		return DemandSource{Name: name}, false
	}
	return c.readQueueRows(ctx, db, name, `SELECT state,priority,enqueued_at,updated_at,payload_json,task_class
		FROM lane_queue`, false, nowMS, pol)
}

func (c *Collector) readLaneQueueFile(ctx context.Context, nowMS int64, pol Policy) (DemandSource, bool) {
	path := c.LaneQueuePath
	if path == "" {
		return DemandSource{Name: "queue"}, false
	}
	if _, err := os.Stat(path); err != nil {
		return DemandSource{Name: "queue", Detail: "lane-queue db missing"}, false
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(2000)")
	dsn := "file:" + filepath.ToSlash(path) + "?" + q.Encode()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return DemandSource{Name: "queue", Detail: "open: " + err.Error()}, false
	}
	defer db.Close()
	if !c.tableExists(ctx, db, "tickets") {
		return DemandSource{Name: "queue", Detail: "tickets table missing"}, false
	}
	// An empty queue DB stays not-fresh even if the file was just touched:
	// empty is not demand=0 during the shadow transition.
	src, _ := c.readQueueRows(ctx, db, "queue", `SELECT state,priority,enqueued_at_ms,updated_at_ms,payload_json,task_class
		FROM tickets`, true, nowMS, pol)
	return src, true
}

// readQueueRows is shared by the unified and legacy queue tables. payload is
// optional (legacy schema has no payload_json): pass "" to skip it.
func (c *Collector) readQueueRows(ctx context.Context, db *sql.DB, name, query string, legacy bool, nowMS int64, pol Policy) (DemandSource, bool) {
	src := DemandSource{Name: name, Available: true}
	query = strings.Replace(query, ",payload_json,task_class", queueOptionalColumns(ctx, db, legacy), 1)
	rows, err := queryRowMaps(ctx, db, query)
	if err != nil {
		src.Detail = "query: " + err.Error()
		return src, true
	}
	var observed int64
	var waits []float64
	for _, r := range rows {
		if v, ok := r.int64("updated_at_ms", "updated_at"); ok {
			observed = maxInt64(observed, v)
		}
		state := strings.ToLower(r.str("state"))
		if state != "queued" {
			continue
		}
		src.Ready++
		prio := 0
		if v, ok := r.int64("priority"); ok {
			prio = int(v)
		}
		if prio > src.PriorityMax {
			src.PriorityMax = prio
		}
		if prio >= pol.P0Priority {
			src.P0++
		}
		item := parseJSONMap(r.str("payload_json"))
		w, ws := inferWeight(item, r.str("task_class"))
		src.WeightedReady += w
		if src.WeightSources == nil {
			src.WeightSources = map[string]int{}
		}
		src.WeightSources[ws]++
		if at, ok := r.int64("enqueued_at_ms", "enqueued_at"); ok && at > 0 {
			waits = append(waits, float64(nowMS-at)/1000)
		}
	}
	fillWaits(&src, waits)
	src.ObservedAtMS = observed
	f := freshness(SourceQueue, observed, nowMS, pol.QueueFreshS)
	src.AgeS = f.AgeS
	src.Fresh = f.Fresh
	if src.Ready == 0 && observed == 0 {
		src.Detail = "empty queue db (not demand=0)"
	}
	return src, true
}

func queueOptionalColumns(ctx context.Context, db *sql.DB, legacy bool) string {
	// Keep the SELECT shape valid across lane_queue versions.
	hasPayload := false
	hasClass := false
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+quoteIdent(map[bool]string{true: "tickets", false: "lane_queue"}[legacy])+`)`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var cid int
			var n, typ string
			var nn, pk int
			var d any
			if rows.Scan(&cid, &n, &typ, &nn, &d, &pk) == nil {
				if n == "payload_json" {
					hasPayload = true
				}
				if n == "task_class" {
					hasClass = true
				}
			}
		}
	}
	var parts []string
	if hasPayload {
		parts = append(parts, "payload_json")
	} else {
		parts = append(parts, "'' AS payload_json")
	}
	if hasClass {
		parts = append(parts, "task_class")
	} else {
		parts = append(parts, "'' AS task_class")
	}
	return "," + strings.Join(parts, ",")
}

// readLaneRows treats the unified lanes table as a legacy ready source.
func (c *Collector) readLaneRows(ctx context.Context, nowMS int64, pol Policy) (DemandSource, bool) {
	db := c.sqlDB()
	if !c.tableExists(ctx, db, "lanes") {
		return DemandSource{Name: SourceLanes}, false
	}
	cols := "lane_id,state,queued_at,updated_at,metadata_json,task_class"
	if c.columnExists(ctx, db, "lanes", "priority") {
		cols += ",priority"
	}
	rows, err := queryRowMaps(ctx, db, `SELECT `+cols+` FROM lanes WHERE state='queued'`)
	src := DemandSource{Name: SourceLanes, Available: true}
	if err != nil {
		src.Detail = "query: " + err.Error()
		return src, true
	}
	var observed int64
	var waits []float64
	for _, r := range rows {
		if v, ok := r.int64("updated_at"); ok {
			observed = maxInt64(observed, v)
		}
		src.Ready++
		meta := parseJSONMap(r.str("metadata_json"))
		prio, _ := mapInt(meta, "priority")
		if v, ok := r.int64("priority"); ok {
			prio = int(v)
		}
		if prio > src.PriorityMax {
			src.PriorityMax = prio
		}
		if prio >= pol.P0Priority || isP0(meta) {
			src.P0++
		}
		w, ws := inferWeight(meta, r.str("task_class"))
		src.WeightedReady += w
		if src.WeightSources == nil {
			src.WeightSources = map[string]int{}
		}
		src.WeightSources[ws]++
		if at, ok := r.int64("queued_at"); ok && at > 0 {
			waits = append(waits, float64(nowMS-at)/1000)
		}
	}
	fillWaits(&src, waits)
	src.ObservedAtMS = observed
	f := freshness(SourceLanes, observed, nowMS, pol.QueueFreshS)
	src.AgeS = f.AgeS
	src.Fresh = f.Fresh
	return src, true
}

// readItemFile reads a JSON/JSONL list (plan or keeper ready list).
func readItemFile(path, source string, nowMS int64, pol Policy) DemandSource {
	src := DemandSource{Name: source}
	raw, err := os.ReadFile(path)
	if err != nil {
		src.Detail = "unreadable"
		return src
	}
	src.Available = true
	items := parseItemList(raw)
	src.ObservedAtMS = fileMTimeMS(path)
	f := freshness(source, src.ObservedAtMS, nowMS, pol.QueueFreshS)
	src.AgeS = f.AgeS
	src.Fresh = f.Fresh
	var waits []float64
	for _, it := range items {
		if itemTerminal(it) {
			continue
		}
		src.Ready++
		prio, _ := mapInt(it, "priority")
		if prio > src.PriorityMax {
			src.PriorityMax = prio
		}
		if prio >= pol.P0Priority || isP0(it) {
			src.P0++
		}
		w, ws := inferWeight(it, "")
		src.WeightedReady += w
		if src.WeightSources == nil {
			src.WeightSources = map[string]int{}
		}
		src.WeightSources[ws]++
		if at := itemTimeMS(it); at > 0 {
			waits = append(waits, float64(nowMS-at)/1000)
		}
	}
	fillWaits(&src, waits)
	src.Detail = fmt.Sprintf("%d items", len(items))
	return src
}

// readLedgerFile counts non-terminal dispatches in a JSONL ledger. Last state
// per identity wins so retried tickets are not double counted.
func readLedgerFile(path string, nowMS int64, pol Policy) DemandSource {
	src := DemandSource{Name: SourceLedger}
	f, err := os.Open(path)
	if err != nil {
		src.Detail = "unreadable"
		return src
	}
	defer f.Close()
	src.Available = true
	src.ObservedAtMS = fileMTimeMS(path)
	fr := freshness(SourceLedger, src.ObservedAtMS, nowMS, pol.QueueFreshS)
	src.AgeS = fr.AgeS
	src.Fresh = fr.Fresh

	type entry struct {
		open bool
		item map[string]any
	}
	entries := map[string]entry{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		id := firstMapString(m, "ticket_id", "task_id", "lane_id", "dispatch_id", "id")
		if id == "" {
			id = fmt.Sprintf("line-%d", line)
		}
		st := strings.ToLower(firstMapString(m, "state", "status", "kind", "event"))
		entries[id] = entry{open: ledgerOpen(st), item: m}
	}
	var waits []float64
	for _, e := range entries {
		if !e.open {
			continue
		}
		src.Ready++
		prio, _ := mapInt(e.item, "priority")
		if prio > src.PriorityMax {
			src.PriorityMax = prio
		}
		if prio >= pol.P0Priority || isP0(e.item) {
			src.P0++
		}
		w, ws := inferWeight(e.item, "")
		src.WeightedReady += w
		if src.WeightSources == nil {
			src.WeightSources = map[string]int{}
		}
		src.WeightSources[ws]++
		if at := itemTimeMS(e.item); at > 0 {
			waits = append(waits, float64(nowMS-at)/1000)
		}
	}
	fillWaits(&src, waits)
	src.Detail = fmt.Sprintf("%d open entries", src.Ready)
	return src
}

func ledgerOpen(state string) bool {
	switch state {
	case "queued", "pending", "claimed", "started", "dispatched", "running", "in_progress", "granted", "requested", "starting":
		return true
	case "done", "completed", "accepted", "cancelled", "canceled", "failed", "rejected", "merged", "deployed", "settled", "abandoned":
		return false
	default:
		return false
	}
}

// fillWaits sets head wait and p95 wait (seconds) from ready-ticket waits.
func fillWaits(src *DemandSource, waits []float64) {
	if len(waits) == 0 {
		return
	}
	sort.Float64s(waits)
	head := waits[0]
	src.HeadWaitS = &head
	idx := int(float64(len(waits)-1) * 0.95)
	p95 := waits[idx]
	src.P95WaitS = &p95
}

// parseItemList accepts a JSON array, an envelope object with a list field, a
// single object, or JSONL.
func parseItemList(raw []byte) []map[string]any {
	trim := strings.TrimSpace(string(raw))
	if trim == "" {
		return nil
	}
	var arr []map[string]any
	if json.Unmarshal([]byte(trim), &arr) == nil {
		return arr
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trim), &obj) == nil {
		for _, k := range []string{"plan", "tasks", "ready", "items", "lanes", "queue"} {
			if v, ok := obj[k]; ok {
				if list, ok := v.([]any); ok {
					return mapsFromAny(list)
				}
			}
		}
		return []map[string]any{obj}
	}
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(trim))
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func mapsFromAny(in []any) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, v := range in {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func parseJSONMap(s string) map[string]any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	return m
}

func itemTerminal(m map[string]any) bool {
	st := strings.ToLower(firstMapString(m, "state", "status"))
	switch st {
	case "done", "completed", "cancelled", "canceled", "failed", "rejected", "merged", "deployed", "settled", "abandoned", "skipped":
		return true
	}
	return false
}

func itemTimeMS(m map[string]any) int64 {
	for _, k := range []string{"enqueued_at_ms", "queued_at_ms", "created_at_ms", "enqueued_at", "queued_at", "created_at"} {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int64(n)
			case int64:
				return n
			case json.Number:
				i, _ := n.Int64()
				return i
			}
		}
	}
	return 0
}

func isP0(m map[string]any) bool {
	if v, ok := mapBool(m, "p0"); ok && v {
		return true
	}
	if v, ok := mapBool(m, "urgent"); ok && v {
		return true
	}
	for _, k := range []string{"labels", "tags"} {
		if arr, ok := m[k].([]any); ok {
			for _, x := range arr {
				s := strings.ToLower(fmt.Sprint(x))
				if s == "p0" || s == "urgent" || strings.Contains(s, "p0") {
					return true
				}
			}
		}
	}
	return false
}

// inferWeight returns a task weight and where it came from. A ticket weight
// always wins; otherwise class, then text, then default 1.0 is used and the
// provenance is recorded.
func inferWeight(m map[string]any, classHint string) (float64, string) {
	if m != nil {
		if w, ok := mapFloat(m, "weight"); ok && w > 0 {
			return w, "ticket"
		}
	}
	class := strings.ToLower(strings.TrimSpace(classHint))
	if class == "" && m != nil {
		class = strings.ToLower(firstMapString(m, "task_class", "class", "kind", "type"))
	}
	if w, src := weightForClass(class); src != "" {
		return w, src
	}
	text := ""
	if m != nil {
		text = strings.ToLower(firstMapString(m, "prompt", "title", "summary", "description"))
	}
	if w, src := weightForClass(text); src != "" {
		return w, "inferred_text"
	}
	return 1.0, "default"
}

func weightForClass(s string) (float64, string) {
	switch {
	case s == "":
		return 0, ""
	case strings.Contains(s, "merge") || strings.Contains(s, "deploy") || strings.Contains(s, "release"):
		return 3.0, "class_merge"
	case strings.Contains(s, "go test") || strings.Contains(s, "gotest") || strings.Contains(s, "race") || strings.Contains(s, "test"):
		return 2.5, "class_test"
	case strings.Contains(s, "investigat") || strings.Contains(s, "debug") || strings.Contains(s, "root cause") || strings.Contains(s, "audit"):
		return 2.0, "class_investigation"
	case strings.Contains(s, "doc") || strings.Contains(s, "readme") || strings.Contains(s, "writeup"):
		return 1.5, "class_docs"
	case strings.Contains(s, "backtest") || strings.Contains(s, "smoke"):
		return 1.0, "class_backtest"
	default:
		return 1.25, "class_other"
	}
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
			if v != nil {
				return fmt.Sprint(v)
			}
		}
	}
	return ""
}

func mapFloat(m map[string]any, key string) (float64, bool) {
	v, ok := m[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	}
	return 0, false
}

func mapInt(m map[string]any, key string) (int, bool) {
	f, ok := mapFloat(m, key)
	return int(f), ok
}

func mapBool(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok {
		return false, false
	}
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		parsed, err := strconv.ParseBool(b)
		return parsed, err == nil
	case float64:
		return b != 0, true
	}
	return false, false
}
