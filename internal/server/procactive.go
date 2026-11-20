package server

import (
	"os"
	"strconv"
	"strings"
)

// groupIsActive 判断会话根进程所在的进程组是否仍有"活的"子进程在跑。
//
// 为什么需要它：空闲回收过去只看"多久没有 WS 帧"。但 `timeout 1500 python
// ... | tail -30` 这类管道命令，上游静默跑几十分钟、下游 tail 攒到最后才吐
// 末尾 30 行——整个过程一个字节都不输出。只看消息间隔必然误杀（postmortem
// 4.6 已记录过同类 code=137 事故）。叠加"进程组是否还活着"这个判据后，
// 静默执行中的长任务不再被当成人离开。
//
// 判定口径：进程组内除会话根进程自身外，只要还有任意存活进程（过滤僵尸），
// 就认为任务仍在执行。ls /proc 得到的 stat 里 pgrp 字段 = 进程组 id；
// 会话启动用了 Setpgid:true，所以根进程 pid 就是 pgrp。
func groupIsActive(pgid int) bool {
	return groupHasLiveProc(pgid, false)
}

// groupAlive 判断进程组里是否还有任意存活进程（含根进程本身）。
// terminateGroup 的兜底用它判断是否仍需要升级到 SIGKILL。
func groupAlive(pgid int) bool {
	return groupHasLiveProc(pgid, true)
}

// groupHasLiveProc 扫描 /proc。includeRoot=false 时排除根进程自身，
// 用于"除我之外还有子进程在跑"的判据。
func groupHasLiveProc(pgid int, includeRoot bool) bool {
	if pgid <= 0 {
		return false
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return false // 非 Linux：保守认为不活跃，维持旧行为
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if !includeRoot && pid == pgid {
			continue
		}
		pgrp, state, ok := readPgrpState(pid)
		if !ok || pgrp != pgid {
			continue
		}
		if state == 'Z' || state == 'X' || state == 'x' {
			continue // 僵尸不算活
		}
		return true
	}
	return false
}

// readPgrpState 从 /proc/<pid>/stat 读 (pgrp, state)。
// comm 字段 (第二个) 用括号包裹，可能含空格和右括号，必须从最后一个 ')' 后切。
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
	// ')' 之后：state(3) ppid(4) pgrp(5) ...，Fields 后 pgrp 下标为 2。
	f := strings.Fields(s[end+2:])
	if len(f) < 3 {
		return 0, 0, false
	}
	if len(f[0]) == 0 {
		return 0, 0, false
	}
	state = f[0][0]
	pgrp, err = strconv.Atoi(f[2])
	if err != nil {
		return 0, 0, false
	}
	return pgrp, state, true
}
