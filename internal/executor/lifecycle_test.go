package executor

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

func mustPolicy(t *testing.T, doc string) Policy {
	t.Helper()
	var p Policy
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatal(err)
	}
	p.normalize()
	return p
}

func TestStatusSnapshotSchemaResident(t *testing.T) {
	now := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)
	p := mustPolicy(t, `{"version":2,"name":"prized","kind":"resident","provider":"prized",
		"token_file":"/tmp/x.token","region":"eu-west","size":"s-2vcpu",
		"onboard":{"provisioner":"manual","instance_id":"box-42"},
		"roots":["/work"],"sessions":{"max":2},"listen":{"backend":19021,"relay":18883}}`)
	snap := p.StatusSnapshotFor("planned", nil, now, []StatusEvent{p.NewStatusEvent(now, EventOnboard, "planned")})
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"provider":"prized"`, `"kind":"resident"`, `"updated_at":1796522400`,
		`"name":"prized"`, `"state":"planned"`, `"health_ok":false`, `"load":0`, `"mem_pct":0`,
		`"sessions":{"active":0,"max":2}`, `"lease":null`, `"balance":null`,
		`"region":"eu-west"`, `"size":"s-2vcpu"`, `"instance_id":"box-42"`,
		`"events":[{"ts":1796522400,"event":"onboard","backend":"prized","detail":"planned"}]`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("状态 JSON 缺 %s:\n%s", want, raw)
		}
	}
}

func TestStatusSnapshotHealthAndLease(t *testing.T) {
	now := time.Now()
	leased := mustPolicy(t, `{"version":2,"name":"kb","kind":"kaggle","provider":"kaggle",
		"token_file":"/tmp/x.token","lease_file":"/tmp/lease.json","listen":{"backend":19006,"relay":18882}}`)
	hv := &HealthView{OK: true, Load1: 1.5, MemTotalMB: 10000, MemAvailMB: 2500, Sessions: 1, MaxSessions: 2,
		HasLease: true, LeaseRole: "active", LeaseRemainS: 3600, LeaseExpiresAt: 1799999999}
	snap := leased.StatusSnapshotFor("registered", hv, now, nil)
	bs := snap.Backends[0]
	if !bs.HealthOK || bs.Load != 1.5 || bs.MemPct != 75 || bs.Sessions.Active != 1 || bs.Sessions.Max != 2 {
		t.Fatalf("健康投影错: %+v", bs)
	}
	if bs.Lease == nil || bs.Lease.Role != "active" || bs.Lease.RemainingS != 3600 || bs.Lease.ExpiresAt != 1799999999 {
		t.Fatalf("leased 应填 lease: %+v", bs.Lease)
	}
	if bs.Balance != nil {
		t.Fatalf("balance 无数据源应为 nil: %+v", bs.Balance)
	}
	// resident 即使给了租约视图也恒 null。
	res := mustPolicy(t, `{"version":2,"name":"vps","kind":"resident","provider":"vps",
		"token_file":"/tmp/x.token","listen":{"backend":19030,"relay":18890}}`)
	if got := res.StatusSnapshotFor("registered", hv, now, nil); got.Backends[0].Lease != nil {
		t.Fatalf("resident lease 必须 null: %+v", got.Backends[0].Lease)
	}
	if snap.Kind != "leased" || res.StatusSnapshotFor("x", nil, now, nil).Kind != "resident" {
		t.Fatalf("kind 归一错: %s / %s", snap.Kind, res.StatusSnapshotFor("x", nil, now, nil).Kind)
	}
}

func TestLifecycleLogSchema(t *testing.T) {
	now := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)
	p := mustPolicy(t, `{"version":2,"name":"prized","kind":"resident","provider":"prized",
		"token_file":"/tmp/x.token","listen":{"backend":19021,"relay":18883}}`)
	l := p.NewLifecycleLog(now, "info", EventOnboard, "planned")
	var m map[string]any
	if err := json.Unmarshal([]byte(l.LogLine()), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ts", "level", "provider", "backend", "kind", "event", "msg"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("日志缺字段 %s: %v", k, m)
		}
	}
	if _, ok := m["session_id"]; ok {
		t.Fatalf("空 session_id 应省略: %v", m)
	}
	l.SessionID = "sid-1"
	if !strings.Contains(l.LogLine(), `"session_id":"sid-1"`) {
		t.Fatalf("session_id 应出现: %s", l.LogLine())
	}
	for _, e := range []string{"onboard", "register", "health", "drain", "migrate", "offboard", "error", "info"} {
		if !ValidLifecycleEvent(e) {
			t.Fatalf("%s 应合法", e)
		}
	}
	if ValidLifecycleEvent("bogus") {
		t.Fatal("bogus 应不合法")
	}
}

func TestPlanStatusAndLogsAlignment(t *testing.T) {
	now := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)
	plan, err := PlanOnboard(OnboardOptions{Provider: "prized", Name: "prized", Now: now}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status.Provider != "prized" || plan.Status.Kind != "resident" ||
		plan.Status.Backends[0].State != "planned" || plan.Status.Backends[0].Lease != nil {
		t.Fatalf("onboard 状态: %+v", plan.Status)
	}
	if len(plan.Logs) != 1 || plan.Logs[0].Event != EventOnboard || plan.Logs[0].TS != now.Unix() {
		t.Fatalf("onboard 日志: %+v", plan.Logs)
	}
	off := PlanOffboard(plan.Policy)
	if off.Status.Backends[0].State != "draining" {
		t.Fatalf("offboard 状态应 draining: %+v", off.Status.Backends[0])
	}
	want := []string{EventDrain, EventMigrate, EventOffboard}
	if len(off.Logs) != 3 {
		t.Fatalf("offboard 日志条数: %+v", off.Logs)
	}
	for i, w := range want {
		if off.Logs[i].Event != w || off.Status.Events[i].Event != w {
			t.Fatalf("第 %d 条应 %s: log=%+v ev=%+v", i, w, off.Logs[i], off.Status.Events[i])
		}
	}
}

// TestSnapshotContractAlignment 是 plug-runtime 复验 Item 6 的契约一致性
// 单测（以复验对照表 + dash plug-ui provider_status 冻结契约为准绳）：
// 顶层键、backends 键集（含 health 系）、events 子字段、balance.currency、
// 以及 ts/updated_at 的 int64 Unix 秒类型逐项锁定；并以 dash 消费端同形
// struct（int64 字段）反解码本快照，证明旧 RFC3339 string 路径下会失败的
// typed 消费在本路径成立。colab publish 的 {kind,note} events 与旧扁平
// 镜像键属其侧兼容额外键，不进本 producer（见 contract-fix 报告裁决表）。
func TestSnapshotContractAlignment(t *testing.T) {
	now := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)
	keySet := func(m map[string]any) string {
		ks := make([]string, 0, len(m))
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}
	// dash 消费端同形镜像（plug-ui provider_status.go 的字段与类型）。
	type dashBalance struct {
		Amount   float64 `json:"amount"`
		Currency string  `json:"currency,omitempty"`
		RunwayH  float64 `json:"runway_h,omitempty"`
	}
	type dashStatus struct {
		Provider  string `json:"provider"`
		Kind      string `json:"kind,omitempty"`
		UpdatedAt int64  `json:"updated_at,omitempty"`
		Backends  []struct {
			Name     string  `json:"name"`
			State    string  `json:"state,omitempty"`
			HealthOK bool    `json:"health_ok"`
			Load     float64 `json:"load,omitempty"`
			MemPct   float64 `json:"mem_pct,omitempty"`
			Sessions struct {
				Active int64 `json:"active"`
				Max    int   `json:"max"`
			} `json:"sessions,omitempty"`
			Lease *struct {
				Role       string `json:"role,omitempty"`
				RemainingS int64  `json:"remaining_s,omitempty"`
				ExpiresAt  int64  `json:"expires_at,omitempty"`
			} `json:"lease,omitempty"`
			Balance    *dashBalance `json:"balance,omitempty"`
			Region     string       `json:"region,omitempty"`
			Size       string       `json:"size,omitempty"`
			InstanceID string       `json:"instance_id,omitempty"`
		} `json:"backends"`
		Events []struct {
			TS      int64  `json:"ts"`
			Event   string `json:"event"`
			Backend string `json:"backend,omitempty"`
			Detail  string `json:"detail,omitempty"`
		} `json:"events,omitempty"`
	}

	check := func(name string, p Policy, state string, hv *HealthView) []byte {
		t.Helper()
		snap := p.StatusSnapshotFor(state, hv, now, []StatusEvent{p.NewStatusEvent(now, EventOnboard, "planned")})
		raw, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]any
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatal(err)
		}
		if got := keySet(top); got != "backends,events,kind,provider,updated_at" {
			t.Fatalf("%s 顶层键集错: %s (%s)", name, got, raw)
		}
		if top["updated_at"] != float64(now.Unix()) {
			t.Fatalf("%s updated_at 应为 int64 Unix 秒 %d，得到 %v (%s)", name, now.Unix(), top["updated_at"], raw)
		}
		backs, ok := top["backends"].([]any)
		if !ok || len(backs) != 1 {
			t.Fatalf("%s backends 应 1 项: %s", name, raw)
		}
		b0, ok := backs[0].(map[string]any)
		if !ok {
			t.Fatalf("%s backends[0] 非对象: %s", name, raw)
		}
		if got := keySet(b0); got != "balance,health_ok,instance_id,lease,load,mem_pct,name,region,sessions,size,state" {
			t.Fatalf("%s backends[0] 键集错: %s (%s)", name, got, raw)
		}
		sess, _ := b0["sessions"].(map[string]any)
		if got := keySet(sess); got != "active,max" {
			t.Fatalf("%s sessions 键集错: %s", name, got)
		}
		events, ok := top["events"].([]any)
		if !ok || len(events) != 1 {
			t.Fatalf("%s events 应 1 项: %s", name, raw)
		}
		ev0, _ := events[0].(map[string]any)
		if got := keySet(ev0); got != "backend,detail,event,ts" {
			t.Fatalf("%s events[0] 键集错: %s", name, got)
		}
		if ev0["ts"] != float64(now.Unix()) {
			t.Fatalf("%s events[0].ts 应为 int64 Unix 秒，得到 %v", name, ev0["ts"])
		}
		// dash int64 typed 消费反解码（旧 string 类型会在此失败）。
		var ds dashStatus
		if err := json.Unmarshal(raw, &ds); err != nil {
			t.Fatalf("%s dash int64 消费端解码失败: %v (%s)", name, err, raw)
		}
		if ds.UpdatedAt != now.Unix() || len(ds.Events) != 1 || ds.Events[0].TS != now.Unix() {
			t.Fatalf("%s dash 解码值错: %+v", name, ds)
		}
		return raw
	}

	// resident：lease=null、balance=null 键存在、health 系恒在。
	res := mustPolicy(t, `{"version":2,"name":"prized","kind":"resident","provider":"prized",`+
		`"token_file":"/tmp/x.token","region":"eu-west","size":"s-2vcpu",`+
		`"onboard":{"provisioner":"manual","instance_id":"box-42"},`+
		`"roots":["/work"],"sessions":{"max":2},"listen":{"backend":19021,"relay":18883}}`)
	rawRes := check("resident", res, "planned", nil)
	if !strings.Contains(string(rawRes), `"lease":null`) || !strings.Contains(string(rawRes), `"balance":null`) {
		t.Fatalf("resident lease/balance 应为 null 且键存在: %s", rawRes)
	}
	// leased：health 投影 + lease 对象键面。
	leased := mustPolicy(t, `{"version":2,"name":"kb","kind":"kaggle","provider":"kaggle",`+
		`"token_file":"/tmp/x.token","lease_file":"/tmp/lease.json","listen":{"backend":19006,"relay":18882}}`)
	hv := &HealthView{OK: true, Load1: 1.5, MemTotalMB: 10000, MemAvailMB: 2500, Sessions: 1, MaxSessions: 2,
		HasLease: true, LeaseRole: "active", LeaseRemainS: 3600, LeaseExpiresAt: 1799999999}
	rawLeased := check("leased", leased, "registered", hv)
	var lb map[string]any
	if err := json.Unmarshal(rawLeased, &lb); err != nil {
		t.Fatal(err)
	}
	lb0 := lb["backends"].([]any)[0].(map[string]any)
	leaseObj, _ := lb0["lease"].(map[string]any)
	if got := keySet(leaseObj); got != "expires_at,remaining_s,role" {
		t.Fatalf("leased lease 键集错: %s", got)
	}
	if lb0["health_ok"] != true || lb0["load"] != 1.5 || lb0["mem_pct"] != 75.0 {
		t.Fatalf("leased health 系投影错: %v", lb0)
	}
	// balance 非 null 时的键面：{amount,currency,runway_h}（currency 保留，
	// dash ProviderBalance 契约字段，colab 无此键为其可选差异）。
	balRaw, err := json.Marshal(BalanceStatus{Amount: 12.3, Currency: "USD", RunwayH: 50})
	if err != nil {
		t.Fatal(err)
	}
	var bal map[string]any
	if err := json.Unmarshal(balRaw, &bal); err != nil {
		t.Fatal(err)
	}
	if got := keySet(bal); got != "amount,currency,runway_h" {
		t.Fatalf("balance 键集错: %s (%s)", got, balRaw)
	}
	if bal["currency"] != "USD" {
		t.Fatalf("balance.currency 丢失: %s", balRaw)
	}
	// 生命周期日志行：ts 同为 int64 Unix 秒，键面与三发射面同形。
	logLine := res.NewLifecycleLog(now, "info", EventOnboard, "planned")
	var lm map[string]any
	if err := json.Unmarshal([]byte(logLine.LogLine()), &lm); err != nil {
		t.Fatal(err)
	}
	if got := keySet(lm); got != "backend,event,kind,level,msg,provider,ts" {
		t.Fatalf("LifecycleLog 键集错: %s", got)
	}
	if lm["ts"] != float64(now.Unix()) {
		t.Fatalf("LifecycleLog.ts 应为 int64 Unix 秒，得到 %v", lm["ts"])
	}
}
