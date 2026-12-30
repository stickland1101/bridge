package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// 消费端联调：真实形状租约文件 + sessionlog → 生产者写文件 →
// collectThreePool 真实读回。活租约行 busy/S(H)/RUL 非空；
// 未实测 provider（kaggle）samples<5 时值为 nil（页面显示样本不足）。
func TestLeaseParamsProducerFeedsCollectThreePool(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1700003600, 0) // 2023-11-15ish 固定时钟
	policy := filepath.Join(dir, "sched.json")
	colabLease := filepath.Join(dir, "colab-lease.json")
	kaggleLease := filepath.Join(dir, "kaggle-lease.json")
	eventsPath := filepath.Join(dir, "sessions.jsonl")
	paramsPath := filepath.Join(dir, "lease-params.json")

	files := map[string]string{
		policy: `{"floor":{"include_leased_pools":false}}`,
		colabLease: `{"updated":1700003600,"leases":[` +
			`{"backend":"colab-a","account":"a1","id":"la","status":"active","started":1700001800,"expires_at":1701000000},` +
			`{"backend":"colab-b","account":"a2","id":"lb","status":"active","started":1700003500,"expires_at":1701000000},` +
			`{"backend":"colab-old","account":"a3","id":"lo","status":"stopped","started":1700000000,"expires_at":1701000000}` +
			`]}`,
		kaggleLease: `{"updated":1700003600,"leases":[` +
			`{"backend":"kaggle-a","account":"k1","id":"lk","status":"active","started":1700001800,"expires_at":1701000000}` +
			`]}`,
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// sessionlog：colab-a 有一个仍在运行的会话（START 后无 END，近期活动）；
	// kaggle-a 无会话。colab-b 已结束（有 END）→ 非 busy。
	evs := []sessionlog.Event{
		{TS: now.Unix() - 60, ID: "s1", Kind: sessionlog.KindStart, Backend: "colab-a"},
		{TS: now.Unix() - 5, ID: "s1", Kind: sessionlog.KindHeartbeat, Backend: "colab-a"},
		{TS: now.Unix() - 120, ID: "s2", Kind: sessionlog.KindStart, Backend: "colab-b"},
		{TS: now.Unix() - 30, ID: "s2", Kind: sessionlog.KindEnd, Backend: "colab-b"},
	}
	f, err := os.Create(eventsPath)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, e := range evs {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		ColabLeasePath:        colabLease,
		KaggleLeasePath:       kaggleLease,
		ModelScopeCNLeasePath: filepath.Join(dir, "missing-ms-cn.json"),
		ModelScopeAILeasePath: filepath.Join(dir, "missing-ms-ai.json"),
		LeaseParamsPath:       paramsPath,
		SessionEventsPath:     eventsPath,
	}
	c := &Collector{cfg: cfg}

	// 生产者：快照 → 计算 → 原子写。
	inputs := c.leaseParamInputs(now)
	if err := sched.WriteLeaseParamsAtomic(paramsPath, sched.ComputeLeaseParams(inputs, now)); err != nil {
		t.Fatal(err)
	}

	// 消费端：collectThreePool 真实路径读回。
	state := collectThreePool(cfg, policy, nil)
	byBackend := map[string]LeaseDetail{}
	for _, l := range state.Leases {
		byBackend[l.Backend] = l
	}
	a, ok := byBackend["colab-a"]
	if !ok {
		t.Fatalf("leases = %+v", state.Leases)
	}
	if a.Busy == nil || !*a.Busy {
		t.Fatalf("colab-a busy = %v, want true", a.Busy)
	}
	if a.SH30m == nil || a.SH2h == nil || a.RULSeconds == nil {
		t.Fatalf("colab-a S(H)/RUL must be non-nil: %+v", a)
	}
	if a.SH30mSamples < 5 || a.RULSamples < 5 {
		t.Fatalf("colab-a samples = %d/%d, want >=5 (model-based)", a.SH30mSamples, a.RULSamples)
	}
	if *a.SH30m <= 0 || *a.SH30m > 1 || *a.RULSeconds <= 0 {
		t.Fatalf("colab-a values implausible: %+v", a)
	}
	b := byBackend["colab-b"]
	if b.Busy == nil || *b.Busy {
		t.Fatalf("colab-b busy = %v, want false", b.Busy)
	}
	if b.SH30m == nil {
		t.Fatal("colab-b idle lease SH30m must be non-nil")
	}
	if _, ok := byBackend["colab-old"]; !ok {
		t.Fatal("dash still lists stopped lease row (row comes from lease file)")
	}
	// 历史租约不进 params 文件（detailFor 找不到 params 行 → 全空）。
	if byBackend["colab-old"].SH30m != nil || byBackend["colab-old"].Busy != nil {
		t.Fatalf("stopped lease must not get producer params: %+v", byBackend["colab-old"])
	}
	// kaggle 未实测：samples=0 → dash 隐藏值（样本不足语义在数据层为 nil）。
	k := byBackend["kaggle-a"]
	if k.SH30m != nil || k.RULSeconds != nil {
		t.Fatalf("kaggle-a samples<5 must hide values, got %+v", k)
	}
	if k.Busy == nil || *k.Busy {
		t.Fatalf("kaggle-a busy = %v, want false (known, no sessions)", k.Busy)
	}
}
