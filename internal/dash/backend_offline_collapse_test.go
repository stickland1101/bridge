package dash

import (
	"strings"
	"testing"
)

// 后端页离线折叠（BACKEND-OFFLINE-COLLAPSE）。
//
// 现场：12 个后端里常年只有 1 台在线，11 张离线卡片铺满后端页，用户要滑
// 很久才看到在线的那台。改法：主网格只渲染在线卡片，离线卡片（传统卡 +
// 动态租约卡）统一收进一个默认收起的折叠区，区头自报台数（"离线 (11)"），
// 点开才把卡片拼进 DOM；离线卡片复用 card() 渲染，内容与原先一致。
//
// 页面是零工具链的单个 const 字符串 + 原生 JS，所以测试按机制锚点固定：
// 分组谓词、折叠默认态、展开/收起委托、以及全在线/全离线两种边界。

// collapseAnchor 返回页面里锚点的位置；缺失直接判红。
func collapseAnchor(t *testing.T, sub string) int {
	t.Helper()
	i := strings.Index(Page, sub)
	if i < 0 {
		t.Fatalf("锚点缺失：Page 中找不到 %q", sub)
	}
	return i
}

// collapseOrder 断言锚点 a 出现在 b 之前，并且两者都在页面上。
func collapseOrder(t *testing.T, a, b string) {
	t.Helper()
	ia, ib := collapseAnchor(t, a), collapseAnchor(t, b)
	if ia >= ib {
		t.Errorf("顺序错误：%q(%d) 必须在 %q(%d) 之前", a, ia, b, ib)
	}
}

// 在线/离线分组：主网格只吃在线卡片，离线卡片交给折叠区。
func TestDashBackendOfflineGrouping(t *testing.T) {
	markers := map[string]string{
		"在线分组谓词":   `var online=all.filter(function(b){return b.ok});`,
		"离线分组谓词":   `var offline=all.filter(function(b){return !b.ok});`,
		"分组结果入列":   `LAST_ONLINE=online; LAST_OFFLINE=offline; LAST_TOTAL=total;`,
		"主网格读在线列":  `var online=LAST_ONLINE||[], total=LAST_TOTAL||0;`,
		"主网格只渲染在线": `var vis=online.slice(0,gridLimit);`,
		"折叠区读离线列":  `var offline=LAST_OFFLINE||[];`,
		"离线走同一渲染器": `offline.map(card).join('')`,
	}
	for name, want := range markers {
		if !strings.Contains(Page, want) {
			t.Errorf("%s 缺失：Page 中找不到 %q", name, want)
		}
	}

	// 旧的"只隐藏传统离线卡"规则必须退役，否则动态离线卡仍会铺满首屏。
	if strings.Contains(Page, `b.ok||!!b.kind`) {
		t.Errorf("旧的离线过滤规则仍在（b.ok||!!b.kind），动态离线卡会继续占首屏")
	}

	// 在线口径的统计（概览/容量/标题）只按在线卡算，不受折叠区影响。
	if !strings.Contains(Page, `var bs=online;`) {
		t.Errorf("概览统计未收敛到在线口径（期望 var bs=online;）")
	}
	// 分组之后仍要把在线卡片按优先级窗口化渲染，不能被折叠区连带分页。
	collapseOrder(t, `function render(st){`, `var online=all.filter(function(b){return b.ok});`)
	collapseOrder(t, `var online=all.filter(function(b){return b.ok});`, `LAST_ONLINE=online; LAST_OFFLINE=offline; LAST_TOTAL=total;`)
}

// 折叠区默认收起：默认态只输出区头，卡体一行都不拼。
func TestDashBackendOfflineCollapsedByDefault(t *testing.T) {
	markers := map[string]string{
		"默认收起状态":    `var OFFLINE_OPEN=false;`,
		"卡体按展开态门控":  `var body=open?('<div class="grid offline-grid">'+offline.map(card).join('')+'</div>'):'';`,
		"区头离线台数":    `<span class="offline-title">离线 ('+offline.length+')</span>`,
		"展开态进 aria": `aria-expanded="'+(open?'true':'false')+'"`,
		"收起态提示":     `(open?'点击收起':'默认收起 · 点击展开')`,
	}
	for name, want := range markers {
		if !strings.Contains(Page, want) {
			t.Errorf("%s 缺失：Page 中找不到 %q", name, want)
		}
	}

	// 折叠区不能自带 open（原生 details 的写法）或 data-open：默认必须是收起。
	for _, bad := range []string{`class="offline-group" open`, `data-offline-toggle="1" open`, `data-open="1" data-k="offline-toggle"`} {
		if strings.Contains(Page, bad) {
			t.Errorf("折叠区默认态被打开：Page 中出现 %q", bad)
		}
	}

	// 收起的唯一真相是 OFFLINE_OPEN：只允许在声明处被初始化为 false，
	// 否则 5s 刷新会把用户手开的折叠区按回去。
	if n := strings.Count(Page, `OFFLINE_OPEN=false`); n != 1 {
		t.Errorf("默认收起状态被重复初始化 %d 次，5s 刷新会重置折叠区", n)
	}
	if n := strings.Count(Page, `var OFFLINE_OPEN`); n != 1 {
		t.Errorf("OFFLINE_OPEN 声明了 %d 次，应为 1", n)
	}
}

