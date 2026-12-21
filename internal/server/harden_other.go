//go:build !linux

package server

// HardenNoDump 在非 Linux 平台是空操作：/proc 不可用，也没有 PR_SET_DUMPABLE。
func HardenNoDump() error { return nil }
