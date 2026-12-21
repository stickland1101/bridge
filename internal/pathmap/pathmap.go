// Package pathmap 处理控制面与执行面之间的路径映射。
//
// 为什么必需：执行端只允许在 /work 下写，而控制面的工作目录可能是任意路径。
// 没有映射，远端会直接拒绝或写到错误位置。
//
// 规则按前缀长度降序匹配，保证 /a/b 优先于 /a。
package pathmap

import (
	"sort"
	"strings"
)

// isWindowsPath 判断 p 是否是 Windows 盘符/UNC 路径。控制面是 Linux，但
// path_map 的目标可以指向 Windows 执行端（C:\work），拼接时必须用 "\\"，
// 否则会出现 C:\work/sub 这种混合分隔符（Windows 大多能忍，但日志/比较很难看）。
func isWindowsPath(p string) bool {
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))
}

func joinMapped(base, rest string) string {
	if rest == "" {
		return base
	}
	if isWindowsPath(base) {
		return strings.TrimRight(base, `\/`) + `\` + strings.ReplaceAll(rest, "/", `\`)
	}
	return strings.TrimSuffix(base, "/") + "/" + strings.TrimPrefix(rest, "/")
}

// Map 把本地路径转成远端路径；无匹配则原样返回。
func Map(p string, rules map[string]string) string {
	if len(rules) == 0 {
		return p
	}
	keys := make([]string, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, from := range keys {
		to := rules[from]
		if p == from {
			return to
		}
		if strings.HasPrefix(p, from+"/") {
			return joinMapped(to, strings.TrimPrefix(p[len(from):], "/"))
		}
	}
	return p
}

// Reverse 把远端路径还原成本地路径，用于 pull。
func Reverse(p string, rules map[string]string) string {
	if len(rules) == 0 {
		return p
	}
	type pair struct{ to, from string }
	ps := make([]pair, 0, len(rules))
	for from, to := range rules {
		ps = append(ps, pair{to: to, from: from})
	}
	sort.Slice(ps, func(i, j int) bool { return len(ps[i].to) > len(ps[j].to) })
	for _, x := range ps {
		if p == x.to {
			return x.from
		}
		// 与 Map 对称：目标尾部 "/" 先去掉再做前缀匹配，否则
		// to+"/" 会变成 "/work/data//"，带尾部 "/" 的规则永远匹配不上前缀，
		// Reverse(Map("/data/a.txt")) 会错走到 /work 规则。精确匹配仍用
		// 原始 to（"/work/data/" 精确命中时返回 "/data"，见测试）。
		to := strings.TrimSuffix(x.to, "/")
		sep := "/"
		if isWindowsPath(to) {
			to = strings.TrimRight(to, `\/`)
			sep = `\`
		}
		if strings.HasPrefix(p, to+sep) {
			rest := strings.TrimPrefix(p[len(to):], sep)
			if sep == `\` {
				rest = strings.ReplaceAll(rest, `\`, "/")
			}
			return joinMapped(x.from, rest)
		}
	}
	return p
}
