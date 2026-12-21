package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fsinfo"
	"github.com/stickland1101/bridge/internal/transcriptredact"
)

// cmdTranscript 管理 ACP 转录归档。当前只有 archive 子命令：
//
//	bridge transcript archive [-root DIR] [-apply] [-archive-after 72h]
//
// 默认 dry-run。只有 -apply 才会压缩并在校验解压 sha256 后删除明文。
// 归档保持 `internal/dispatch` 的透明读取契约：<id>.jsonl -> <id>.jsonl.gz。
func cmdTranscript(args []string) {
	const usage = "用法: bridge transcript archive [-root DIR] [-index PATH] [-status PATH] [-archive-after 72h] [-settle 1s] [-limit N] [-apply|-dry-run] [-json]"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	switch args[0] {
	case "archive":
		if rc := runTranscriptArchive(args[1:], os.Stdout, os.Stderr); rc != 0 {
			os.Exit(rc)
		}
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n%s\n", args[0], usage)
		os.Exit(2)
	}
}

const (
	transcriptArchiveIndexSchema  = "bridge-transcript-archive-index/v1"
	transcriptArchiveStatusSchema = "bridge-transcript-archive-status/v1"
	transcriptArchiveTailWindow   = 128 << 10
)

type transcriptSnapshot struct {
	Ino     uint64
	Size    int64
	MtimeNS int64
}

func snapshotOfFileInfo(st os.FileInfo) transcriptSnapshot {
	return transcriptSnapshot{Ino: fsinfo.Inode(st), Size: st.Size(), MtimeNS: st.ModTime().UnixNano()}
}

func (s transcriptSnapshot) equal(o transcriptSnapshot) bool {
	return s.Ino == o.Ino && s.Size == o.Size && s.MtimeNS == o.MtimeNS
}

type transcriptCandidate struct {
	Path     string
	Agent    string
	ID       string
	Day      string
	Size     int64
	Mtime    time.Time
	LastKind string
	Snap     transcriptSnapshot
}

type transcriptArchiveIndexEntry struct {
	V            int            `json:"v"`
	Schema       string         `json:"schema"`
	TS           string         `json:"ts"`
	Day          string         `json:"day"`
	Action       string         `json:"action"`
	OriginalPath string         `json:"original_path"`
	ArchivePath  string         `json:"archive_path"`
	BytesIn      int64          `json:"bytes_in"`
	BytesOut     int64          `json:"bytes_out"`
	BytesSaved   int64          `json:"bytes_saved"`
	SHA256       string         `json:"sha256"`
	ModTimeNS    int64          `json:"mtime_ns"`
	AgeSeconds   int64          `json:"age_seconds"`
	Agent        string         `json:"agent,omitempty"`
	ID           string         `json:"id,omitempty"`
	LastKind     string         `json:"last_kind,omitempty"`
	Redacted     int            `json:"redacted,omitempty"`
	Redactions   map[string]int `json:"redactions,omitempty"`
	Codec        string         `json:"codec"`
}

type transcriptArchiveDay struct {
	Candidates int   `json:"candidates"`
	Archived   int   `json:"archived"`
	BytesIn    int64 `json:"bytes_in"`
	BytesOut   int64 `json:"bytes_out"`
}

type transcriptArchiveStatus struct {
	V             int                             `json:"v"`
	Schema        string                          `json:"schema"`
	StartedAt     string                          `json:"started_at"`
	FinishedAt    string                          `json:"finished_at"`
	LastRun       string                          `json:"last_run"`
	Mode          string                          `json:"mode"`
	ExitCode      int                             `json:"exit_code"`
	Root          string                          `json:"root"`
	Index         string                          `json:"index"`
	Codec         string                          `json:"codec"`
	ArchiveAfterS int64                           `json:"archive_after_seconds"`
	SettleMS      int64                           `json:"settle_ms"`
	Scanned       int                             `json:"scanned"`
	Candidates    int                             `json:"candidates"`
	Archived      int                             `json:"archived"`
	BytesIn       int64                           `json:"bytes_in"`
	BytesOut      int64                           `json:"bytes_out"`
	BytesSaved    int64                           `json:"bytes_saved"`
	Ratio         float64                         `json:"ratio"`
	Redacted      int                             `json:"redacted,omitempty"`
	Redactions    map[string]int                  `json:"redactions,omitempty"`
	Skipped       map[string]int                  `json:"skipped,omitempty"`
	Errors        int                             `json:"errors"`
	Days          map[string]transcriptArchiveDay `json:"days,omitempty"`
}

