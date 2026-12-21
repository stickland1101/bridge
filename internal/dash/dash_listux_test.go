package dash

import "testing"

// 列表体验改造（默认折叠 / 分页 / 窄屏表格 / 按需渲染）的内联页面锚点。
//
// 页面是零工具链的单个 const 字符串，改动容易悄悄回退；这里把机制名固定
// 下来，任何一项被删掉都会让测试先红。
func TestDashPageListUXMarkers(t *testing.T) {
	markers := map[string]string{
		"卡片默认折叠":    `cardShell(b,head,`,
		"折叠态摘要":     `class="card-peek"`,
		"卡片展开按钮":    `data-card-toggle="`,
		"卡片可见窗口":    `var CARD_BATCH=6`,
		"滚动加载哨兵":    `data-grid-sentinel`,
		"加载更多按钮":    `data-grid-more`,
		"历史行每页条数":   `var TASK_PER=20`,
		"历史行渲染函数":   `function renderTaskRows(`,
		"分页切片":      `function pageSlice(`,
		"翻页委托":      `data-page="`,
		"窄屏叠行装饰器":   `function decorateTables(`,
		"叠行样式类":     `tbl-stack`,
		"列名取自表头":    `setAttribute('data-label'`,
		"移动端叠行媒体查询": `max-width:760px`,
	}
	for name, want := range markers {
		if !contains(Page, want) {
			t.Errorf("%s 缺失：Page 中找不到 %q", name, want)
		}
	}
}

// 折叠/分页实现必须是「按需」的：卡片体在折叠态不应被拼进初始 HTML。
func TestDashPageCollapsedCardsSkipBody(t *testing.T) {
	if contains(Page, `var body='<div class="card-body">'`) {
		t.Errorf("页面里仍存在无条件拼接的 card-body，折叠态会白算卡体")
	}
	if !contains(Page, `if(!cardOpen(b)) return '<article class="card"`) {
		t.Errorf("cardShell 未在折叠态短路返回头部，按需渲染被破坏")
	}
}

func contains(s, sub string) bool {
	if len(sub) == 0 || len(s) < len(sub) {
		return false
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
