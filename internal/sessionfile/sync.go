package sessionfile

// 本文件实现「控制面会话仓」的增量拉取：
//
//   - 远端 pi 会话文件是 append-only 的 JSONL，一次同步只需要传 offset 之后
//     新增的字节（client.GetFileFrom / /v1/fs/file?offset=N）；
//   - 合并结论复用 cursor.go 的 MergeJSONL（前缀关系、真分叉、session id
//     冲突），因此不会出现「两边都在写」时把一份会话覆盖成另一份；
//   - header 的 cwd 在控制面与执行端不同（同一个会话在两个路径下跑过），
//     写回本地前统一改写成控制面 cwd（RewriteHeaderCwd），内容行原样保留。
//
// 网络由调用方注入（RemoteReader），本文件只做纯逻辑 + 本地落盘，便于单测。

import (
	"bytes"
	"context"
	"fmt"
	"os"
)

// RemoteReader 是增量拉取远端会话文件所需的最小接口。
//
// client.Client 的 GetFileFrom/GetFile 已满足该形状（supported=false 表示
// 执行端没有 /v1/fs/file 端点，只能整文件拉）。
type RemoteReader interface {
	ReadFrom(ctx context.Context, path string, off int64) (data []byte, supported bool, err error)
	ReadAll(ctx context.Context, path string) (data []byte, err error)
}

// PullResult 是一次增量同步的结论（供日志/任务记录使用）。
type PullResult struct {
	Action   MergeAction // 本次合并结论（no_new 时为空）
	Lines    int         // 合并后本地的总行数
	NewBytes int         // 本次实际从远端新增传输的字节数
	Wrote    bool        // 是否写回本地会话仓
	Offset   int64       // 同步后远端偏移（下一轮从这里继续）
	Cursor   Cursor      // 同步后的远端内容指纹
}

// Puller 是单个会话文件的增量同步游标。
//
// 同一个 Puller 跨周期复用：offset 只在完整行边界推进，remote 保留已拉取的
// 远端内容用于 MergeJSONL；Reset 后从 0 重新拉（远端文件被重写/会话切换）。
// 并发调用由调用方串行化（acp-remote 的 sync worker 持有互斥）。
type Puller struct {
	// LocalPath 是控制面会话仓里的目标文件。
	LocalPath string
	// LocalCwd 是写回本地时 header 应该写的控制面 cwd。
	LocalCwd string
	// MaxBytes 限制单次增量拉取的字节数（0=64MB，防异常文件吃满内存）。
	MaxBytes int64

	off    int64
	remote []byte
}

// Reset 清空游标，下一轮从头拉取。
func (p *Puller) Reset() {
	p.off = 0
	p.remote = nil
}

// Offset 返回当前远端偏移（已同步到的字节数）。
func (p *Puller) Offset() int64 { return p.off }

// RemoteContent 返回已拉取的远端内容副本（只读语义：返回拷贝）。
func (p *Puller) RemoteContent() []byte {
	out := make([]byte, len(p.remote))
	copy(out, p.remote)
	return out
}

func (p *Puller) maxBytes() int64 {
	if p.MaxBytes > 0 {
		return p.MaxBytes
	}
	return 64 << 20
}

