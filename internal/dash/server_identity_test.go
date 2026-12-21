package dash

// DASH-IDENTITY 验收测试（C/D/E + B 的新鲜度）：
//   - 同一 backend_url 多个注册名只出一张卡，名字取自报名；
//   - 自报名与卡片名不一致时不得显示在线（幽灵在线）；
//   - kind/副标题从 health/策略回填，并区分未上报与不适用；
//   - 摘要超龄时标记过期（degraded），不把旧值当当前事实。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/relayctl"
)

// newIdentityHealthServer 返回一个带身份字段（name/runtime_kind/runtime_id/
// host）的执行端：DASH-IDENTITY 的 kind 回填与身份校验都依赖它们。
func newIdentityHealthServer(t *testing.T, name, kind, runtimeID, host string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"active":0,"max_jobs":4,"sessions":1,"max_sessions":4,`+
			`"load1":0.5,"cpu":4,"mem_total_mb":2048,"mem_avail_mb":1024,`+
			`"name":%q,"runtime_kind":%q,"runtime_id":%q,"host":%q,"lease_status":"active"}`,
			name, kind, runtimeID, host)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// serverFixture 是一次服务器卡合成的输入，字段按需留空。
type serverFixture struct {
	dir      string
	polDir   string
	cfg      Config
	status   *relayctl.StatusFile
	backends string
}

func newServerFixture(t *testing.T) *serverFixture {
	t.Helper()
	dir := t.TempDir()
	f := &serverFixture{
		dir:    dir,
		polDir: filepath.Join(dir, "executors"),
		status: &relayctl.StatusFile{PID: 7, Updated: time.Now().Unix()},
	}
	control := filepath.Join(dir, "relay-control.json")
	writeFile(t, control, `{"version":1,"groups":{}}`)
	f.cfg = Config{
		History:           5,
		ExecutorsPath:     filepath.Join(dir, "executors.json"),
		ExecutorPolicyDir: f.polDir,
		RelayControlPath:  control,
		RelayStatusPath:   filepath.Join(dir, "relay-status.json"),
	}
	isolateColabStatePaths(t, &f.cfg)
	return f
}

// addGroup 往 relay-status 里加一个 group（members 只写成员名）。
func (f *serverFixture) addGroup(t *testing.T, id string, members ...string) {
	t.Helper()
	f.status.Groups = append(f.status.Groups, relayctl.GroupStatus{
		ID: id, Enabled: true, Agents: len(members), Members: members, Backends: members,
		Updated: f.status.Updated,
	})
}

func (f *serverFixture) refresh(t *testing.T) (Snapshot, map[string]Backend) {
	t.Helper()
	if err := relayctl.WriteStatus(f.cfg.RelayStatusPath, f.status); err != nil {
		t.Fatal(err)
	}
	rt := loadRouter(t, f.backends)
	c := New(rt, f.cfg)
	snap := c.Refresh(context.Background())
	return snap, cardsByName(snap)
}

// TestServerCardsDedupeSameURL 复现事故：kaggle 与 kaggle-balsercamps-2 都
// 指向 19020、kaggle-probe 与 kaggle-balsercamps 都指向 19018，5 台真实
// 执行端被画成 7 张卡。要求：同一 URL 一张卡，名字取执行端自报名，
// 别名只展示、不单独出卡。
func TestServerCardsDedupeSameURL(t *testing.T) {
	f := newServerFixture(t)
	main := newIdentityHealthServer(t, "kaggle", "kaggle", "rt-main", "kaggle-host")
	probe := newIdentityHealthServer(t, "kaggle-probe", "kaggle", "rt-probe", "kaggle-probe-host")

	writePolicy(t, f.polDir, "kaggle", `{"name":"kaggle","kind":"kaggle","provider":"kaggle","listen":{"backend":19020}}`)
	writePolicy(t, f.polDir, "kaggle-balsercamps-2", `{"name":"kaggle-balsercamps-2","kind":"kaggle","provider":"kaggle","listen":{"backend":19020}}`)
	writePolicy(t, f.polDir, "kaggle-probe", `{"name":"kaggle-probe","kind":"kaggle","provider":"kaggle","listen":{"backend":19018}}`)
	writePolicy(t, f.polDir, "kaggle-balsercamps", `{"name":"kaggle-balsercamps","kind":"kaggle","provider":"kaggle","listen":{"backend":19018}}`)
	f.addGroup(t, "18882", "kaggle", "kaggle-balsercamps-2", "kaggle-probe", "kaggle-balsercamps")
	f.backends = fmt.Sprintf(`{"name":"kaggle","url":%q},`+
		`{"name":"kaggle-balsercamps-2","url":%q},`+
		`{"name":"kaggle-probe","url":%q},`+
		`{"name":"kaggle-balsercamps","url":%q}`,
		main.URL, main.URL, probe.URL, probe.URL)

	snap, by := f.refresh(t)
	if len(snap.Backends) != 2 {
		t.Fatalf("两个 URL 应只出 2 张卡，得到 %d：%+v", len(snap.Backends), snap.Backends)
	}
	card, ok := by["kaggle"]
	if !ok {
		t.Fatalf("主卡应取自报名 kaggle：%+v", by)
	}
	if strings.Join(card.Aliases, ",") != "kaggle-balsercamps-2" {
		t.Fatalf("别名应只剩同 URL 的另一个名字：%+v", card.Aliases)
	}
	if _, ok := by["kaggle-balsercamps-2"]; ok {
		t.Fatal("别名不应单独出卡（否则 5 台真实执行端会显示成 7 张）")
	}
	if card.RuntimeKind != "kaggle" || card.Host != "kaggle-host" || card.RuntimeID != "rt-main" {
		t.Fatalf("主卡身份/类型回填不对：%+v", card)
	}
	probeCard := by["kaggle-probe"]
	if strings.Join(probeCard.Aliases, ",") != "kaggle-balsercamps" {
		t.Fatalf("kaggle-probe 的别名不对：%+v", probeCard.Aliases)
	}
	if probeCard.IdentityMismatch {
		t.Fatal("自报名在组内时不算身份不匹配")
	}
}

// TestServerCardIdentityMismatchNotOnline 复现幽灵在线：prized 的策略与端口
// 都被删了，19021 被 kaggle-balsercamps-3 复用。若仍以 prioritized 旧名出卡，
// 绝不能显示在线。
func TestServerCardIdentityMismatchNotOnline(t *testing.T) {
	f := newServerFixture(t)
	other := newIdentityHealthServer(t, "kaggle-balsercamps-3", "kaggle", "rt-3", "host-3")

	// 策略还在（名字 prized），但端口已被别人占用。
	writePolicy(t, f.polDir, "prized", `{"name":"prized","kind":"resident","roots":["/work"]}`)
	f.addGroup(t, "18883", "prized")
	f.backends = fmt.Sprintf(`{"name":"prized","url":%q,"priority":20}`, other.URL)

	_, by := f.refresh(t)
	card, ok := by["prized"]
	if !ok {
		t.Fatalf("策略还在时卡片应保留（标身份不匹配）：%+v", by)
	}
	if !card.IdentityMismatch {
		t.Fatalf("自报名 %q 与卡片名不一致应标身份不匹配：%+v", card.HealthName, card)
	}
	if card.HealthName != "kaggle-balsercamps-3" {
		t.Fatalf("必须给出真实自报名：%+v", card.HealthName)
	}
	if card.Online || card.OK || card.ProbeOK {
		t.Fatalf("端口已被复用，不得以旧名显示在线：%+v", card)
	}
	if !card.Degraded {
		t.Fatal("身份不匹配必须降级显示")
	}
	if !strings.Contains(card.StateText, "kaggle-balsercamps-3") {
		t.Fatalf("状态文案应写明真实名字：%q", card.StateText)
	}
	if card.State != "identity_mismatch" {
		t.Fatalf("state 应为 identity_mismatch：%q", card.State)
	}
}

// TestServerCardKindBackfill 覆盖 E：kind 从 health.runtime_kind 或配置 kind
// 回填；副标题取 host/runtime_id；缺失字段区分未上报/不适用。
func TestServerCardKindBackfill(t *testing.T) {
	t.Run("health 上报优先", func(t *testing.T) {
		f := newServerFixture(t)
		srv := newIdentityHealthServer(t, "box", "kaggle", "rt-9", "host-9")
		// 策略没写 kind：完全靠执行端上报。
		writePolicy(t, f.polDir, "box", `{"name":"box","listen":{"backend":19020}}`)
		f.addGroup(t, "18882", "box")
		f.backends = fmt.Sprintf(`{"name":"box","url":%q}`, srv.URL)

		_, by := f.refresh(t)
		card := by["box"]
		if card.RuntimeKind != "kaggle" {
			t.Fatalf("kind 应取 health.runtime_kind：%+v", card.RuntimeKind)
		}
		if card.Host != "host-9" || card.RuntimeID != "rt-9" {
			t.Fatalf("副标题字段应取 health：%+v", card)
		}
		for _, g := range card.MetaUnknown {
			if g.Field == metaFieldKind || g.Field == metaFieldHost || g.Field == metaFieldRuntimeID {
				t.Fatalf("%s 已有值，不应记缺口：%+v", g.Field, card.MetaUnknown)
			}
		}
	})

	t.Run("配置 kind 兜底", func(t *testing.T) {
		f := newServerFixture(t)
		// 老版本执行端：不报 runtime_kind / runtime_id。
		srv := newHealthServer(t, 0.2, 0, 4)
		writePolicy(t, f.polDir, "k3", `{"name":"k3","kind":"kaggle","provider":"kaggle","region":"jp","listen":{"backend":19021}}`)
		f.addGroup(t, "18882", "k3")
		f.backends = fmt.Sprintf(`{"name":"k3","url":%q}`, srv.URL)

		_, by := f.refresh(t)
		card := by["k3"]
		if card.RuntimeKind != "kaggle" {
			t.Fatalf("kind 应回填策略的 kaggle（而不是 unknown）：%+v", card.RuntimeKind)
		}
		if card.Region != "jp" {
			t.Fatalf("region 应取策略：%+v", card.Region)
		}
		gaps := map[string]string{}
		for _, g := range card.MetaUnknown {
			gaps[g.Field] = g.Reason
		}
		if gaps[metaFieldRuntimeID] != MetaNotReported {
			t.Fatalf("租约型没报实例 id 应标未上报：%+v", gaps)
		}
		if gaps[metaFieldKind] != "" {
			t.Fatalf("kind 已回填，不应留缺口：%+v", gaps)
		}
	})

	t.Run("常驻设备实例 id 不适用", func(t *testing.T) {
		f := newServerFixture(t)
		srv := newHealthServer(t, 0.2, 0, 4)
		writePolicy(t, f.polDir, "edge", `{"name":"edge","kind":"resident"}`)
		f.addGroup(t, "18880", "edge")
		f.backends = fmt.Sprintf(`{"name":"edge","url":%q}`, srv.URL)

		_, by := f.refresh(t)
		card := by["edge"]
		if card.RuntimeKind != "resident" {
			t.Fatalf("常驻设备应显示 resident：%+v", card.RuntimeKind)
		}
		gaps := map[string]string{}
		for _, g := range card.MetaUnknown {
			gaps[g.Field] = g.Reason
		}
		if gaps[metaFieldRuntimeID] != MetaNotApplicable {
			t.Fatalf("常驻设备没有租约实例 id，应标不适用：%+v", gaps)
		}
	})
}

// TestRegistryStaleExpiry 覆盖 B：摘要 updated 超龄要标过期（面板降级），
// 而不是继续把 12-09 的旧摘要当事实。
func TestRegistryStaleExpiry(t *testing.T) {
	f := newServerFixture(t)
	srv := newIdentityHealthServer(t, "edge", "resident", "rt", "host")
	writePolicy(t, f.polDir, "edge", `{"name":"edge","kind":"resident"}`)
	f.addGroup(t, "18880", "edge")
	f.backends = fmt.Sprintf(`{"name":"edge","url":%q}`, srv.URL)
	old := time.Now().Add(-48 * time.Hour).Unix()
	writeFile(t, f.cfg.ExecutorsPath, fmt.Sprintf(`{"version":1,"updated":%d,"executors":{}}`, old))

	snap, _ := f.refresh(t)
	if snap.Registry == nil {
		t.Fatal("配置了 executors.json 时应下发注册表新鲜度")
	}
	if !snap.Registry.Stale {
		t.Fatalf("48 小时未更新的摘要应标过期：%+v", snap.Registry)
	}
	if snap.Registry.AgeS < int64(registryStaleAfter.Seconds()) {
		t.Fatalf("AgeS 应大于阈值：%+v", snap.Registry)
	}

	// 新鲜的摘要不标过期（避免每张卡都挂“过期”噪音）。
	fresh := time.Now().Unix()
	writeFile(t, f.cfg.ExecutorsPath, fmt.Sprintf(`{"version":1,"updated":%d,"executors":{}}`, fresh))
	snap, _ = f.refresh(t)
	if snap.Registry == nil || snap.Registry.Stale {
		t.Fatalf("刚更新的摘要不应标过期：%+v", snap.Registry)
	}
}

// TestRegistryPruneAudited：对账删除必须进审计日志（谁删的、为什么）。
func TestRegistryPruneAudited(t *testing.T) {
	f := newServerFixture(t)
	f.cfg.LegacyStateWriter = true
	auditPath := filepath.Join(f.dir, "audit.jsonl")
	store, err := NewAdminStore("", auditPath, "admin", "pw")
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.AdminStore = store
	srv := newIdentityHealthServer(t, "edge", "resident", "rt", "host")
	writePolicy(t, f.polDir, "edge", `{"name":"edge","kind":"resident"}`)
	f.addGroup(t, "18880", "edge")
	f.backends = fmt.Sprintf(`{"name":"edge","url":%q}`, srv.URL)
	// 残留：策略文件已删除的 prized + 保留集外的 ghost。
	writeFile(t, f.cfg.ExecutorsPath, `{"version":1,"executors":{
		"edge":{"backend_url":"http://127.0.0.1:19001"},
		"prized":{"backend_url":"http://127.0.0.1:19021","policy_path":"`+
		filepath.Join(f.polDir, "prized.json")+`"},
		"ghost":{"backend_url":"http://127.0.0.1:19099"}}}`)

	snap, _ := f.refresh(t)
	if snap.Registry == nil || len(snap.Registry.Pruned) != 2 {
		t.Fatalf("应删除 prized/ghost：%+v", snap.Registry)
	}
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "registry_prune") {
		t.Fatalf("审计日志应记录 registry_prune：%s", text)
	}
	for _, name := range []string{"prized", "ghost"} {
		if !strings.Contains(text, name) {
			t.Fatalf("审计日志应写明被删条目 %s：%s", name, text)
		}
	}
	if !strings.Contains(text, "dash") {
		t.Fatalf("审计日志应记录操作者（dash 自身）：%s", text)
	}
}

