// Package archive 提供 tar.gz 打包/解包，服务端与客户端共用。
package archive

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// SkipDirs 是打包时跳过的目录名。
// 这些目录体积大、可重建，传过去只会拖慢链路。
// 打包时还会额外读被同步目录根的 .gitignore，与 SkipDirs 合并成最终排除集
// （见 gitignore.go）；SkipDirs 是硬编码兜底，即使没有 .gitignore 也生效。
var SkipDirs = map[string]struct{}{
	"node_modules": {}, ".git": {}, "dist": {}, "build": {}, ".next": {}, ".cache": {},
	"__pycache__": {}, ".venv": {}, "venv": {}, ".mypy_cache": {}, ".pytest_cache": {},
	".turbo": {}, "target": {}, ".gradle": {}, ".tox": {}, ".parcel-cache": {},
	".nuxt": {}, ".output": {}, ".svelte-kit": {}, "coverage": {},
	// 调查 A1 兜底（git-sync-investigation-20261124）：即使目录没有 .gitignore 也排除。
	// .wrangler 是构建状态（可重建），.dev.vars 含密钥、.secrets 含敏感配置，绝不能外泄。
	".wrangler": {}, ".dev.vars": {}, ".secrets": {},
	// 本仓库的控制面本地状态/恢复归档：推到执行端既无用又可能含历史 transcript。
	".recover": {}, "probe-tmp": {}, ".tools": {}, ".offload-test": {}, ".lease-port": {},
}

// SkipNamePatterns 是按文件名模式跳过的条目（目录与文件都适用）。
// systemd-private-* 是 systemd 的 0700 私有目录：对非 root 不可读，
// 对工作区同步毫无意义；2026-12-03 事故就是 walk /tmp 时被它们打断。
// 其余是 core dump / 编译缓存等可再生产物；源码文件（如 core.go）不匹配。
var SkipNamePatterns = []string{
	"systemd-private-*",
	"core.[0-9]*", "*.core", "vgcore.*", "core.dump",
	"*.pyc", "*.pyo", "*.o", "*.obj", "*.a", "*.so", "*.class",
	"*.swp", "*.tmp", "*.tsbuildinfo", ".DS_Store",
}

// SkipPattern 判断名字是否命中 SkipNamePatterns。
func SkipPattern(name string) bool {
	for _, pat := range SkipNamePatterns {
		if ok, _ := path.Match(pat, name); ok {
			return true
		}
	}
	return false
}

// IsCoreDumpName 判断无扩展名的 core dump（Linux 默认名 core）。
// 只在普通文件上判定：名为 core 的源码目录不能被误排除。
func IsCoreDumpName(name string) bool {
	return name == "core"
}

// ShouldSkipName 汇总固定排除名与模式排除名，供打包、清单、大小估算共用。
func ShouldSkipName(name string) bool {
	if _, ok := SkipDirs[name]; ok {
		return true
	}
	return SkipPattern(name)
}

// ShouldSkipFile 是普通文件的排除口径（目录名排除 + 模式 + 无扩展名 core dump）。
func ShouldSkipFile(name string) bool {
	return ShouldSkipName(name) || IsCoreDumpName(name)
}

// maxExtractFileBytes 是单个解包文件的硬上限。tar 头里的 Size 是攻击者可控的，
// 不能让它决定内存/磁盘占用。
const maxExtractFileBytes = 512 << 20

// 解包总配额：单文件上限挡不住“很多个 512MB 文件”或 gzip 炸弹。
// 上限比 2GiB 的压缩输入大，给正常压缩比留余量，同时保证一次 pull 不会无限写盘。
// 用 var 便于测试把阈值调小，不为此真的造一个 4GiB 的包。
var (
	maxExtractTotalBytes int64 = 4 << 30
	maxExtractEntries          = 200000
)

// Options 控制打包行为。
type Options struct {
	MaxFileSize int64 // 单文件上限，0 表示不限制

	// SkipStats 非 nil 时累计本次打包/清单构建跳过的条目数，供调用方计数日志。
	SkipStats *SkipStats
	// Logf 非 nil 时逐条记录被跳过的路径；nil 表示不打印（只计数）。
	Logf func(format string, args ...any)

	// openFile 仅测试注入不可读错误用；nil 时使用 os.Open。
	openFile func(string) (*os.File, error)
}

// SkipStats 统计一次打包/清单构建中被跳过的条目。
type SkipStats struct {
	Unreadable int // 打不开/读不了的普通文件或目录（EACCES/EPERM 等）
	NonRegular int // socket/fifo/device/软链等非常规文件
	Pattern    int // systemd-private-* 等按名字模式跳过的条目
}

