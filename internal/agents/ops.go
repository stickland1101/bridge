package agents

// agent 操作意向队列：~/.local/state/bridge/agent-ops.jsonl。
//
// 交互模型（沿用 dash 已有「面板写文件、守护进程读」的先例）：
//   - dash 面板不直接调 codeg API，也不执行任何 reconcile/apply 逻辑；
//     所有写操作（创建/加载/卸载/清理/设常驻）都以一条 Op 记录追加进本文件。
//   - 通用层的 `bridge agent reconcile`（cron 每分钟）按序消费队列、执行、写回结果。
//   - CLI 与前端共用同一后端实现（同一份 Op schema + 同一个队文件）。
//
// 本文件只定义 schema 与追加/读取原语；消费/执行循环是通用层的职责，这里不实现。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// OpKind 是操作类型。与设计 §六「创建/加载/卸载/清理/设常驻」一一对应。
type OpKind string

const (
	// OpCreate 走完整自动创建流水线（探环境→装 adapter→配认证→渲染 spec→注册→冒烟→登记）。
	OpCreate OpKind = "create"
	// OpLoad 装载已登记 agent（save + 核对 + 冒烟）。
	OpLoad OpKind = "load"
	// OpUnload 卸载（守卫活会话 → delete → 核对消失 → spec 归档）。
	OpUnload OpKind = "unload"
	// OpPurge 清理（在 unload 基础上必要时清本地缓存/远端产物）。
	OpPurge OpKind = "purge"
	// OpResident 设置常驻标记（写 manifest 的 resident 字段）。
	OpResident OpKind = "resident"
)

// OpStatus 是一条 op 的执行状态。dash 只写 pending；后续状态由消费方写回。
type OpStatus string

const (
	OpPending OpStatus = "pending" // 已入队，等 reconcile 消费
	OpRunning OpStatus = "running" // 消费中
	OpDone    OpStatus = "done"    // 成功
	OpFailed  OpStatus = "failed"  // 失败（Error 有内容）
)

// ValidOpKind 报告 kind 是否是已知操作。
func ValidOpKind(k OpKind) bool {
	switch k {
	case OpCreate, OpLoad, OpUnload, OpPurge, OpResident:
		return true
	}
	return false
}

// Op 是意向队列里的一条记录（JSONL 一行一个）。
//
// 字段说明：
//   - ID：单调递增的去重 id（毫秒时间戳+序号），消费方幂等用。
//   - Kind：操作类型，见 OpKind。
//   - RegistryID：目标 agent，如 codebuddy-remote。
//   - Actor：操作人（dash 传入登录用户名），审计留痕用。
//   - TS：入队时间（unix 秒）。
//   - Args：操作参数（如 resident 的 true/false、unload 的 --purge），自由键值。
//   - TRACE：可选的追踪 id，便于与日志/result 对齐。
//   - Status/Error/Result/UpdatedAt：初值为 pending，由消费方写回执行结果；
//     dash 只读它们轮询进度，绝不自己写回。
type Op struct {
	ID         string         `json:"id"`
	Kind       OpKind         `json:"kind"`
	RegistryID string         `json:"registry_id"`
	Actor      string         `json:"actor"`
	TS         int64          `json:"ts"`
	Args       map[string]any `json:"args,omitempty"`
	Trace      string         `json:"trace,omitempty"`
	Status     OpStatus       `json:"status"`
	Error      string         `json:"error,omitempty"`
	Result     string         `json:"result,omitempty"`
	UpdatedAt  int64          `json:"updated_at,omitempty"`
}

// DefaultOpsPath 返回意向队列默认路径（~/.local/state/bridge/agent-ops.jsonl）。
func DefaultOpsPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "agent-ops.jsonl")
}

// opSeq 保证同进程内连续入队时 id 唯一（不同进程靠毫秒+随机前缀兜底）。
var (
	opMu  sync.Mutex
	opSeq uint64
)

// newOpID 生成一个去重 id：毫秒时间戳 + 进程内序号。
func newOpID(now time.Time) string {
	opMu.Lock()
	opSeq++
	n := opSeq
	opMu.Unlock()
	return fmt.Sprintf("%d-%d", now.UnixMilli(), n)
}

