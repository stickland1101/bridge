//go:build !windows

package main

import "os"

func defaultRootsFlag() string { return "/work,/tmp" }

func defaultChildHomeFlag() string { return os.TempDir() }

// defaultAgentWorkDir 是远端 agent 产物的默认根（清单里的 adapter 路径）。
func defaultAgentWorkDir() string { return "/work" }
