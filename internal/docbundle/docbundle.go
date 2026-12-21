// Package docbundle builds a deterministic, path-safe bundle manifest for
// executor-facing Markdown guides.
//
// The bundle exists because lane leases can only read what is in the cloned
// repository (or what the lease bootstrap explicitly stages). Muse-side PLAN
// documents are outside that boundary. Keeping the guides under
// docs/executor-guides/ makes them visible to every lane that clones bridge;
// Build/WriteDir additionally gives the keeper a small, verifiable artifact it
// can copy into a staging bundle for leases that have not cloned yet.
//
// Only regular Markdown files are included. Symlinks, hidden files and
// non-Markdown payloads are skipped so the channel cannot accidentally become
// a generic file exfiltration path.
package docbundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// Version is the on-disk manifest format version.
	Version = 1
	// DefaultPrefix is the repository-relative directory used by executor
	// guides. Logical paths in the manifest always use this slash-separated
	// form and never contain an absolute host path.
	DefaultPrefix = "docs/executor-guides"
	// ManifestFile is written next to the copied guides by WriteDir.
	ManifestFile = "manifest.json"

	manifestDomain = "bridge-executor-doc-bundle-v1\n"
)

// Default limits keep an accidental large/binary directory from being turned
// into a lease-staging payload. They are deliberately generous for Markdown.
const (
	DefaultMaxFileBytes  = 1 << 20
	DefaultMaxFiles      = 128
	DefaultMaxTotalBytes = 8 << 20
)

// Options controls Build. Zero values select the defaults above.
type Options struct {
	// Prefix is the logical directory prefix recorded in the manifest. It
	// must be a clean, relative slash path.
	Prefix        string
	MaxFileBytes  int64
	MaxFiles      int
	MaxTotalBytes int64
}

func (o Options) withDefaults() Options {
	if o.Prefix == "" {
		o.Prefix = DefaultPrefix
	}
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = DefaultMaxFileBytes
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = DefaultMaxFiles
	}
	if o.MaxTotalBytes <= 0 {
		o.MaxTotalBytes = DefaultMaxTotalBytes
	}
	return o
}