// AppendOp 把一条操作追加到 JSONL 队列（0600，append-only），返回补全后的记录。
// kind 非法、registryId 为空都直接拒绝：宁可不入队，也不写一条无法执行的脏记录。
func AppendOp(path string, op Op) (Op, error) {
	if path == "" {
		return op, fmt.Errorf("ops 路径为空")
	}
	if !ValidOpKind(op.Kind) {
		return op, fmt.Errorf("非法操作类型 %q", op.Kind)
	}
	if op.RegistryID == "" {
		return op, fmt.Errorf("缺少 registry_id")
	}
	now := time.Now()
	if op.TS == 0 {
		op.TS = now.Unix()
	}
	if op.ID == "" {
		op.ID = newOpID(now)
	}
	if op.Status == "" {
		op.Status = OpPending
	}
	if op.Args == nil {
		op.Args = map[string]any{}
	}
	raw, err := json.Marshal(op)
	if err != nil {
		return op, fmt.Errorf("序列化操作: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return op, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return op, fmt.Errorf("打开队列 %s: %w", path, err)
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return op, fmt.Errorf("写队列 %s: %w", path, err)
	}
	return op, nil
}

// ReadOps 读取队列里最近 n 条记录（按文件顺序，即入队顺序；n<=0 表示全部）。
// 损坏的行跳过而不报错：队列是 append-only 的，一行坏掉不该让整页读不出来。
func ReadOps(path string, n int) ([]Op, error) {
	if path == "" {
		return []Op{}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Op{}, nil
		}
		return nil, fmt.Errorf("读取队列 %s: %w", path, err)
	}
	defer f.Close()
	all := make([]Op, 0, 64)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var op Op
		if err := json.Unmarshal(line, &op); err != nil {
			continue
		}
		all = append(all, op)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("扫描队列 %s: %w", path, err)
	}
	if n > 0 && len(all) > n {
		all = all[len(all)-n:]
	}
	// 新的在前，方便页面直接渲染“最近操作”。
	out := make([]Op, len(all))
	for i, op := range all {
		out[len(all)-1-i] = op
	}
	return out, nil
}

// UpdateOpStatus 按 id 把一条 op 的 status/result/error/updated_at 写回 JSONL。
//
// 语义与安全边界：
//   - 只改 id 匹配的那一行（同 id 出现多次时全部更新，天然幂等）；
//   - 其他行按原字节保留，包括无法解析的坏行——队列是 append-only 审计留痕，
//     消费方没有资格丢弃或重排别人的记录；
//   - 先写同目录临时文件再 rename，读者永远看到完整文件；
//   - 文件不存在视为无操作（返回 found=false, err=nil），与 ReadOps 的语义一致。
//
// 并发说明：dash 只追加、reconcile 只改写；读取与 rename 之间若恰好有一次追加，
// 那一条会落进被 rename 替换掉的旧 inode 里。当前部署是单消费者 + 每分钟一次，
// 这个窗口可以接受；若将来有多个写者，需要换成文件锁 + 原地改写。
func UpdateOpStatus(path, id string, status OpStatus, result, errMsg string) (found bool, err error) {
	if path == "" {
		return false, fmt.Errorf("ops 路径为空")
	}
	if id == "" {
		return false, fmt.Errorf("op id 为空")
	}
	if status == "" {
		return false, fmt.Errorf("op 状态为空")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("读取队列 %s: %w", path, err)
	}

	lines := bytes.Split(raw, []byte("\n"))
	now := time.Now().Unix()
	for i, line := range lines {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var op Op
		if err := json.Unmarshal(trimmed, &op); err != nil {
			continue
		}
		if op.ID != id {
			continue
		}
		op.Status = status
		op.Result = result
		op.Error = errMsg
		op.UpdatedAt = now
		updated, err := json.Marshal(op)
		if err != nil {
			return false, fmt.Errorf("序列化 op %s: %w", id, err)
		}
		lines[i] = updated
		found = true
	}
	if !found {
		return false, nil
	}
	if err := writeOpsAtomic(path, lines); err != nil {
		return false, err
	}
	return true, nil
}

// writeOpsAtomic 把按 '\n' 切开的原始行原子写回 path。
// 用 Split/Join 而不是逐行 Marshal，是为了让未命中的行连行尾空白都保持原样。
func writeOpsAtomic(path string, lines [][]byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agent-ops-*.jsonl")
	if err != nil {
		return fmt.Errorf("创建临时队列文件: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	w := bufio.NewWriter(tmp)
	for i, line := range lines {
		if i > 0 {
			if err := w.WriteByte('\n'); err != nil {
				tmp.Close()
				return err
			}
		}
		if _, err := w.Write(line); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("替换队列 %s: %w", path, err)
	}
	return nil
}