// TestRemovedExecutorNoGhostCard 复现原始幽灵卡：prized 已移除（策略删除、
// 下架、relay 无该 group），只剩 executors.json 里一条摘要。要求：不出卡，
// 并且摘要条目被对账清掉——不靠手工删文件。
func TestRemovedExecutorNoGhostCard(t *testing.T) {
	f := newServerFixture(t)
	f.cfg.LegacyStateWriter = true
	// 19021 已被 kaggle-balsercamps-3 复用。
	other := newIdentityHealthServer(t, "kaggle-balsercamps-3", "kaggle", "rt-3", "host-3")
	writePolicy(t, f.polDir, "kaggle-balsercamps-3", `{"name":"kaggle-balsercamps-3","kind":"kaggle","listen":{"backend":19021}}`)
	f.addGroup(t, "18882", "kaggle-balsercamps-3")
	f.backends = fmt.Sprintf(`{"name":"kaggle-balsercamps-3","url":%q}`, other.URL)
	writeFile(t, f.cfg.ExecutorsPath, `{"version":1,"executors":{
		"prized":{"kind":"resident","backend_url":"`+other.URL+`","policy_path":"`+
		filepath.Join(f.polDir, "prized.json")+`"}}}`)

	snap, by := f.refresh(t)
	if _, ok := by["prized"]; ok {
		t.Fatalf("prized 已下架，不应再出卡（这正是幽灵卡的形状）：%+v", by["prized"])
	}
	if card, ok := by["kaggle-balsercamps-3"]; !ok || !card.OK || card.IdentityMismatch {
		t.Fatalf("复用该端口的真实执行端应正常在线：%+v", by)
	}
	if snap.Registry == nil || len(snap.Registry.Pruned) != 1 || snap.Registry.Pruned[0].Name != "prized" {
		t.Fatalf("摘要里的 prized 应被对账删除：%+v", snap.Registry)
	}
	raw, err := os.ReadFile(f.cfg.ExecutorsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "prized") {
		t.Fatalf("摘要仍留着 prized：%s", raw)
	}
}