func (s *SkipStats) add(kind string) {
	if s == nil {
		return
	}
	switch kind {
	case "unreadable":
		s.Unreadable++
	case "nonregular":
		s.NonRegular++
	case "pattern":
		s.Pattern++
	}
}

// Total 返回跳过条目总数。
func (s SkipStats) Total() int { return s.Unreadable + s.NonRegular + s.Pattern }

// Any 表示是否发生过跳过。
func (s SkipStats) Any() bool { return s.Total() > 0 }

func (s SkipStats) String() string {
	return fmt.Sprintf("unreadable=%d nonregular=%d pattern=%d total=%d",
		s.Unreadable, s.NonRegular, s.Pattern, s.Total())
}

func (o Options) open(p string) (*os.File, error) {
	if o.openFile != nil {
		return o.openFile(p)
	}
	return os.Open(p)
}

// skip 记录一个被跳过的条目：计数 + 可选逐条日志。打包/清单永远继续。
func (o Options) skip(kind, p string, err error) {
	o.SkipStats.add(kind)
	if o.Logf == nil {
		return
	}
	if err != nil {
		o.Logf("archive: skip %s (%s): %v", p, kind, err)
		return
	}
	o.Logf("archive: skip %s (%s)", p, kind)
}

// TarGz 把 dir 打包写入 w。
func TarGz(w io.Writer, dir string, opt Options) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := walk(tw, dir, opt)
	if e := tw.Close(); err == nil {
		err = e
	}
	if e := gz.Close(); err == nil {
		err = e
	}
	return err
}

// copyBufPool 复用打包时的拷贝缓冲。
//
// tar.Writer 实现了 io.ReaderFrom，所以 io.Copy(tw, f) 会走 tw.ReadFrom →
// 内部再 io.Copy，于是**每个文件**都新分配一块 32KiB：2527 文件的真实工作区
// 每推一次就白造 ~80MiB 垃圾（HIBERNATE-P1 分配榜第二名 io.copyBuffer）。
// 这些缓冲活得很短、不构成内存平台，但会把 GC 目标抬高、把预同步窗口里的
// GC 次数推上去。用池复用后块大小仍是 32KiB，写进 tar 的字节流逐块不变。
var copyBufPool = sync.Pool{New: func() any {
	b := make([]byte, 32<<10)
	return &b
}}

// writerOnly / readerOnly 收窄接口：屏蔽 tar.Writer.ReadFrom 与 os.File.WriteTo，
// 否则 io.CopyBuffer 仍会走那两个快路径自己再分配缓冲（那就白用池子了）。
// 写入语义与 tw.Write 完全一致（tar.Writer.Write 直接转发给当前条目）。
type writerOnly struct{ io.Writer }

type readerOnly struct{ io.Reader }

func walk(tw *tar.Writer, dir string, opt Options) error {
	// 打包根目录的 .gitignore（若存在）与 SkipDirs 合并；
	// 无 .gitignore 或读失败时退回仅 SkipDirs。
	gi := LoadGitignore(dir)
	return filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			// 2026-12-03：/tmp/systemd-private-* 的 0700 目录会让 Walk
			// 在这里拿到 EACCES。跳过这一条并继续，绝不 abort 整个 push。
			opt.skip("unreadable", p, err)
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return nil
		}
		if _, skip := SkipDirs[info.Name()]; skip {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if SkipPattern(info.Name()) {
			opt.skip("pattern", p, nil)
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !info.IsDir() && IsCoreDumpName(info.Name()) {
			opt.skip("pattern", p, nil)
			return nil
		}
		// .gitignore 按相对路径匹配；命中目录时整棵子树跳过。
		// 注意 .gitignore 本身不被排除（它是源码的一部分，除非规则明确写了它）。
		if gi != nil && gi.Match(filepath.ToSlash(rel), info.IsDir()) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// 软链/设备一律不打包：可能指向宿主敏感路径。
		if info.Mode()&os.ModeSymlink != 0 {
			opt.skip("nonregular", p, nil)
			return nil
		}
		if info.IsDir() {
			return tw.WriteHeader(&tar.Header{
				Typeflag: tar.TypeDir,
				Name:     filepath.ToSlash(rel) + "/",
				Mode:     0o755,
				ModTime:  info.ModTime(),
			})
		}
		if !info.Mode().IsRegular() {
			opt.skip("nonregular", p, nil)
			return nil
		}
		if opt.MaxFileSize > 0 && info.Size() > opt.MaxFileSize {
			return nil
		}
		f, err := opt.open(p)
		if err != nil {
			// 打不开的文件（EACCES/EPERM/EIO…）只跳过这一条并计数；
			// 旧实现把权限错误升级成 UnreadableFileError，直接 abort 整个 push。
			opt.skip("unreadable", p, err)
			return nil
		}
		// 不 defer：一次同步可能有上万个文件，defer 会把 fd 攒到 Walk 结束。
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     filepath.ToSlash(rel),
			Mode:     int64(info.Mode().Perm()),
			Size:     info.Size(),
			ModTime:  info.ModTime(),
		}); err != nil {
			f.Close()
			return err
		}
		bufp := copyBufPool.Get().(*[]byte)
		_, werr := io.CopyBuffer(writerOnly{tw}, readerOnly{f}, *bufp)
		copyBufPool.Put(bufp)
		cerr := f.Close()
		if werr != nil {
			return werr
		}
		return cerr
	})
}

