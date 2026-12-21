package dash

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend 覆盖
// “池被其它 provider 文件里的 backend 归属命中”的场景：聚合可以因真实观测
// 为 ok，但必须同时输出规范的 provider_status.<pool> 明细条目，不能只有
// provider_status.kaggle。缺失池仍按 no_data 输出（见 provider_status_envelope_test.go）。
func TestProviderStatusEnvelopeCanonicalPoolEntryWhenMatchedViaBackend(t *testing.T) {
	c, _ := providerStatusEnvelopeFixture(t, false, true)
	now := time.Now().Unix()
	// 只有 kaggle.json，但其中的 backend 名归属 colab：pool 匹配逻辑会
	// 认为 colab 已被观测到，聚合因此不是 no_data。
	writeProviderStatus(t, filepath.Join(c.cfg.ProviderStatusDir), "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"healthy","health_ok":true,`+
			`"sessions":{"active":2,"max":4}}],"events":[]}`, now-60))

	snap := c.Refresh(context.Background())
	agg := envelopeBySource(t, snap.DataSources, "provider_status")
	if agg.Status != DataSourceStatusOK {
		t.Fatalf("backend 归属命中时聚合应为 ok（真实观测≠0）: %+v", agg)
	}
	colab := envelopeBySource(t, snap.DataSources, "provider_status.colab")
	if colab.Status != DataSourceStatusOK || !colab.Observed {
		t.Fatalf("池经 backend 归属命中时必须有规范 provider_status.colab 条目: %+v", colab)
	}
	if colab.AgeS == nil {
		t.Fatalf("命中条目应带真实新鲜度: %+v", colab)
	}
}