type transcriptArchiveResult struct {
	BytesIn  int64
	BytesOut int64
	SHA256   string
	Skipped  string
	Redacted int
	Reasons  map[string]int
}

func runTranscriptArchive(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transcript archive", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", "", "转录根目录（默认 CODEG_ACP_TRANSCRIPTS 或 ~/.local/share/codeg/acp-transcripts）")
	indexFlag := fs.String("index", "", "JSONL 索引路径（默认 $BRIDGE_STATE_DIR/transcript-archive-index.jsonl）")
	statusFlag := fs.String("status", "", "最近运行状态 JSON（默认 $BRIDGE_STATE_DIR/transcript-archive-status.json）")
	archiveAfter := fs.Duration("archive-after", 72*time.Hour, "只归档 mtime 早于此时长的已结算转录（默认 3 天）")
	settle := fs.Duration("settle", time.Second, "apply 前双判稳定窗口（0 允许）")
	limit := fs.Int("limit", 0, "最多处理 N 个候选（0=全部；小批验证用）")
	apply := fs.Bool("apply", false, "真正压缩；默认 dry-run")
	dryRun := fs.Bool("dry-run", true, "显式 dry-run（默认；与 -apply 互斥）")
	codec := fs.String("codec", "gzip", "压缩编码（当前支持 gzip）")
	redact := fs.Bool("redact", true, "写入归档前抹掉 URL userinfo 与 broker capability 段（默认开启）")
	jsonOut := fs.Bool("json", false, "stdout 输出状态 JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "多余参数: %v\n", fs.Args())
		return 2
	}
	if *codec != "gzip" {
		fmt.Fprintf(stderr, "不支持的 codec %q（当前仅 gzip）\n", *codec)
		return 2
	}
	if *archiveAfter <= 0 {
		fmt.Fprintln(stderr, "-archive-after 必须大于 0")
		return 2
	}
	if *settle < 0 || *settle > time.Hour {
		fmt.Fprintln(stderr, "-settle 必须在 [0,1h]")
		return 2
	}
	if *limit < 0 {
		fmt.Fprintln(stderr, "-limit 不能为负")
		return 2
	}
	applyMode := *apply
	if applyMode && flagProvided(fs, "dry-run") && *dryRun {
		fmt.Fprintln(stderr, "-apply 与 -dry-run 不能同时指定")
		return 2
	}

	root := strings.TrimSpace(*rootFlag)
	if root == "" {
		root = defaultTranscriptRoot()
	}
	stateDir := transcriptStateDir()
	indexPath := strings.TrimSpace(*indexFlag)
	if indexPath == "" {
		indexPath = strings.TrimSpace(os.Getenv("BRIDGE_TRANSCRIPT_ARCHIVE_INDEX"))
	}
	if indexPath == "" {
		indexPath = filepath.Join(stateDir, "transcript-archive-index.jsonl")
	}
	statusPath := strings.TrimSpace(*statusFlag)
	if statusPath == "" {
		statusPath = strings.TrimSpace(os.Getenv("BRIDGE_TRANSCRIPT_ARCHIVE_STATUS"))
	}
	if statusPath == "" {
		statusPath = filepath.Join(stateDir, "transcript-archive-status.json")
	}
	if err := validateTranscriptRoot(root); err != nil {
		fmt.Fprintf(stderr, "bridge transcript archive: %v\n", err)
		return 1
	}

	started := time.Now()
	mode := "dry-run"
	if applyMode {
		mode = "apply"
	}
	st := &transcriptArchiveStatus{
		V: 1, Schema: transcriptArchiveStatusSchema,
		StartedAt: started.UTC().Format(time.RFC3339),
		Mode:      mode, Root: root, Index: indexPath, Codec: *codec,
		ArchiveAfterS: int64(archiveAfter.Seconds()),
		SettleMS:      settle.Milliseconds(),
		Days:          map[string]transcriptArchiveDay{},
		Redactions:    map[string]int{},
		Skipped:       map[string]int{},
	}
	code := 0
	defer func() {
		finished := time.Now()
		st.FinishedAt = finished.UTC().Format(time.RFC3339)
		st.LastRun = st.FinishedAt
		st.ExitCode = code
		st.BytesSaved = st.BytesIn - st.BytesOut
		if st.BytesIn > 0 {
			st.Ratio = float64(st.BytesOut) / float64(st.BytesIn)
		}
		if err := writeTranscriptArchiveStatus(statusPath, st); err != nil {
			fmt.Fprintf(stderr, "写状态文件失败 %s: %v\n", statusPath, err)
			if code == 0 {
				code = 1
			}
			st.ExitCode = code
		}
		if *jsonOut {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(st)
		} else {
			fmt.Fprintf(stdout, "summary mode=%s root=%s scanned=%d candidates=%d archived=%d bytes_in=%d bytes_out=%d saved=%d ratio=%.4f errors=%d index=%s status=%s\n",
				mode, root, st.Scanned, st.Candidates, st.Archived, st.BytesIn, st.BytesOut, st.BytesSaved, st.Ratio, st.Errors, indexPath, statusPath)
		}
	}()

	candidates, scanned, skipped, err := scanTranscriptCandidates(root, started, *archiveAfter)
	st.Scanned = scanned
	st.Skipped = skipped
	if err != nil {
		fmt.Fprintf(stderr, "扫描转录失败: %v\n", err)
		code = 1
		return code
	}

	if applyMode && *settle > 0 && len(candidates) > 0 {
		time.Sleep(*settle)
		stable := candidates[:0]
		for _, c := range candidates {
			info, err := os.Lstat(c.Path)
			if err != nil || !snapshotOfFileInfo(info).equal(c.Snap) {
				st.Skipped["changed-during-settle"]++
				continue
			}
			stable = append(stable, c)
		}
		candidates = stable
	}
	if *limit > 0 && len(candidates) > *limit {
		for _, c := range candidates[*limit:] {
			_ = c
			st.Skipped["limit"]++
		}
		candidates = candidates[:*limit]
	}
	st.Candidates = len(candidates)
	for _, c := range candidates {
		d := st.Days[c.Day]
		d.Candidates++
		st.Days[c.Day] = d
	}

	for _, c := range candidates {
		if !applyMode {
			if !*jsonOut {
				fmt.Fprintf(stdout, "would-archive day=%s agent=%s id=%s bytes=%d age=%s last_kind=%s path=%s\n",
					c.Day, c.Agent, c.ID, c.Size, started.Sub(c.Mtime).Round(time.Second), c.LastKind, c.Path)
			}
			continue
		}
		res, err := archiveTranscriptFile(c, *codec, indexPath, *redact)
		if err != nil {
			st.Errors++
			if !*jsonOut {
				fmt.Fprintf(stdout, "error path=%s err=%v\n", c.Path, err)
			}
			continue
		}
		if res.Skipped != "" {
			st.Skipped[res.Skipped]++
			if !*jsonOut {
				fmt.Fprintf(stdout, "skip-%s path=%s\n", res.Skipped, c.Path)
			}
			continue
		}
		st.Archived++
		st.Redacted += res.Redacted
		for reason, n := range res.Reasons {
			st.Redactions[reason] += n
		}
		st.BytesIn += res.BytesIn
		st.BytesOut += res.BytesOut
		d := st.Days[c.Day]
		d.Archived++
		d.BytesIn += res.BytesIn
		d.BytesOut += res.BytesOut
		st.Days[c.Day] = d
		if !*jsonOut {
			ratio := 1.0
			if res.BytesIn > 0 {
				ratio = float64(res.BytesOut) / float64(res.BytesIn)
			}
			fmt.Fprintf(stdout, "archived day=%s agent=%s id=%s bytes_in=%d bytes_out=%d ratio=%.4f sha256=%s path=%s\n",
				c.Day, c.Agent, c.ID, res.BytesIn, res.BytesOut, ratio, res.SHA256, c.Path+".gz")
		}
	}
	if st.Errors > 0 {
		code = 1
	}
	return code
}

