package sessionfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
)

// 本文件实现基于「行游标 + 内容 hash」的会话文件增量同步（设计文档 §5）。
//
// pi 会话文件是 JSONL append-only：本地与远端通常是同一 session 的不同长度版本。
// 但第一行 header 的 cwd 字段在控制面/执行端不同（RewriteHeaderCwd 会改写），
// 因此比较时把 header 规范化为仅 session id，避免 cwd 差异误判为分叉。
//
// 网络传输由 shim 负责；这里只做「给定两份内容，判断关系并给出合并结果」的纯逻辑。

// MergeAction 描述两份会话文件的关系。
type MergeAction string

const (
	MergeEqual       MergeAction = "equal"        // 完全一致，无需同步
	MergeLocalNewer  MergeAction = "local_newer"  // 本地是远端前缀且更长 -> 应 push local
	MergeRemoteNewer MergeAction = "remote_newer" // 远端是本地前缀且更长 -> 应 pull remote
	MergeDiverged    MergeAction = "diverged"     // 真并发分叉：已按共同前缀合并两侧追加
	MergeConflict    MergeAction = "conflict"     // 不同 session id，禁止合并
)

// MergeResult 是合并结论。
type MergeResult struct {
	Action     MergeAction
	Merged     []byte // 建议的最终内容（conflict 时为 nil）
	LocalTail  []byte // 本地相对共同前缀的追加（diverged 时供审计）
	RemoteTail []byte // 远端相对共同前缀的追加（diverged 时供审计）
	Lines      int    // merged 的行数
}

// Cursor 是一份内容的轻量指纹：行数 + 内容 hash（header 规范化后）。
type Cursor struct {
	Lines int
	Hash  string
}

// ComputeCursor 计算内容指纹。
func ComputeCursor(data []byte) Cursor {
	lines := splitAllLines(data)
	var buf bytes.Buffer
	for i, ln := range lines {
		if i == 0 {
			buf.Write(normalizeHeader(ln))
		} else {
			buf.Write(bytes.TrimSuffix(ln, []byte("\r")))
		}
		buf.WriteByte('\n')
	}
	sum := sha256.Sum256(buf.Bytes())
	return Cursor{Lines: len(lines), Hash: hex.EncodeToString(sum[:])}
}

// MergeJSONL 合并本地与远端两份会话内容。
//
// 规则：
//  1. header session id 不同 -> conflict（绝不混并两个会话）；
//  2. 一方是另一方的前缀 -> 取更长的（无冲突增量）；
//  3. 真分叉 -> 共同前缀 + 本地追加 + 远端追加，并标记 diverged 供告警/审计。
func MergeJSONL(local, remote []byte) MergeResult {
	ll := splitAllLines(local)
	rl := splitAllLines(remote)

	if len(ll) == 0 && len(rl) == 0 {
		return MergeResult{Action: MergeEqual, Merged: []byte{}}
	}
	// header id 校验。
	if len(ll) > 0 && len(rl) > 0 {
		lid, rid := HeaderID(ll[0]), HeaderID(rl[0])
		if lid != "" && rid != "" && lid != rid {
			return MergeResult{Action: MergeConflict}
		}
	}

	// 找最长公共前缀（header 用规范化形式比较）。
	common := 0
	n := len(ll)
	if len(rl) < n {
		n = len(rl)
	}
	for i := 0; i < n; i++ {
		var a, b []byte
		if i == 0 {
			a, b = normalizeHeader(ll[0]), normalizeHeader(rl[0])
		} else {
			a, b = bytes.TrimSuffix(ll[i], []byte("\r")), bytes.TrimSuffix(rl[i], []byte("\r"))
		}
		if !bytes.Equal(a, b) {
			break
		}
		common++
	}

	// 一方是另一方前缀。
	if common == len(ll) && common == len(rl) {
		return MergeResult{Action: MergeEqual, Merged: joinLines(ll), Lines: len(ll)}
	}
	if common == len(rl) { // 远端是本地前缀，本地更长
		return MergeResult{Action: MergeLocalNewer, Merged: joinLines(ll), Lines: len(ll)}
	}
	if common == len(ll) { // 本地是远端前缀，远端更长
		return MergeResult{Action: MergeRemoteNewer, Merged: joinLines(rl), Lines: len(rl)}
	}

	// 真分叉：共同前缀 + 本地尾 + 远端尾。
	// 保留 header 用本地版本（id 相同，cwd 由调用方 RewriteHeaderCwd 修正）。
	out := make([][]byte, 0, len(ll)+len(rl)-common)
	out = append(out, ll[:common]...)
	out = append(out, ll[common:]...)
	out = append(out, rl[common:]...)
	localTail := joinLines(ll[common:])
	remoteTail := joinLines(rl[common:])
	return MergeResult{
		Action:     MergeDiverged,
		Merged:     joinLines(out),
		LocalTail:  localTail,
		RemoteTail: remoteTail,
		Lines:      len(out),
	}
}

// normalizeHeader 把 header 行规范化为仅 session id，屏蔽 cwd 差异。
func normalizeHeader(line []byte) []byte {
	h, ok := ReadHeader(line)
	if !ok {
		return bytes.TrimSuffix(line, []byte("\r"))
	}
	return []byte("session:" + h.ID)
}

// splitAllLines 把内容按 \n 拆成行（丢弃末尾空项）。
func splitAllLines(data []byte) [][]byte {
	if len(data) == 0 {
		return nil
	}
	parts := bytes.Split(data, []byte("\n"))
	if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	return parts
}

func joinLines(lines [][]byte) []byte {
	var buf bytes.Buffer
	for _, ln := range lines {
		buf.Write(ln)
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}
