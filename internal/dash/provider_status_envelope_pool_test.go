package dash

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// providerStatusPoolEnvelopeFixture 构造 Refresh 用的 provider-status 目录：
// includeColab/includeKaggle 控制对应池的数据文件是否真实落盘。
func providerStatusPoolEnvelopeFixture(t *testing.T, includeColab, includeKaggle bool) (*Collector, int64) {
	t.Helper()
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"cozy","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		now+3600))
	statusDir := filepath.Join(dir, "provider-status")
	if includeColab {
		writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
			`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
				`{"name":"colab-a","state":"healthy","health_ok":true,`+
				`"sessions":{"active":2,"max":4}}],"events":[]}`, now-120))
	}
	if includeKaggle {
		writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
			`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
				`{"name":"kaggle-a","state":"healthy","health_ok":true,`+
				`"sessions":{"active":2,"max":4}}],"events":[]}`, now-60))
	}
	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ColabLeasePath:    leasePath,
		ProviderStatusDir: statusDir,
	}
	isolateColabStatePaths(t, &cfg)
	return New(loadRouter(t, ""), cfg), now
}

// TestProviderStatusEnvelopeMissingPoolIsNoData 复现 5929：只缺一个池的数据
// 文件时，聚合不能因为另一个池存在就报 ok，且缺失池必须有显式条目。
func TestProviderStatusEnvelopeMissingPoolIsNoData(t *testing.T) {
	c, _ := providerStatusPoolEnvelopeFixture(t, false, true)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}

	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Status != DataSourceStatusNoData {
		t.Fatalf("缺 colab 池时聚合应为 no_data（缺失≠0≠ok）: %+v", agg)
	}
	if !agg.Expected || agg.Scope == "" {
		t.Fatalf("聚合信封必须带 expected 与口径: %+v", agg)
	}
	if !strings.Contains(agg.Detail, "missing=colab") {
		t.Fatalf("聚合明细应指出缺 colab 池: %q", agg.Detail)
	}

	colab := envelopeBySource(t, snap.DataSources, "provider_status.colab")
	if colab.Status != DataSourceStatusNoData || colab.Observed || !colab.Expected {
		t.Fatalf("缺 colab 文件时必须显式 expected+no_data，不能无条目或 ok: %+v", colab)
	}
	if colab.UpdatedAt != 0 || colab.AgeS != nil {
		t.Fatalf("缺失池不得伪造时间戳/年龄: %+v", colab)
	}

	kaggle := envelopeBySource(t, snap.DataSources, "provider_status.kaggle")
	if kaggle.Status != DataSourceStatusOK || !kaggle.Observed || kaggle.AgeS == nil {
		t.Fatalf("在源 kaggle 条目应 ok 且带年龄: %+v", kaggle)
	}
}

// TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend 覆盖池被
// 其它 provider 文件里的 backend 归属命中的场景：聚合可以因真实观测为 ok，
// 但规范的 provider_status.<pool> 条目仍必须存在。
func TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend(t *testing.T) {
	c, _ := providerStatusPoolEnvelopeFixture(t, false, true)
	now := time.Now().Unix()
	writeProviderStatus(t, c.cfg.ProviderStatusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"healthy","health_ok":true,`+
			`"sessions":{"active":2,"max":4}}],"events":[]}`, now-60))

	snap := c.Refresh(context.Background())
	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Status != DataSourceStatusOK {
		t.Fatalf("backend 归属命中时聚合应为 ok（真实观测≠0）: %+v", agg)
	}
	if strings.Contains(agg.Detail, "missing=") {
		t.Fatalf("池经 backend 归属命中时不应标 missing: %q", agg.Detail)
	}
	colab := envelopeBySource(t, snap.DataSources, "provider_status.colab")
	if colab.Status != DataSourceStatusOK || !colab.Observed || colab.AgeS == nil {
		t.Fatalf("池经 backend 归属命中时必须有规范 provider_status.colab 条目: %+v", colab)
	}
}

// TestProviderStatusEnvelopeAllPoolsPresentOK 是正向对照：两池文件齐全时
// 聚合与两条明细都应为 ok。
func TestProviderStatusEnvelopeAllPoolsPresentOK(t *testing.T) {
	c, _ := providerStatusPoolEnvelopeFixture(t, true, true)
	snap := c.Refresh(context.Background())
	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Status != DataSourceStatusOK || !agg.Observed || agg.AgeS == nil {
		t.Fatalf("齐池时聚合应 ok/observed 且带年龄: %+v", agg)
	}
	if strings.Contains(agg.Detail, "missing=") {
		t.Fatalf("齐池聚合不应标缺池: %q", agg.Detail)
	}
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		env := envelopeBySource(t, snap.DataSources, "provider_status."+pool)
		if env.Status != DataSourceStatusOK || !env.Observed || env.AgeS == nil {
			t.Fatalf("齐池时 %s 条目应 ok 且带年龄: %+v", pool, env)
		}
	}
}
