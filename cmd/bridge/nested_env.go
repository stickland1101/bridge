package main

import "strings"

// nestedEnvVar 是嵌套环境变量继承的显式白名单：值为逗号分隔的变量名，
// 仅这些名字会从控制面进程继承并通过 Hello 传给执行端子进程。不设隐式
// 全量继承，避免把控制面凭据无意扩散到执行端。
const nestedEnvVar = "BRIDGE_NESTED_ENV"

// nestedEnvFrom 按白名单读取当前环境。非法名字、空值、超出上限的项丢弃；
// 白名单本身由运维/调用方显式设置。
func nestedEnvFrom(lookup func(string) string) map[string]string {
	if lookup == nil {
		return nil
	}
	raw := lookup(nestedEnvVar)
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	out := map[string]string{}
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if !validEnvName(name) {
			continue
		}
		if v := lookup(name); v != "" {
			out[name] = v
		}
		if len(out) >= 64 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}
