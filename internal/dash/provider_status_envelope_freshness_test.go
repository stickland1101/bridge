package dash

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProviderStatusEnvelopeStalePoolIsNotOK 覆盖“池文件在但已过期”：
// 聚合不能再拿另一个新鲜池的 updated_at 冒充整体新鲜度而报 ok；必须显式
// stale，年龄取已观测期望池里最旧（最差）的一个，并指出过期池。
func TestProviderStatusEnvelopeStalePoolIsNotOK(t *testing.T) {
	c, now := providerStatusEnvelopeFixture(t, true, true)
	writeProviderStatus(t, c.cfg.ProviderStatusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"kaggle-a","state":"healthy","health_ok":true,`+
			`"sessions":{"active":2,"max":4}}],"events":[]}`, now-3600))

	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}

	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Status == DataSourceStatusOK {
		t.Fatalf("一个期望池已过期时 provider_status 聚合不得为 ok: %+v", agg)
	}
	if agg.Status != DataSourceStatusStale {
		t.Fatalf("过期池聚合应为 stale: %+v", agg)
	}
	if agg.AgeS == nil || *agg.AgeS < 3500 {
		t.Fatalf("聚合年龄应取最旧期望池（约 3600s），不能用新鲜池掩盖: %+v", agg)
	}
	if !strings.Contains(agg.Detail, "stale=kaggle") {
		t.Fatalf("聚合明细应指出过期池: %q", agg.Detail)
	}

	kaggle := envelopeBySource(t, snap.DataSources, "provider_status.kaggle")
	if kaggle.Status != DataSourceStatusStale {
		t.Fatalf("过期 kaggle 明细应为 stale: %+v", kaggle)
	}
	colab := envelopeBySource(t, snap.DataSources, "provider_status.colab")
	if colab.Status != DataSourceStatusOK {
		t.Fatalf("新鲜 colab 明细不应被误标: %+v", colab)
	}
}

// TestProviderStatusEnvelopeUnknownUpdatedAtHasNoFakeAge 覆盖时间戳未知：
// updated_at=0 且文件 mtime 也不可用时，年龄保持未知（age_s 省略），
// 不能把 now 当成更新时间伪造 age=0。
func TestProviderStatusEnvelopeUnknownUpdatedAtHasNoFakeAge(t *testing.T) {
	c, _ := providerStatusEnvelopeFixture(t, true, true)
	colabPath := filepath.Join(c.cfg.ProviderStatusDir, "colab.json")
	writeProviderStatus(t, c.cfg.ProviderStatusDir, "colab.json",
		`{"provider":"colab","kind":"leased","updated_at":0,"backends":[`+
			`{"name":"colab-a","state":"healthy","health_ok":true,`+
			`"sessions":{"active":2,"max":4}}],"events":[]}`)
	epoch := time.Unix(0, 0)
	if err := os.Chtimes(colabPath, epoch, epoch); err != nil {
		t.Fatal(err)
	}

	snap := c.Refresh(context.Background())
	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.AgeS != nil || agg.UpdatedAt != 0 {
		t.Fatalf("任一期望池新鲜度未知时聚合不得伪造年龄: %+v", agg)
	}

	colab := envelopeBySource(t, snap.DataSources, "provider_status.colab")
	if colab.AgeS != nil || colab.UpdatedAt != 0 {
		t.Fatalf("未知 updated_at 的池条目不得伪造成 now: %+v", colab)
	}
}

// TestProviderStatusEnvelopeUnrelatedProviderIsNotObserved 覆盖口径：
// 聚合的 observed/age 只能来自期望池；无关 provider 文件（如 acme resident）
// 不能让双期望池全缺的聚合看起来“已观测且新鲜”。
func TestProviderStatusEnvelopeUnrelatedProviderIsNotObserved(t *testing.T) {
	c, now := providerStatusEnvelopeFixture(t, false, false)
	writeProviderStatus(t, c.cfg.ProviderStatusDir, "acme.json", fmt.Sprintf(
		`{"provider":"acme","kind":"resident","updated_at":%d,"backends":[`+
			`{"name":"acme-a","state":"healthy","health_ok":true}],"events":[]}`, now-10))

	snap := c.Refresh(context.Background())
	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Observed {
		t.Fatalf("无关 provider 不能让聚合变成已观测: %+v", agg)
	}
	if agg.AgeS != nil {
		t.Fatalf("期望池全缺时不得借无关 provider 的 updated_at 报年龄: %+v", agg)
	}
	if agg.Status != DataSourceStatusNoData {
		t.Fatalf("期望池全缺时聚合应为 no_data: %+v", agg)
	}
	if !strings.Contains(agg.Detail, "missing=colab,kaggle") {
		t.Fatalf("聚合明细应指出缺 colab,kaggle: %q", agg.Detail)
	}
}