func flagProvided(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func defaultTranscriptRoot() string {
	if v := strings.TrimSpace(os.Getenv("CODEG_ACP_TRANSCRIPTS")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "codeg", "acp-transcripts")
}

func transcriptStateDir() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_STATE_DIR")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, ".local", "state", "bridge")
}

func validateTranscriptRoot(root string) error {
	if root == "" {
		return errors.New("无法确定转录根目录")
	}
	if !filepath.IsAbs(root) {
		return fmt.Errorf("转录根目录必须是绝对路径: %s", root)
	}
	if clean := filepath.Clean(root); clean == "/" {
		return errors.New("转录根目录不能是 /")
	}
	st, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("转录根目录不可用: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("转录根目录不能是符号链接: %s", root)
	}
	if !st.IsDir() {
		return fmt.Errorf("转录根目录不是目录: %s", root)
	}
	return nil
}

func scanTranscriptCandidates(root string, now time.Time, archiveAfter time.Duration) ([]transcriptCandidate, int, map[string]int, error) {
	var out []transcriptCandidate
	scanned := 0
	skipped := map[string]int{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		scanned++
		lower := strings.ToLower(d.Name())
		if !strings.HasSuffix(lower, ".jsonl") {
			if strings.HasSuffix(lower, ".jsonl.gz") || strings.HasSuffix(lower, ".gz") {
				skipped["already-compressed"]++
			} else {
				skipped["not-jsonl"]++
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			skipped["stat-error"]++
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			skipped["non-regular"]++
			return nil
		}
		if _, err := os.Lstat(path + ".gz"); err == nil {
			skipped["archived-sibling"]++
			return nil
		} else if !os.IsNotExist(err) {
			skipped["sibling-stat-error"]++
			return nil
		}
		age := now.Sub(info.ModTime())
		if age <= archiveAfter {
			skipped["recent"]++
			return nil
		}
		kind, settled, err := transcriptTailKind(path)
		if err != nil {
			skipped["tail-error"]++
			return nil
		}
		if !settled {
			skipped["unsettled"]++
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		agent := filepath.Dir(rel)
		if agent == "." {
			agent = ""
		}
		id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		out = append(out, transcriptCandidate{
			Path: path, Agent: agent, ID: id,
			Day:  info.ModTime().UTC().Format("2006-01-02"),
			Size: info.Size(), Mtime: info.ModTime(), LastKind: kind,
			Snap: snapshotOfFileInfo(info),
		})
		return nil
	})
	if err != nil {
		return nil, scanned, skipped, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].Path < out[j].Path
	})
	return out, scanned, skipped, nil
}

