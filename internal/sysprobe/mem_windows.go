//go:build windows

package sysprobe

import (
	"syscall"
	"unsafe"
)

// memoryStatusEx 与 Win32 MEMORYSTATUSEX 布局一致。x/sys/windows 目前没有
// 导出该结构，直接按文档定义，避免为此引入 cgo。
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

var procGlobalMemoryStatusEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

// platformMemMB 用 GlobalMemoryStatusEx 补上 Windows 缺失的 /proc/meminfo。
func platformMemMB() (totalMB, availMB int64, ok bool) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 0, 0, false
	}
	return int64(m.TotalPhys / (1 << 20)), int64(m.AvailPhys / (1 << 20)), true
}