// Pull 从远端拉一次增量并合并进本地会话仓。
//
// 没有新内容时返回 Action=""、Wrote=false、err=nil（正常空转，调用方不该
// 把它当失败）。远端文件尚不存在时同样按空转处理：pi 建会话之前没有文件，
// 首个周期落空是常态。
func (p *Puller) Pull(ctx context.Context, rr RemoteReader, remotePath string) (PullResult, error) {
	if p.LocalPath == "" {
		return PullResult{}, fmt.Errorf("sessionfile: 空的本地会话路径")
	}
	if remotePath == "" {
		return PullResult{}, fmt.Errorf("sessionfile: 空的远端会话路径")
	}
	res := PullResult{Offset: p.off}

	chunk, err := p.readNew(ctx, rr, remotePath)
	if err != nil {
		return res, err
	}
	if len(chunk) == 0 {
		// 没有新增。本地文件缺失时（例如控制面刚重启）仍要写一份。
		local, lerr := os.ReadFile(p.LocalPath)
		if lerr == nil && len(local) > 0 {
			res.Lines = LineCount(local)
			res.Offset = p.off
			res.Cursor = ComputeCursor(p.remote)
			return res, nil
		}
		if len(p.remote) == 0 {
			return res, nil
		}
		return p.merge(local, res)
	}

	// 只消费到最后一个完整行：pi 正在写的半行留到下一轮，避免把残行写进
	// 控制面会话仓（pi 遇到不完整的 JSONL 行会判会话文件损坏）。
	if n := bytes.LastIndexByte(chunk, '\n'); n >= 0 {
		chunk = chunk[:n+1]
	} else {
		return res, nil
	}
	if int64(len(p.remote))+int64(len(chunk)) > p.maxBytes() {
		return res, fmt.Errorf("sessionfile: 会话文件超过增量上限 %d 字节", p.maxBytes())
	}
	p.remote = append(p.remote, chunk...)
	p.off += int64(len(chunk))
	res.NewBytes = len(chunk)
	res.Offset = p.off

	local, lerr := os.ReadFile(p.LocalPath)
	if lerr != nil {
		local = nil // 本地还没有副本（或读失败）：按空内容合并，远端整份写入
	}
	return p.merge(local, res)
}

func (p *Puller) readNew(ctx context.Context, rr RemoteReader, remotePath string) ([]byte, error) {
	if rr == nil {
		return nil, fmt.Errorf("sessionfile: nil RemoteReader")
	}
	data, supported, err := rr.ReadFrom(ctx, remotePath, p.off)
	if err != nil {
		return nil, err
	}
	if !supported {
		// 旧执行端没有单文件端点：整份拉，游标归零后按整份内容继续增量。
		all, rerr := rr.ReadAll(ctx, remotePath)
		if rerr != nil {
			return nil, rerr
		}
		p.off = 0
		p.remote = nil
		return all, nil
	}
	return data, nil
}

func (p *Puller) merge(local []byte, res PullResult) (PullResult, error) {
	m := MergeJSONL(local, p.remote)
	res.Action = m.Action
	res.Lines = m.Lines
	res.Cursor = ComputeCursor(p.remote)
	res.Offset = p.off
	switch m.Action {
	case MergeEqual, MergeLocalNewer:
		// 本地已是远端前缀或两者一致：不需要写。
		return res, nil
	case MergeRemoteNewer, MergeDiverged:
		payload := m.Merged
		if rewritten, ok := RewriteHeaderCwd(payload, p.LocalCwd); ok {
			payload = rewritten
		}
		if _, repaired, ok := Sanitize(payload); !ok {
			return res, fmt.Errorf("sessionfile: 拉回的会话内容不可用（%d 字节）", len(payload))
		} else if repaired {
			fixed, _, _ := Sanitize(payload)
			payload = fixed
		}
		if err := WriteLocal(p.LocalPath, payload); err != nil {
			return res, err
		}
		res.Wrote = true
		return res, nil
	case MergeConflict:
		return res, nil
	}
	return res, nil
}

// ForPush 返回可写回远端的内容（迁移时用），remoteCwd 是目标执行端的 cwd。
//
// 优先用本地会话仓（它包含控制面侧的全部已知行；本地不存在时用已拉取的
// 远端内容）。内容先过 Sanitize：pi 收到非法 JSONL 会直接 code=1 退出，
// 迁移反而会把会话判死。
func (p *Puller) ForPush(remoteCwd string) ([]byte, bool) {
	payload := p.RemoteContent()
	if local, err := os.ReadFile(p.LocalPath); err == nil && len(local) > 0 {
		payload = local
	}
	if len(payload) == 0 {
		return nil, false
	}
	fixed, _, ok := Sanitize(payload)
	if !ok {
		return nil, false
	}
	if rewritten, ok := RewriteHeaderCwd(fixed, remoteCwd); ok {
		fixed = rewritten
	}
	return fixed, true
}
