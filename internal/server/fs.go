package server

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/stickland1101/bridge/internal/archive"
)

// 文件搬运走 tar over HTTP，而不是 rsync：
//   - rsync 需要远端 shell，反向隧道执行端没有
//   - rsync 全目录扫描在小内存机器上会打满磁盘 IO
//
// tar 是流式、单次、可限流，代价是牺牲增量性——但可控。
const maxTarBytes = 2 << 30 // 2 GiB

// handleFSPut 接收 tar.gz 并解压到 dest。
func (s *Server) handleFSPut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.ReadOnly {
		http.Error(w, "read-only backend", http.StatusForbidden)
		return
	}
	dest, err := s.resolvePath(r.URL.Query().Get("dest"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n, err := extractInto(r.Body, dest)
	if err != nil {
		http.Error(w, "extract: "+err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"ok": true, "files": n, "dest": dest})
}

// extractInto 把 tar.gz 流解到 dest。
//
// dest 为空或不存在时（autopush 的前提就是这样），先解到 dest 同级的临时目录，
// 全部成功后再把顶层条目搬进 dest。这样中途 EACCES/损坏只会留下一个被删掉的
// 临时目录，dest 保持空/不存在——下一次推送不会被 Stat 的 Entries>0 挡住。
//
// 旧行为是直接就地解包：一旦半途失败，远端就留下一个“部分写入”的目录，
// 而 autopush 只在 `!Exists || Entries==0` 时推送，于是缺文件的树变成永久工作区，
// 即便后来把属主修好也不会再传。这是 2026-11-23 事故的第二个坑。
//
// dest 已有内容时保持旧的就地解包语义（覆盖式合并）：那种情况不是 autopush
// 创建的，不能用“先清空再搬”的方式改写。
func extractInto(body io.Reader, dest string) (int, error) {
	empty, err := destEmpty(dest)
	if err != nil || !empty {
		// 拿不准就当非空：宁可走旧路径，也不要动已有工作区。
		return archive.ExtractTarGz(io.LimitReader(body, maxTarBytes), dest)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".bridge-put-*")
	if err != nil {
		// 同级目录不可写（dest 是挂载点根、或父目录只读）时退回旧路径。
		return archive.ExtractTarGz(io.LimitReader(body, maxTarBytes), dest)
	}
	defer os.RemoveAll(tmp)
	n, err := archive.ExtractTarGz(io.LimitReader(body, maxTarBytes), tmp)
	if err != nil {
		return 0, err // dest 未被触碰
	}
	ents, err := os.ReadDir(tmp)
	if err != nil {
		return 0, err
	}
	for _, e := range ents {
		if err := os.Rename(filepath.Join(tmp, e.Name()), filepath.Join(dest, e.Name())); err != nil {
			return 0, fmt.Errorf("move %s: %w", e.Name(), err)
		}
	}
	return n, nil
}

// destEmpty 报告 dest 不存在或为空目录。
func destEmpty(dest string) (bool, error) {
	st, err := os.Stat(dest)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !st.IsDir() {
		return false, nil
	}
	f, err := os.Open(dest)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if _, err := f.Readdirnames(1); err == io.EOF {
		return true, nil
	} else if err != nil {
		return false, err
	}
	return false, nil
}

// handleFSGet 把 src 打包成 tar.gz 返回。
func (s *Server) handleFSGet(w http.ResponseWriter, r *http.Request) {
	src, err := s.resolvePath(r.URL.Query().Get("src"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	st, err := os.Stat(src)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if !st.IsDir() {
		http.Error(w, "src must be a directory", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Cache-Control", "no-store")
	includeGit := r.URL.Query().Get("include_git") == "1"
	if err := archive.TarGz(w, src, archive.Options{MaxFileSize: 256 << 20, IncludeGit: includeGit}); err != nil {
		logf("fs get %s: %v", src, err)
	}
}

// handleFSStat 探测远端路径状态，供控制面判断是否需要先推送。
func (s *Server) handleFSStat(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePath(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	st, err := os.Stat(p)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		writeJSON(w, map[string]any{"exists": false, "path": p})
		return
	}
	files := 0
	if st.IsDir() {
		if f, err := os.Open(p); err == nil {
			if names, err := f.Readdirnames(64); err == nil {
				files = len(names)
			}
			f.Close()
		}
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"exists": true, "is_dir": st.IsDir(), "entries": files, "path": p,
	})
}

// maxFileBytes 是 /v1/fs/file 单次返回的上限。
const maxFileBytes = 64 << 20

// HeaderFile 标记响应确实来自 /v1/fs/file。旧版执行端没有这个端点，会落到
// 首页路由回一个裸 404；客户端靠这个头区分"文件不存在"与"端点不存在"，
// 后者退回 tar 方式。
const HeaderFile = "X-Bridge-File"

// handleFSFile 直接返回单个常规文件的内容，可带 offset 只取尾部。
//
// 会话文件同步每次只要一个 JSONL；以前只能把整个父目录打成 tar 再从里面挑，
// 目录里有多少历史会话就白传多少。offset 让追加写的文件可以增量拉取。
func (s *Server) handleFSFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(HeaderFile, "1")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	p, err := s.resolvePath(q.Get("path"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	var offset int64
	if v := q.Get("offset"); v != "" {
		if offset, err = strconv.ParseInt(v, 10, 64); err != nil || offset < 0 {
			http.Error(w, "bad offset", http.StatusBadRequest)
			return
		}
	}
	f, err := os.Open(p)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.Error(w, "not a regular file", http.StatusBadRequest)
		return
	}
	size := st.Size()
	if offset > size {
		offset = size
	}
	n := size - offset
	if n > maxFileBytes {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	w.Header().Set("X-Bridge-File-Size", strconv.FormatInt(size, 10))
	// 只发 stat 时看到的那一段：文件此刻还在被追加也不会多发，Content-Length 始终准确。
	_, _ = io.CopyN(w, f, n)
}
