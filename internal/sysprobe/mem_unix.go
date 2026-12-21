//go:build !windows

package sysprobe

// platformMemMB 在非 Windows 上不额外探测：/proc/meminfo 是唯一来源。
func platformMemMB() (totalMB, availMB int64, ok bool) { return 0, 0, false }
