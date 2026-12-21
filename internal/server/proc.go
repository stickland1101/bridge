package server

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/procutil"
)

// proc 是一个已启动的子进程及其三条管道。
//
// 管道由我们自己建，而不是用 cmd.StdoutPipe：后者要求"读完再 Wait"，
// 而 Wait 会关掉读端——旧的 exec 实现先 Wait 再读，尾部输出因此偶发丢失。
// 自己持有读端后，Wait 与读取互不相干，读到 EOF 才算输出结束。
type proc struct {
	cmd    *exec.Cmd
	pid    int
	stdin  *os.File // 写端
	stdout *os.File // 读端
	stderr *os.File // 读端
}

func startProc(argv []string, cwd string, env []string) (*proc, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return nil, err
	}

	cmd := newProcCommand(argv)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	// 独立进程组/Job Object：回收时能连子孙一起收掉，避免留下孤儿进程。
	// newProcCommand 可能已经写入平台专属的 SysProcAttr（Windows .cmd 的
	// 原始 CmdLine），Apply 在设置平台属性的同时保留它。
	procutil.ApplyChildSysProcAttr(cmd, false)

	err = cmd.Start()
	if err == nil {
		// Windows: 放进 kill-on-close Job Object；其它平台 no-op。
		procutil.AttachJob(cmd)
	}
	// 子进程一侧的端点在父进程里必须关掉，否则永远读不到 EOF。
	inR.Close()
	outW.Close()
	errW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		errR.Close()
		return nil, err
	}
	return &proc{cmd: cmd, pid: cmd.Process.Pid, stdin: inW, stdout: outR, stderr: errR}, nil
}

// 进程退出后，输出管道可能仍被孙进程（后台任务、daemon 化的子进程）握着，
// 永远等不到 EOF。退出后最多再等 exitDrainGrace；到点后做一次短暂的收尾
// 读取（管道里已有的数据不能丢），然后放弃。
const (
	exitDrainGrace = 2 * time.Second
	drainQuiet     = 50 * time.Millisecond
	drainMaxBytes  = 1 << 20
)

// expireAfterExit 在进程退出后调用，给仍在阻塞的 pumpPipe 设置最后期限。
func (p *proc) expireAfterExit() {
	dl := time.Now().Add(exitDrainGrace)
	_ = p.stdout.SetReadDeadline(dl)
	_ = p.stderr.SetReadDeadline(dl)
}

// pumpPipe 把 r 读到 EOF，每块数据交给 sink（sink 可以阻塞以施加背压），最后关闭 r。
//
// sink 收到的切片只在调用期间有效。
func pumpPipe(r *os.File, sink func([]byte)) {
	defer r.Close()
	buf := make([]byte, 32<<10)
	draining, drained := false, 0
	for {
		n, err := r.Read(buf)
		if n > 0 {
			sink(buf[:n])
			if draining {
				if drained += n; drained >= drainMaxBytes {
					return
				}
				_ = r.SetReadDeadline(time.Now().Add(drainQuiet))
			}
		}
		if err == nil {
			continue
		}
		if errors.Is(err, os.ErrDeadlineExceeded) && !draining {
			// 期限到了。可能是真的没数据（孙进程握着管道），也可能是我们一直
			// 卡在 sink 里、管道里其实还有货。进入收尾：读到安静为止。
			draining = true
			_ = r.SetReadDeadline(time.Now().Add(drainQuiet))
			continue
		}
		return
	}
}

// terminateGroup 先礼后兵地终止整个进程组：SIGTERM 让 timeout/python/tail
// 有机会 flush 并自己收尾，宽限期内正常退出就不再升级；超时仍存活才 SIGKILL。
//
// 直接 SIGKILL 整组的话，tail 来不及吐出缓冲的末尾行，上游也被拦腰截断，
// 用户侧看到的就是 "Command aborted"。
func terminateGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	// 组里还有活跃子进程 = 正在跑的长管道命令，多给点时间 flush。
	grace := 2 * time.Second
	if groupIsActive(pgid) {
		grace = 5 * time.Second
	}
	_ = procutil.SignalGroup(pgid, syscall.SIGTERM)
	go func() {
		time.Sleep(grace)
		if groupAlive(pgid) {
			_ = procutil.SignalGroup(pgid, syscall.SIGKILL)
		}
	}()
}

func signalByName(name string) syscall.Signal {
	switch name {
	case "TERM", "SIGTERM":
		return syscall.SIGTERM
	case "INT", "SIGINT":
		return syscall.SIGINT
	case "KILL", "SIGKILL":
		return syscall.SIGKILL
	case "HUP", "SIGHUP":
		return syscall.SIGHUP
	}
	return 0
}
