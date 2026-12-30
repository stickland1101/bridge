package dash

// plug-ui grep 门禁：UI 渲染代码（page.html）与 discovery 聚合代码不得出现
// provider 名字面量。fixture 与测试数据除外（本测试文件本身的词不在扫描内）。
//
// 允许的残留只有“线协议/配置文件标识符”——即已有 JSON 字段名与 sched.json
// 策略段键名，它们是兼容性契约而非渲染判定：
//   colab_pool（SchedState JSON 字段）、colab_only_serviceable（FloorGate
//   JSON 字段）、kaggle_budget（ThreePoolState JSON 字段）、
//   sc.colab / sd.colab / payload.colab / colab:{（sched 策略 JSON 键）、
//   ==='colab'（设置页执行器行对旧代理入口的提示分支）。
// 新增 discovery 代码（含本 lane 新增的卡片/池区/日志渲染路径）不享受豁免。

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var providerNameRe = regexp.MustCompile(`(?i)\b(colab|kaggle|modelscope|prized)\b`)

func TestPageHasNoHardcodedProviderNamesOutsideWireAllowlist(t *testing.T) {
	raw, err := os.ReadFile("page.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	allow := []string{
		"colab_pool", "colab_only_serviceable", "kaggle_budget",
		"sc.colab", "sd.colab", "payload.colab", "colab:{", "==='colab'",
	}
	for _, a := range allow {
		page = strings.ReplaceAll(page, a, "")
	}
	if m := providerNameRe.FindString(page); m != "" {
		t.Fatalf("page.html 渲染代码命中 provider 字面量 %q（允许名单之外）；UI 渲染必须 discovery 驱动", m)
	}
}

func TestDiscoveryBackendCodeHasNoProviderNames(t *testing.T) {
	for _, file := range []string{"provider_status.go"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if m := providerNameRe.FindString(string(raw)); m != "" {
			t.Fatalf("%s 命中 provider 字面量 %q；discovery 聚合不得写死 provider", file, m)
		}
	}
	// logparse.go 只允许契约规定的 inferred 默认值一处字面量。
	raw, err := os.ReadFile("logparse.go")
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Replace(string(raw), `const inferredDefaultProvider = "colab"`, "", 1)
	if m := providerNameRe.FindString(content); m != "" {
		t.Fatalf("logparse.go 命中 provider 字面量 %q（inferred 兜底除外）；新 provider 不得依赖硬编码名单", m)
	}
}