// ExtractTarGz 解压到 dest，返回文件数。
//
// 安全约束：
//   - 所有条目必须落在 dest 内；
//   - dest 内任何已存在的软链都不跟随（包括作为目录前缀的软链），
//     否则一个 "link -> /etc" + "link/passwd" 的包就能写到 dest 之外；
//   - 文件先写同目录临时文件再 rename，避免截断已有文件后中途失败；
//   - 保留可执行位，但剥掉 setuid/setgid/sticky。
func ExtractTarGz(r io.Reader, dest string) (int, error) {
	dest = filepath.Clean(dest)
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	count := 0
	entries := 0
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, err
		}
		name := filepath.Clean(hdr.Name)
		if name == "." || name == "/" {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
			return count, os.ErrPermission
		}
		entries++
		if entries > maxExtractEntries {
			return count, fmt.Errorf("archive: 条目数超过上限 %d", maxExtractEntries)
		}
		target := filepath.Join(dest, name)
		// 用 Rel 按路径组件判断，避免 dest 带尾斜杠或为根目录时前缀比较失真。
		if target != dest {
			rel, err := filepath.Rel(dest, target)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return count, os.ErrPermission
			}
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := mkdirAllNoSymlink(dest, name); err != nil {
				return count, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > maxExtractFileBytes {
				return count, fmt.Errorf("archive: %s 超过单文件上限", hdr.Name)
			}
			if hdr.Size > maxExtractTotalBytes-total {
				return count, fmt.Errorf("archive: 解包总量超过上限 %d 字节", maxExtractTotalBytes)
			}
			total += hdr.Size
			dir := filepath.Dir(name)
			if err := mkdirAllNoSymlink(dest, dir); err != nil {
				return count, err
			}
			if err := writeFileNoFollow(filepath.Join(dest, dir), target, hdr.Mode, tr, hdr.Size); err != nil {
				return count, err
			}
			count++
		default:
			continue
		}
	}
	return count, nil
}

// mkdirAllNoSymlink 逐级创建 base/rel，并拒绝任何已存在的软链或非目录组件。
// rel 为 "." 时只校验 base 本身。
func mkdirAllNoSymlink(base, rel string) error {
	fi, err := os.Lstat(base)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("archive: 目标目录是软链: %s", base)
	}
	if !fi.IsDir() {
		return fmt.Errorf("archive: 目标不是目录: %s", base)
	}
	cur := base
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		switch {
		case err == nil:
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("archive: 拒绝跟随软链: %s", cur)
			}
			if !fi.IsDir() {
				return fmt.Errorf("archive: 路径组件不是目录: %s", cur)
			}
		case os.IsNotExist(err):
			if err := os.Mkdir(cur, 0o755); err != nil && !os.IsExist(err) {
				return err
			}
			// Mkdir 与并发创建竞争时再检查一次。
			fi, err := os.Lstat(cur)
			if err != nil {
				return err
			}
			if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				return fmt.Errorf("archive: 拒绝跟随软链: %s", cur)
			}
		default:
			return err
		}
	}
	return nil
}

// writeFileNoFollow 在同一目录写临时文件，完成后再 rename 到 target。
// target 若已存在且是软链，rename 会替换软链本身而不是写穿它。
func writeFileNoFollow(dir, target string, headerMode int64, r io.Reader, size int64) error {
	mode := os.FileMode(headerMode).Perm() // 去掉 setuid/setgid/sticky
	if mode == 0 {
		mode = 0o644
	}
	tmp, err := os.CreateTemp(dir, ".bridge-extract-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // rename 成功后 Remove 返回 ENOENT，无副作用

	if _, err := io.CopyN(tmp, r, size); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, target)
}
