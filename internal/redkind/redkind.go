// Package redkind: 红测分类器 Go 候选 (tdd-rigor-2-redkind, 移植 redkind.py).
// kind: assertion|compile|env|green|unknown; 仅 assertion 可冻结.
// 优先级 green(rc0) > compile > env > assertion > unknown.
package redkind

import "regexp"

type Result struct {
	Kind      string `json:"kind"`
	Freezable bool   `json:"freezable"`
	Reason    string `json:"reason"`
}

var rules = []struct {
	kind string
	pats []*regexp.Regexp
}{
	{"compile", compileAll(`undefined: `, `build failed`, `\[build failed\]`, `SyntaxError`, `IndentationError`, `cannot find package`, `declared and not used`, `imported and not used`, `error TS\d+`, `compilation failed`, `\[setup failed\]`)},
	{"env", compileAll(`no such file or directory`, `permission denied`, `connection refused`, `command not found`, `ModuleNotFoundError`, `ImportError`, `disk quota|no space left`, `i/o timeout`, `dial tcp`, `exec: .*executable file not found`)},
	{"assertion", compileAll(`AssertionError`, `--- FAIL`, `\bFAIL\b.*\bTest`, `assert.*==.*failed`, `expected .* got `, `RED rc=1`, `panic: test timed out.*FAIL`)},
}

func compileAll(ps ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(ps))
	for i, p := range ps {
		out[i] = regexp.MustCompile(`(?i)` + p)
	}
	return out
}

func Classify(output string, rc int) Result {
	if rc == 0 {
		return Result{"green", false, "rc=0 not red"}
	}
	for _, r := range rules {
		for _, p := range r.pats {
			if p.MatchString(output) {
				return Result{r.kind, r.kind == "assertion", "matched " + p.String()}
			}
		}
	}
	return Result{"unknown", false, "no rule matched; not freezable until classified"}
}
