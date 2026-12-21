package dash

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// missingPoolRebaseFixture 构造 Refresh 用的 provider-status 目录：
// includeColab/includeKaggle 控制对应文件是否落盘（缺失即真实不存在）。
// 自带夹具以保持该验收测试可在语义修复前的历史提交上独立复现失败。
func missingPoolRebaseFixture(t *testing.T, includeColab, includeKaggle bool) (*Collector, int64) {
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

// TestProviderStatusEnvelopeMissingKagglePoolNoData 覆盖与缺 colab 对称的场景：
// 只有 colab.json、缺 kaggle.json 时聚合必须降级为 no_data，并显式输出
// provider_status.kaggle=expected/no_data，不能因 colab 在就报 ok。
func TestProviderStatusEnvelopeMissingKagglePoolNoData(t *testing.T) {
	c, _ := missingPoolRebaseFixture(t, true, false)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}

	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Status == DataSourceStatusOK {
		t.Fatalf("缺 kaggle 池时 provider_status 聚合不得为 ok: %+v", agg)
	}
	if agg.Status != DataSourceStatusNoData || !agg.Expected || !agg.Observed {
		t.Fatalf("缺 kaggle 池时聚合应为 expected/observed/no_data: %+v", agg)
	}
	if !strings.Contains(agg.Detail, "missing=kaggle") {
		t.Fatalf("聚合明细应指出缺 kaggle 池: %q", agg.Detail)
	}
	if agg.AgeS == nil {
		t.Fatalf("部分观测时聚合仍应带已观测源的新鲜度: %+v", agg)
	}

	colabEnv := envelopeBySource(t, snap.DataSources, "provider_status.colab")
	if colabEnv.Status != DataSourceStatusOK || !colabEnv.Observed || colabEnv.AgeS == nil {
		t.Fatalf("已观测 colab 条目应保持 ok/observed/age: %+v", colabEnv)
	}

	kaggleEnv := envelopeBySource(t, snap.DataSources, "provider_status.kaggle")
	if kaggleEnv.Status != DataSourceStatusNoData || !kaggleEnv.Expected || kaggleEnv.Observed {
		t.Fatalf("缺 kaggle 条目应为 expected/no_data/未观测: %+v", kaggleEnv)
	}
	if kaggleEnv.AgeS != nil || kaggleEnv.UpdatedAt != 0 {
		t.Fatalf("缺 kaggle 条目不得伪造年龄或时间戳: %+v", kaggleEnv)
	}
	if kaggleEnv.Scope == "" || !strings.Contains(kaggleEnv.Detail, "kaggle.json") {
		t.Fatalf("缺 kaggle 条目必须带口径并指明 kaggle.json: %+v", kaggleEnv)
	}
}

// TestProviderStatusEnvelopeMissingBothPoolsNoData 覆盖两个期望池都缺失：
// 聚合与 colab/kaggle 两条规范明细都必须显式 no_data，且不伪造观测与年龄。
func TestProviderStatusEnvelopeMissingBothPoolsNoData(t *testing.T) {
	c, _ := missingPoolRebaseFixture(t, false, false)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}

	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Status == DataSourceStatusOK {
		t.Fatalf("两期望池都缺时 provider_status 聚合不得为 ok: %+v", agg)
	}
	if agg.Status != DataSourceStatusNoData || !agg.Expected || agg.Observed {
		t.Fatalf("两池都缺时聚合应为 expected/unobserved/no_data: %+v", agg)
	}
	if !strings.Contains(agg.Detail, "missing=colab,kaggle") {
		t.Fatalf("聚合明细应指出缺 colab,kaggle: %q", agg.Detail)
	}
	if agg.AgeS != nil {
		t.Fatalf("无任何观测时聚合不得伪造年龄: %+v", agg)
	}

	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		env := envelopeBySource(t, snap.DataSources, "provider_status."+pool)
		if env.Status != DataSourceStatusNoData || !env.Expected || env.Observed {
			t.Fatalf("两池都缺时 %s 条目应为 expected/unobserved/no_data: %+v", pool, env)
		}
		if env.AgeS != nil || env.UpdatedAt != 0 {
			t.Fatalf("两池都缺时 %s 条目不得伪造年龄或时间戳: %+v", pool, env)
		}
		if env.Scope == "" || !strings.Contains(env.Detail, pool+".json") {
			t.Fatalf("两池都缺时 %s 条目必须带口径并指明 %s.json: %+v", pool, pool, env)
		}
	}
}