// File is one Markdown file in the bundle. LogicalPath is always a clean
// slash-separated repository-relative path such as
// docs/executor-guides/README.md.
type File struct {
	LogicalPath string `json:"logicalPath"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
}

// Manifest is the bundle manifest: a sorted file list plus a canonical hash
// over that list. It contains no absolute host paths and no file contents.
type Manifest struct {
	Version int    `json:"version"`
	Prefix  string `json:"prefix"`
	Files   []File `json:"files"`
	Hash    string `json:"hash"`
}

// Build scans root for regular .md files and returns a deterministic manifest.
// The caller keeps ownership of root; Build only reads it.
func Build(root string, opt Options) (*Manifest, error) {
	opt = opt.withDefaults()
	if err := validatePrefix(opt.Prefix); err != nil {
		return nil, err
	}
	fi, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("docbundle: 扫描 %s: %w", root, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("docbundle: 不是目录: %s", root)
	}

	m := &Manifest{Version: Version, Prefix: opt.Prefix}
	var total int64
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// WalkDir does not follow symlinks; skip them explicitly so a link to
		// a file outside root can never enter the manifest.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(name), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("docbundle: stat %s: %w", p, err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() > opt.MaxFileBytes {
			return fmt.Errorf("docbundle: %s 大小 %d 超过单文件上限 %d", p, info.Size(), opt.MaxFileBytes)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return fmt.Errorf("docbundle: 相对路径 %s: %w", p, err)
		}
		rel = filepath.ToSlash(rel)
		logical := path.Join(opt.Prefix, rel)
		if err := validateLogicalPath(logical); err != nil {
			return fmt.Errorf("docbundle: %s: %w", p, err)
		}
		sum, err := hashFile(p)
		if err != nil {
			return fmt.Errorf("docbundle: 计算 %s: %w", p, err)
		}
		total += info.Size()
		m.Files = append(m.Files, File{LogicalPath: logical, SHA256: sum, Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(m.Files) == 0 {
		return nil, fmt.Errorf("docbundle: %s 下没有可打包的 .md 文件", root)
	}
	if len(m.Files) > opt.MaxFiles {
		return nil, fmt.Errorf("docbundle: 文件数 %d 超过上限 %d", len(m.Files), opt.MaxFiles)
	}
	if total > opt.MaxTotalBytes {
		return nil, fmt.Errorf("docbundle: 总大小 %d 超过上限 %d", total, opt.MaxTotalBytes)
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].LogicalPath < m.Files[j].LogicalPath })
	h, err := m.ComputeHash()
	if err != nil {
		return nil, err
	}
	m.Hash = h
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// WriteDir copies the Markdown files described by m from root into out,
// preserving logical paths, then writes out/manifest.json. Each copied file is
// re-hashed; a source change between Build and WriteDir is a hard error rather
// than silently publishing a manifest that no longer describes the payload.
func WriteDir(root, out string, m *Manifest) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fmt.Errorf("docbundle: 创建输出目录 %s: %w", out, err)
	}
	for _, f := range m.Files {
		rel := strings.TrimPrefix(f.LogicalPath, m.Prefix+"/")
		if rel == f.LogicalPath {
			return fmt.Errorf("docbundle: %s 不在前缀 %s 下", f.LogicalPath, m.Prefix)
		}
		src := filepath.Join(root, filepath.FromSlash(rel))
		dst := filepath.Join(out, filepath.FromSlash(f.LogicalPath))
		if err := copyVerified(src, dst, f); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("docbundle: 序列化 manifest: %w", err)
	}
	raw = append(raw, '\n')
	tmp := filepath.Join(out, ManifestFile+".tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fmt.Errorf("docbundle: 写临时 manifest: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(out, ManifestFile)); err != nil {
		return fmt.Errorf("docbundle: 落盘 manifest: %w", err)
	}
	return nil
}

// Validate checks the manifest's version, prefix, sorted unique paths, hashes,
// sizes and canonical hash.
func (m *Manifest) Validate() error {
	if m == nil {
		return fmt.Errorf("docbundle: nil manifest")
	}
	if m.Version != Version {
		return fmt.Errorf("docbundle: 不支持的 manifest 版本 %d", m.Version)
	}
	if err := validatePrefix(m.Prefix); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(m.Files))
	for i, f := range m.Files {
		if err := validateLogicalPath(f.LogicalPath); err != nil {
			return fmt.Errorf("docbundle: 第 %d 项: %w", i, err)
		}
		if !strings.HasPrefix(f.LogicalPath, m.Prefix+"/") {
			return fmt.Errorf("docbundle: 第 %d 项 %q 不在前缀 %q 下", i, f.LogicalPath, m.Prefix)
		}
		if len(f.SHA256) != 64 || strings.ToLower(f.SHA256) != f.SHA256 {
			return fmt.Errorf("docbundle: 第 %d 项 (%s): 非法 sha256", i, f.LogicalPath)
		}
		if _, err := hex.DecodeString(f.SHA256); err != nil {
			return fmt.Errorf("docbundle: 第 %d 项 (%s): 非法 sha256", i, f.LogicalPath)
		}
		if f.Size < 0 {
			return fmt.Errorf("docbundle: 第 %d 项 (%s): 负数大小", i, f.LogicalPath)
		}
		if _, dup := seen[f.LogicalPath]; dup {
			return fmt.Errorf("docbundle: 重复逻辑路径 %q", f.LogicalPath)
		}
		seen[f.LogicalPath] = struct{}{}
		if i > 0 && m.Files[i-1].LogicalPath >= f.LogicalPath {
			return fmt.Errorf("docbundle: 文件列表未按逻辑路径排序")
		}
	}
	if m.Hash != "" {
		want, err := m.ComputeHash()
		if err != nil {
			return err
		}
		if !strings.EqualFold(m.Hash, want) {
			return fmt.Errorf("docbundle: manifest 整体 hash 与文件列表不一致")
		}
	}
	return nil
}

// ComputeHash returns the canonical hash over the sorted file list. It uses
// encoding/json with a fixed struct field order, so the value is stable across
// processes and hosts.
func (m *Manifest) ComputeHash() (string, error) {
	if m == nil {
		return "", fmt.Errorf("docbundle: nil manifest")
	}
	raw, err := json.Marshal(m.Files)
	if err != nil {
		return "", fmt.Errorf("docbundle: 序列化文件列表: %w", err)
	}
	h := sha256.New()
	_, _ = io.WriteString(h, manifestDomain)
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func validatePrefix(p string) error {
	if p == "" {
		return fmt.Errorf("docbundle: 空前缀")
	}
	if strings.ContainsRune(p, '\\') || path.IsAbs(p) || p != path.Clean(p) ||
		p == ".." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("docbundle: 非法前缀 %q", p)
	}
	return nil
}

func validateLogicalPath(p string) error {
	if p == "" {
		return fmt.Errorf("空 logicalPath")
	}
	if strings.ContainsRune(p, '\\') || path.IsAbs(p) || p != path.Clean(p) {
		return fmt.Errorf("非法 logicalPath %q", p)
	}
	if p == ".." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("logicalPath 越界 %q", p)
	}
	return nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyVerified(src, dst string, want File) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("docbundle: 读 %s: %w", src, err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("docbundle: 创建 %s: %w", filepath.Dir(dst), err)
	}
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("docbundle: 写 %s: %w", tmp, err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), in)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("docbundle: 复制 %s: %w", src, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("docbundle: 关闭 %s: %w", tmp, closeErr)
	}
	if n != want.Size {
		_ = os.Remove(tmp)
		return fmt.Errorf("docbundle: %s 大小已变化（%d != %d）", src, n, want.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want.SHA256 {
		_ = os.Remove(tmp)
		return fmt.Errorf("docbundle: %s 内容已变化（sha256 %s != %s）", src, got, want.SHA256)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("docbundle: 落盘 %s: %w", dst, err)
	}
	return nil
}
