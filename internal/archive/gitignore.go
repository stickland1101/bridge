// Package archive 提供 tar.gz 打包/解包，服务端与客户端共用。
package archive

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Gitignore 是解析后的 .gitignore 规则集。
//
// 语义按 gitignore 惯例（覆盖常用情况）：
//   - 空行与 `#` 注释行跳过；行尾未转义的空格忽略；
//   - `!` 取反，后出现的规则覆盖前面的；
//   - 末尾 `/` 只匹配目录；
//   - `*` 不跨 `/`，`**` 跨目录，`?` 匹配单个非 `/` 字符，`[...]` 为字符组；
//   - 不含 `/` 的模式匹配任意层级的同名路径；含 `/` 的模式相对 .gitignore 所在目录锚定；
//   - 命中目录的规则会连带忽略其下所有内容。
//
// 只读被同步目录根的 .gitignore，不做嵌套子目录 .gitignore 的级联。
// .gitignore 本身不被排除（它是源码的一部分，除非规则明确写了它）。
type Gitignore struct {
	patterns []gitPattern
}

type gitPattern struct {
	negate  bool
	dirOnly bool
	re      *regexp.Regexp
}

// LoadGitignore 读 dir/.gitignore 并解析。
// 文件不存在、读失败或解析后无有效规则时返回 nil，调用方退回仅 SkipDirs
// 的行为（fail-open：宁可多同步，不因一条坏规则丢文件；已知的敏感名
// .dev.vars/.secrets 与大目录 .wrangler 由 SkipDirs 硬编码兜底）。
func LoadGitignore(dir string) *Gitignore {
	f, err := os.Open(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return nil
	}
	defer f.Close()
	g, err := ParseGitignore(f)
	if err != nil || len(g.patterns) == 0 {
		return nil
	}
	return g
}

// ParseGitignore 解析 .gitignore 内容。
// 无法编译的单条规则（如未闭合的 `[` 按字面处理）会被跳过，
// 不会导致整个 .gitignore 失效；只有读取错误（如超长行）才返回 error。
func ParseGitignore(r io.Reader) (*Gitignore, error) {
	g := &Gitignore{}
	sc := bufio.NewScanner(r)
	// .gitignore 行通常很短；放宽到 1MB 以防极长行导致 Scanner 提前停。
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		line = trimTrailingSpaces(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p, ok := compilePattern(line)
		if !ok {
			continue
		}
		g.patterns = append(g.patterns, p)
	}
	return g, sc.Err()
}

// Match 判断相对路径 rel（斜杠分隔、相对 .gitignore 所在目录）是否被忽略。
// isDir 表示 rel 本身是不是目录。g 为 nil 时永远返回 false。
func (g *Gitignore) Match(rel string, isDir bool) bool {
	if g == nil || len(g.patterns) == 0 {
		return false
	}
	ignored := false
	for _, p := range g.patterns {
		if p.match(rel, isDir) {
			ignored = !p.negate
		}
	}
	return ignored
}

// match：规则是否命中 rel 本身，或命中 rel 的任一祖先目录。
// 祖先目录命中即整棵子树被忽略（git 行为：忽略目录则忽略其下所有内容）。
func (p gitPattern) match(rel string, isDir bool) bool {
	if !p.dirOnly || isDir {
		if p.re.MatchString(rel) {
			return true
		}
	}
	for i := len(rel) - 1; i > 0; i-- {
		if rel[i] == '/' && p.re.MatchString(rel[:i]) {
			return true
		}
	}
	return false
}

// trimTrailingSpaces 去掉行尾未转义的空格（git 规则：
// 行尾空格忽略，除非用反斜杠转义；`\\` 本身被转义时空格仍算未转义）。
func trimTrailingSpaces(s string) string {
	for len(s) > 0 && s[len(s)-1] == ' ' {
		n := 0
		for i := len(s) - 2; i >= 0 && s[i] == '\\'; i-- {
			n++
		}
		if n%2 == 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

func compilePattern(line string) (gitPattern, bool) {
	p := gitPattern{}
	// 行首 `\!` / `\#` 是转义后的字面 `!` / `#`，不是取反或注释。
	if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
		line = line[1:]
	} else if strings.HasPrefix(line, "!") {
		p.negate = true
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		p.dirOnly = true
		line = strings.TrimSuffix(line, "/")
	}
	if line == "" {
		return p, false
	}
	anchored := false
	if strings.HasPrefix(line, "/") {
		anchored = true
		line = line[1:]
	} else if strings.Contains(line, "/") {
		anchored = true
	}
	if line == "" {
		return p, false
	}
	re, err := patternToRegexp(line, anchored)
	if err != nil {
		return p, false
	}
	p.re = re
	return p, true
}

// patternToRegexp 把一条 gitignore 模式转成全路径匹配的正则。
// 边界说明：不成组件的 `**`（如 `a**`）git 视为非法，这里按单个 `*` 近似；
// 孤立的 `**`（整条模式就是 `**`）匹配一切。
func patternToRegexp(pat string, anchored bool) (*regexp.Regexp, error) {
	if pat == "**" {
		return regexp.Compile("^.*$")
	}
	var b strings.Builder
	b.WriteString("^")
	if !anchored {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(pat); {
		c := pat[i]
		// 末尾 `/**`：匹配该目录本身及以下所有内容。
		if c == '/' && i+3 == len(pat) && pat[i+1] == '*' && pat[i+2] == '*' {
			b.WriteString("(/.*)?")
			i += 3
			continue
		}
		switch c {
		case '*':
			if i+1 < len(pat) && pat[i+1] == '*' {
				if i+2 < len(pat) && pat[i+2] == '/' {
					// `**/`：零个或多个目录层级。
					b.WriteString("(?:.*/)?")
					i += 3
				} else {
					// 不成组件的 `**` 按单个 `*` 处理。
					b.WriteString("[^/]*")
					i += 2
				}
			} else {
				b.WriteString("[^/]*")
				i++
			}
		case '?':
			b.WriteString("[^/]")
			i++
		case '[':
			j := i + 1
			if j < len(pat) && (pat[j] == '!' || pat[j] == '^') {
				j++
			}
			if j < len(pat) && pat[j] == ']' {
				j++
			}
			for j < len(pat) && pat[j] != ']' {
				j++
			}
			if j >= len(pat) {
				// 未闭合的 `[` 按字面处理。
				b.WriteString("\\[")
				i++
			} else {
				cls := pat[i+1 : j]
				cls = strings.ReplaceAll(cls, "\\", "\\\\")
				if strings.HasPrefix(cls, "!") {
					cls = "^" + cls[1:]
				}
				b.WriteString("[" + cls + "]")
				i = j + 1
			}
		case '\\':
			if i+1 < len(pat) {
				b.WriteString(regexp.QuoteMeta(string(pat[i+1])))
				i += 2
			} else {
				b.WriteString("\\\\")
				i++
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
			i++
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
