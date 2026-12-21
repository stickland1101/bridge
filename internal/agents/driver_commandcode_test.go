package agents

import (
	"strings"
	"testing"
)

// TestRenderSpecCommandCode：双 key 分工下 -env 白名单必须同时含官方 key 与网关 key，
// 否则远端收不到网关 key，providers.json 的 $COMMAND_CODE_GPTLOAD_API_KEY 引用解析为空，
// gptload/deepseek-flash 模型调用直接 rejected（2026-11-26 实测：turn 200ms rejected）。
func TestRenderSpecCommandCode(t *testing.T) {
	d, ok := Get("command-code-remote")
	if !ok {
		t.Fatal("command-code-remote 驱动未登记")
	}
	if !containsStr(d.Auth.ExtraKeyEnvs, "COMMAND_CODE_GPTLOAD_API_KEY") {
		t.Errorf("ExtraKeyEnvs 缺 COMMAND_CODE_GPTLOAD_API_KEY: %v", d.Auth.ExtraKeyEnvs)
	}
	spec, err := RenderSpec(opencodeTemplate(), d, "sk-official-key")
	if err != nil {
		t.Fatal(err)
	}
	tgt := spec.Spec.Binary["linux-x86_64"]
	var wl string
	for i, a := range tgt.Args {
		if a == "-env" && i+1 < len(tgt.Args) {
			wl = tgt.Args[i+1]
		}
	}
	if !strings.Contains(wl, "COMMAND_CODE_API_KEY") || !strings.Contains(wl, "COMMAND_CODE_GPTLOAD_API_KEY") {
		t.Errorf("-env 白名单缺 key: %q", wl)
	}
	// 主 key 的 spec env 回退值就是 authKey；网关变量的回退值不要断言——mergeEnv 会把
	// 同一个 authKey 烘进去当占位，运行时以 acp-remote.env 文件里的真值优先。
	if tgt.Env["COMMAND_CODE_API_KEY"] != "sk-official-key" {
		t.Errorf("COMMAND_CODE_API_KEY 回退值 = %q", tgt.Env["COMMAND_CODE_API_KEY"])
	}
}