// 展开/收起切换：点击委托翻转状态并重渲染，状态存在模块级变量里。
func TestDashBackendOfflineToggle(t *testing.T) {
	handler := `if(e.target.closest('[data-offline-toggle]')){ OFFLINE_OPEN=!OFFLINE_OPEN; renderGrid(); return; }`
	if !strings.Contains(Page, handler) {
		t.Errorf("缺少离线折叠区的点击委托：%q", handler)
	}
	if !strings.Contains(Page, `data-offline-toggle="1"`) {
		t.Errorf("折叠区头没有 data-offline-toggle 钩子，点击无法切换")
	}
	// 重渲染路径必须同时刷新在线网格与折叠区，否则切换后折叠区不更新。
	collapseOrder(t, `function renderGrid(){`, `renderOffline();`)
	// 折叠区头带 data-k，patch() 才能在同一次刷新里恢复焦点/展开态。
	if !strings.Contains(Page, `data-k="offline-toggle"`) {
		t.Errorf("区头缺少 data-k=\"offline-toggle\"，patch() 无法保持焦点")
	}
	// 展开后要补窄屏表格列名（移动端与在线卡片一致）。
	if !strings.Contains(Page, `if(OFFLINE_OPEN&&offline.length) decorateTables(offlineBox);`) {
		t.Errorf("离线卡片展开后没有走 decorateTables，窄屏叠行会缺列名")
	}
}

// 边界：全在线不显示折叠区；全离线仍保留折叠区且可展开。
func TestDashBackendOfflineEdgeCases(t *testing.T) {
	// 全在线：offline 为空时整块不输出，容器被清空。
	collapseOrder(t, `function offlineGroupHtml(offline){`, `if(!offline.length) return '';`)
	if !strings.Contains(Page, `patch(offlineBox,offlineGroupHtml(offline));`) {
		t.Errorf("离线区没有按状态整体 patch，全在线时旧内容会残留")
	}

	// 两个渲染出口都要刷新折叠区：早退分支（全离线）+ 正常分支。
	if n := strings.Count(Page, `renderOffline();`); n < 2 {
		t.Errorf("renderGrid 只有 %d 处调用 renderOffline()，全离线时折叠区不会渲染", n)
	}
	// 早退分支内部：先贴空态，再刷新折叠区，最后 return。
	start := collapseAnchor(t, `if(!online.length){`)
	end := start + strings.Index(Page[start:], `return;`)
	if end <= start {
		t.Fatalf("全离线分支缺少 return;")
	}
	branch := Page[start:end]
	for _, want := range []string{`patch(grid,emptyBackends(total));`, `stopGridObs();`, `renderOffline();`} {
		if !strings.Contains(branch, want) {
			t.Errorf("全离线分支缺少 %q：折叠区在全离线时不会渲染", want)
		}
	}
	if strings.Index(branch, `stopGridObs();`) > strings.Index(branch, `renderOffline();`) {
		t.Errorf("全离线分支顺序错误：应在停止观察器之后再刷新折叠区")
	}

	// 全离线时的提示语要指向折叠区，而不是旧的"自动隐藏"说法。
	if strings.Contains(Page, `离线的执行端会自动隐藏`) {
		t.Errorf("空态仍在说“离线自动隐藏”，与折叠区行为不符")
	}
	if !strings.Contains(Page, `离线后端收在下方折叠区里`) {
		t.Errorf("全离线空态没有提示折叠区位置")
	}
}

// 结构：折叠区是 #grid 的兄弟节点，放在其后、后端小节之内。
func TestDashBackendOfflineFoldPlacement(t *testing.T) {
	collapseOrder(t, `<div class="grid" id="grid">`, `<div id="offlineBox"></div>`)
	collapseOrder(t, `<div id="offlineBox"></div>`, `<section class="view" id="relay"`)
	if !strings.Contains(Page, `offlineBox=$('#offlineBox')`) {
		t.Errorf("脚本没有缓存 #offlineBox 节点")
	}
	// 折叠区样式必须存在（区头可点击 + 宽屏/窄屏都撑满一行）。
	for _, want := range []string{`.offline-group{`, `.offline-head{`, `.offline-grid{`} {
		if !strings.Contains(Page, want) {
			t.Errorf("缺少折叠区样式 %q", want)
		}
	}
}
