package dash

import _ "embed"

// Page 是 bridge dash 的内嵌控制面板（HTML/CSS/JS 全内联，零前端工具链）。
// 内容在 page.html，go:embed 编入二进制，部署单元仍是单二进制加 token。
//
//go:embed page.html
var Page string
