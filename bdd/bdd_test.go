//go:build bdd

// BDD 外环执行层 (2027-01-01): godog Strict + cucumber JSON 报告.
// 运行: go test -tags bdd ./bdd -run TestBDD -count=1 (green-gate bdd_gate caller)
// dash 呈现断言走 Playwright (bdd/dash_playwright.py), 截图入 bdd-artifacts/.
package bdd

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

type dashProbe struct {
	URL         string   `json:"url"`
	Status      int      `json:"status"`
	ErrorHits   []string `json:"error_hits"`
	NoDataHits  []string `json:"no_data_hits"`
	Screenshot  string   `json:"screenshot"`
	TextExcerpt string   `json:"text_excerpt"`
}

type dashState struct {
	probe *dashProbe
}

func (s *dashState) dashReachable() error {
	if os.Getenv("BDD_DASH_URL") == "" {
		os.Setenv("BDD_DASH_URL", "https://dash.stickland.top/")
	}
	return nil
}

func (s *dashState) openDashWithPlaywright() error {
	script := filepath.Join("dash_playwright.py")
	out, err := exec.Command("python3", script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("playwright probe failed: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var p dashProbe
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &p); err != nil {
		return fmt.Errorf("playwright probe output not JSON: %v\n%s", err, out)
	}
	s.probe = &p
	if p.Status != 200 {
		return fmt.Errorf("dash status=%d want 200", p.Status)
	}
	return nil
}

func (s *dashState) noErrorResidue() error {
	if len(s.probe.ErrorHits) > 0 {
		return fmt.Errorf("dash 渲染文本含 Error 残留: %v excerpt=%s", s.probe.ErrorHits, s.probe.TextExcerpt)
	}
	return nil
}

func (s *dashState) noNoDataResidue() error {
	if len(s.probe.NoDataHits) > 0 {
		return fmt.Errorf("dash 渲染文本含 No Data 残留: %v excerpt=%s", s.probe.NoDataHits, s.probe.TextExcerpt)
	}
	return nil
}

func (s *dashState) screenshotSaved() error {
	if s.probe.Screenshot == "" {
		return fmt.Errorf("截图 artifact 路径为空")
	}
	if _, err := os.Stat(s.probe.Screenshot); err != nil {
		return fmt.Errorf("截图 artifact 不存在 %s: %v", s.probe.Screenshot, err)
	}
	return nil
}

func InitializeScenario(ctx *godog.ScenarioContext) {
	s := &dashState{}
	ctx.Step(`^dash 概览页可达$`, s.dashReachable)
	ctx.Step(`^Playwright 打开 dash 概览并截图$`, s.openDashWithPlaywright)
	ctx.Step(`^渲染文本不含 "Error" 残留$`, s.noErrorResidue)
	ctx.Step(`^渲染文本不含 "No Data" 残留$`, s.noNoDataResidue)
	ctx.Step(`^截图 artifact 已保存$`, s.screenshotSaved)
}

func TestBDD(t *testing.T) {
	if err := os.MkdirAll("../bdd-artifacts", 0o755); err != nil {
		t.Fatal(err)
	}
	suite := godog.TestSuite{
		Name:                "bdd-outer-loop",
		ScenarioInitializer: InitializeScenario,
		Options: &godog.Options{
			Format:   "cucumber:../bdd-artifacts/cucumber.json",
			Paths:    []string{"features"},
			Strict:   true,
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog BDD 外环场景失败 (见 bdd-artifacts/cucumber.json)")
	}
}
