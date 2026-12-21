package agents

import (
	"testing"

	"github.com/stickland1101/bridge/internal/artifact"
)

// TestAgentsManifestCoversEveryDriver 防止 driver 新增/改路径后忘了同步内嵌工件
// 清单：AdapterPath 必须能在 agents.json 的 provides 里找到，否则会话前
// ensureArtifacts 会直接报“清单未声明”。
func TestAgentsManifestCoversEveryDriver(t *testing.T) {
	m, err := artifact.DefaultAgents()
	if err != nil {
		t.Fatalf("加载内嵌 agent 清单: %v", err)
	}
	for _, d := range All() {
		if d.AdapterPath == "" {
			continue
		}
		if !m.Covers(d.AdapterPath) {
			t.Errorf("driver %s 的 AdapterPath %q 未被 internal/artifact/agents.json 覆盖", d.RegistryID, d.AdapterPath)
		}
	}
}