// transcriptTailKind 只读尾部窗口，返回最后一条可解析非空记录的 kind。
// 最后一行半截/不可解析时返回 settled=false（视为在飞，绝不归档）。
func transcriptTailKind(path string) (kind string, settled bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	if st.Size() == 0 {
		return "", false, nil
	}
	start := st.Size() - transcriptArchiveTailWindow
	if start < 0 {
		start = 0
	}
	buf := make([]byte, st.Size()-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return "", false, err
	}
	lines := strings.Split(string(buf[:n]), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if start > 0 && i == 0 {
			break // 窗口从行中间开始，这一行不完整。
		}
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var rec struct {
			K    string `json:"k"`
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return "", false, nil
		}
		k := rec.Kind
		if k == "" {
			k = rec.K
		}
		return k, k == "turn_end", nil
	}
	return "", false, nil
}

// writerFunc adapts a closure to io.Writer; used to count source bytes while
// the redactor streams them into the gzip writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func archiveTranscriptFile(c transcriptCandidate, codec, indexPath string, redact bool) (transcriptArchiveResult, error) {
	var res transcriptArchiveResult
	src := c.Path
	archivePath := src + ".gz"
	if _, err := os.Lstat(archivePath); err == nil {
		res.Skipped = "archived-sibling"
		return res, nil
	} else if !os.IsNotExist(err) {
		return res, err
	}
	before, err := os.Lstat(src)
	if err != nil {
		return res, err
	}
	snap := snapshotOfFileInfo(before)
	if !snap.equal(c.Snap) {
		res.Skipped = "changed-before-compress"
		return res, nil
	}
	dir := filepath.Dir(src)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(src)+".gz.tmp-*")
	if err != nil {
		return res, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return res, err
	}

	in, err := os.Open(src)
	if err != nil {
		tmp.Close()
		return res, err
	}
	h := sha256.New()
	zw := gzip.NewWriter(tmp)
	var (
		n        int64
		written  int64
		copyErr  error
		redStats transcriptredact.Stats
	)
	if redact {
		var srcBytes int64
		counter := writerFunc(func(p []byte) (int, error) { srcBytes += int64(len(p)); return len(p), nil })
		redStats, copyErr = transcriptredact.RedactReader(io.TeeReader(in, counter), io.MultiWriter(zw, h))
		n = srcBytes
		written = redStats.BytesOut
		res.Redacted = redStats.Redacted
		res.Reasons = redStats.Reasons
	} else {
		n, copyErr = io.Copy(io.MultiWriter(zw, h), in)
		written = n
	}
	in.Close()
	closeErr := zw.Close()
	syncErr := tmp.Sync()
	closeTmpErr := tmp.Close()
	if copyErr != nil {
		return res, copyErr
	}
	if closeErr != nil {
		return res, closeErr
	}
	if syncErr != nil {
		return res, syncErr
	}
	if closeTmpErr != nil {
		return res, closeTmpErr
	}
	if n != before.Size() {
		res.Skipped = "changed-during-compress"
		return res, nil
	}
	sum := hex.EncodeToString(h.Sum(nil))
	afterRead, err := os.Lstat(src)
	if err != nil {
		return res, err
	}
	if !snapshotOfFileInfo(afterRead).equal(snap) {
		res.Skipped = "changed-during-compress"
		return res, nil
	}

	// 解压回读校验：size + sha256 必须与刚读到的明文完全一致。
	zf, err := os.Open(tmpPath)
	if err != nil {
		return res, err
	}
	zr, err := gzip.NewReader(zf)
	if err != nil {
		zf.Close()
		return res, err
	}
	h2 := sha256.New()
	n2, verifyErr := io.Copy(h2, zr)
	zr.Close()
	zf.Close()
	if verifyErr != nil {
		return res, verifyErr
	}
	sum2 := hex.EncodeToString(h2.Sum(nil))
	if n2 != written || sum2 != sum {
		return res, fmt.Errorf("解压校验失败: size %d/%d sha %s/%s", n2, written, sum2, sum)
	}

	// 用 link 落位，绝不覆盖已存在的 .gz（rename 在 Unix 会覆盖）。
	if err := os.Link(tmpPath, archivePath); err != nil {
		if os.IsExist(err) {
			res.Skipped = "archived-sibling"
			return res, nil
		}
		return res, err
	}
	created := true
	defer func() {
		if created {
			_ = os.Remove(archivePath)
		}
	}()
	if err := os.Remove(tmpPath); err != nil {
		return res, err
	}
	if err := os.Chtimes(archivePath, before.ModTime(), before.ModTime()); err != nil {
		return res, err
	}
	finalStat, err := os.Lstat(src)
	if err != nil {
		return res, err
	}
	if !snapshotOfFileInfo(finalStat).equal(snap) {
		res.Skipped = "changed-before-unlink"
		return res, nil
	}
	archiveInfo, err := os.Lstat(archivePath)
	if err != nil {
		return res, err
	}
	entry := transcriptArchiveIndexEntry{
		V: 1, Schema: transcriptArchiveIndexSchema,
		TS: time.Now().UTC().Format(time.RFC3339), Day: c.Day,
		Action: "archived", OriginalPath: src, ArchivePath: archivePath,
		BytesIn: n, BytesOut: archiveInfo.Size(), BytesSaved: n - archiveInfo.Size(),
		SHA256: sum, ModTimeNS: before.ModTime().UnixNano(),
		AgeSeconds: int64(time.Since(before.ModTime()).Seconds()),
		Agent:      c.Agent, ID: c.ID, LastKind: c.LastKind, Codec: codec,
		Redacted: res.Redacted, Redactions: res.Reasons,
	}
	if err := appendTranscriptArchiveIndex(indexPath, entry); err != nil {
		return res, err
	}
	// 索引已落盘，归档即提交；即使 unlink 失败也保留归档，绝不丢数据。
	created = false
	if err := os.Remove(src); err != nil {
		return res, err
	}
	res.BytesIn = entry.BytesIn
	res.BytesOut = entry.BytesOut
	res.SHA256 = entry.SHA256
	return res, nil
}

func appendTranscriptArchiveIndex(path string, entry transcriptArchiveIndexEntry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func writeTranscriptArchiveStatus(path string, st *transcriptArchiveStatus) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
