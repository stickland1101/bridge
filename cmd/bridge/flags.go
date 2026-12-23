package main

// normalizeBoolFlags 把 `-session true` 改写成 `-session=true`。
//
// Go 的 flag 包对布尔旗标只认 `-flag` 与 `-flag=value`；写成 `-session true`
// 时 "true" 会被当成第一个位置参数，**它后面的所有旗标都被静默丢掉**。
// 线上脚本和文档里大量存在这种写法，表现为「配了 -read-only 却没生效」
// 这类莫名其妙的问题，因此在解析前统一归一化。
func normalizeBoolFlags(args []string) []string {
	boolFlags := map[string]bool{
		"-session": true, "--session": true,
		"-read-only": true, "--read-only": true,
		"-relay-detach-drain": true, "--relay-detach-drain": true,
		"-v": true, "--v": true,
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if boolFlags[a] && i+1 < len(args) && (args[i+1] == "true" || args[i+1] == "false") {
			out = append(out, a+"="+args[i+1])
			i++
			continue
		}
		out = append(out, a)
	}
	return out
}
