//go:build !windows

package sysprobe

import (
	"os"
	"strconv"
	"strings"
)

// GroupRSSMB 返回一组进程组（pgid）里所有存活进程的常驻内存之和（MiB）。
//
// 为什么要实测而不是只用"每会话预估 MB"：agent 的真实占用差一个量级
// （空转的 pi ~60MB，带 MCP 子进程的 claude 会话 ~200-400MB，跑大编译能到 1GB+）。
// 用固定预估值要么浪费（估太大）要么 OOM（估太小）。这里一次 /proc 扫描就把
// 每个进程的 (pgrp, rss) 取出来，按会话自己的进程组求和——子孙进程也算进去，
// 因为 exec 会在同一个组里起 python/node 子进程。
//
// 读不到的进程直接跳过（并发退出是常态），只要还有一个就读到了，就返回累加值；
// 一个都没读到返回 -1，让调用方区分"0MB"和"测不到"。
func GroupRSSMB(pgids []int) int64 {
	if len(pgids) == 0 {
		return 0
	}
	want := make(map[int]bool, len(pgids))
	for _, p := range pgids {
		if p > 0 {
			want[p] = true
		}
	}
	if len(want) == 0 {
		return 0
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return -1
	}
	pageKB := int64(os.Getpagesize()) / 1024
	var totalKB int64
	seen := 0
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue // 非数字目录（self、sys 等）
		}
		pgrp, state, ok := readPgrpState(pid)
		if !ok || !want[pgrp] || state == 'Z' || state == 'X' || state == 'x' {
			continue
		}
		pages, ok := readRSSPages(pid)
		if !ok {
			continue
		}
		totalKB += pages * pageKB
		seen++
	}
	if seen == 0 {
		return -1
	}
	return totalKB / 1024
}

// SelfRSSMB 返回当前进程的常驻内存（MiB）。读不到 /proc/self/statm 时
// 返回 -1（与 GroupRSSMB 一样区分“测不到”和“0MB”）。
func SelfRSSMB() int64 {
	pages, ok := readRSSPages(os.Getpid())
	if !ok {
		return -1
	}
	return pages * int64(os.Getpagesize()) / (1 << 20)
}

// readPgrpState 从 /proc/<pid>/stat 读 (pgrp, state)。
// comm 字段可能含空格与右括号，必须从最后一个 ')' 之后切。
func readPgrpState(pid int) (pgrp int, state byte, ok bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, false
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 || end+2 >= len(s) {
		return 0, 0, false
	}
	f := strings.Fields(s[end+2:])
	if len(f) < 3 || len(f[0]) == 0 {
		return 0, 0, false
	}
	state = f[0][0]
	pgrp, err = strconv.Atoi(f[2])
	if err != nil {
		return 0, 0, false
	}
	return pgrp, state, true
}

// readRSSPages 从 /proc/<pid>/statm 读 resident 页数（第二列）。
func readRSSPages(pid int) (int64, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(raw))
	if len(f) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return pages, true
}
