package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SourceType 标明一个 skill 来自哪类目录。全局目录与项目内目录必须分开：
// 全局 skill 随运行时销毁（轮转后要重装），项目内 skill 随工作区 tar 走
// （.pi / .claude 不在 archive.SkipDirs 里），两者来源、安装目标、失效时机
// 都不同。
type SourceType string

const (
	// SourceGlobalPi 是 Pi 全局目录 ~/.pi/agent/skills。
	SourceGlobalPi SourceType = "global-pi"
	// SourceGlobalClaude 是 Claude 全局目录 ~/.claude/skills。
	SourceGlobalClaude SourceType = "global-claude"
	// SourceProjectPi 是仓库内 <repo>/.pi/skills。
	SourceProjectPi SourceType = "project-pi"
	// SourceProjectClaude 是仓库内 <repo>/.claude/skills。
	SourceProjectClaude SourceType = "project-claude"
)

// InstallPrefix 返回该来源在逻辑路径空间（仓库/配置相对，永不绝对）中的
// 安装前缀。pi/ 映射到远端 ~/.pi/agent/，claude/ 映射到远端 ~/.claude/，
// 点开头的前缀是工作区相对路径（与 archive.WorkspaceManifest 的
// logicalPath 同一口径）。
func (s SourceType) InstallPrefix() string {
	switch s {
	case SourceGlobalPi:
		return "pi/skills"
	case SourceGlobalClaude:
		return "claude/skills"
	case SourceProjectPi:
		return ".pi/skills"
	case SourceProjectClaude:
		return ".claude/skills"
	default:
		return ""
	}
}

// Valid 报告来源类型是否已定义。
func (s SourceType) Valid() bool { return s.InstallPrefix() != "" }

// IsProject 报告是否项目内来源（随工作区 tar 走）。
func (s SourceType) IsProject() bool {
	return s == SourceProjectPi || s == SourceProjectClaude
}

// NativeBackend 返回该来源天然归属的后端：pi 目录归 pi，claude 目录归
// claude。没有显式 backendAllowList 的 skill 只对该后端生效——把
// ~/.claude/skills 装到 Pi 运行时、或在 Pi 的卡上广告 Claude skill 都是
// 错的。要跨后端共享，必须在 frontmatter 显式写 backends。
func (s SourceType) NativeBackend() string {
	switch s {
	case SourceGlobalPi, SourceProjectPi:
		return "pi"
	case SourceGlobalClaude, SourceProjectClaude:
		return "claude"
	default:
		return ""
	}
}

// KnownBackends 是设计里出现的后端短名（§1.2 映射表、§3.6 mode 注册表：
// Claude / Pi / OpenCode / Codex / Command Code / CodeBuddy / Antigravity）。
// backendAllowList 与重装 manifest 的 backend 都按此表校验；不在表内的
// 一律当作非法后端拒绝，而不是静默放行。
var KnownBackends = []string{
	"pi", "claude", "opencode", "codex", "command-code", "codebuddy", "antigravity",
}

// IsKnownBackend 报告 backend 是否是已知后端短名。
func IsKnownBackend(backend string) bool {
	for _, b := range KnownBackends {
		if b == backend {
			return true
		}
	}
	return false
}

// Root 是一个待扫描的 skill 根目录（每个子目录里放 SKILL.md）。
type Root struct {
	// Dir 是本地绝对目录。不存在时扫描记为 missing，不报错——全局目录
	// 在多数运行环境里本来就可能不存在。
	Dir string
	// Source 是该根目录的来源类型。
	Source SourceType
}

// DefaultRoots 返回四类标准根：Pi/Claude 全局 + 工作区项目内。
// home 为空时只扫项目内；workspace 为空时只扫全局。
func DefaultRoots(home, workspace string) []Root {
	var roots []Root
	if home != "" {
		roots = append(roots,
			Root{Dir: filepath.Join(home, ".pi", "agent", "skills"), Source: SourceGlobalPi},
			Root{Dir: filepath.Join(home, ".claude", "skills"), Source: SourceGlobalClaude},
		)
	}
	if workspace != "" {
		roots = append(roots,
			Root{Dir: filepath.Join(workspace, ".pi", "skills"), Source: SourceProjectPi},
			Root{Dir: filepath.Join(workspace, ".claude", "skills"), Source: SourceProjectClaude},
		)
	}
	return roots
}

// SkillFile 是 skill 目录里的一个文件。LogicalPath 是逻辑路径（永不绝对，
// 安装时按 SourceType 前缀映射），LocalPath 是扫描时的本地绝对路径，
// 只供同机读取内容用，绝不序列化到线上（json:"-"）。
type SkillFile struct {
	LogicalPath string `json:"logicalPath"`
	RelPath     string `json:"relPath"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	LocalPath   string `json:"-"`
}

// Skill 是注册表里的一个 skill 包。卡上只取 ID/Name/Description/Tags/
// Examples；ContentHash/Version/BackendAllowList 进 metadata 与过滤逻辑，
// 不上卡字段。
type Skill struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Description      string      `json:"description"`
	Tags             []string    `json:"tags,omitempty"`
	Examples         []string    `json:"examples,omitempty"`
	Source           SourceType  `json:"source"`
	DirName          string      `json:"dirName"`
	Dir              string      `json:"-"`
	ContentHash      string      `json:"contentHash"`
	Version          string      `json:"version"`
	BackendAllowList []string    `json:"backendAllowList,omitempty"`
	Files            []SkillFile `json:"files"`
}

// Registry 是一次扫描的结果。
type Registry struct {
	Skills       []Skill  `json:"skills"`
	ScannedRoots []string `json:"scannedRoots,omitempty"`
	MissingRoots []string `json:"missingRoots,omitempty"`
}

const skillContentDomain = "bridge-skill-content-v1\n"

// Scan 扫描 roots 下的 skill 目录。根目录不存在记为 MissingRoots 而不是
// 错误；根目录不可读、SKILL.md 解析失败才是错误。
//
// 只认“直接子目录 + SKILL.md”这一形状：skill 的安装单元是目录，frontmatter
// 的 name 只用于展示，逻辑路径一律用目录名（安装到远端靠目录名）。
// 指向目录的符号链接同样认（codeg 把 skill 存在 ~/.codeg/skills 再软链进
// Pi/Claude 全局目录）；hash 时先解析到真实目录。
func Scan(roots []Root) (*Registry, error) {
	reg := &Registry{}
	seen := make(map[string]struct{})
	for _, root := range roots {
		if !root.Source.Valid() {
			return nil, fmt.Errorf("skills: 未定义的来源类型 %q（dir=%s）", root.Source, root.Dir)
		}
		if root.Dir == "" {
			continue
		}
		entries, err := os.ReadDir(root.Dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				reg.MissingRoots = append(reg.MissingRoots, root.Dir)
				continue
			}
			return nil, fmt.Errorf("skills: 读取根目录 %s: %w", root.Dir, err)
		}
		reg.ScannedRoots = append(reg.ScannedRoots, root.Dir)
		for _, e := range entries {
			dir := filepath.Join(root.Dir, e.Name())
			// 跟随符号链接：e.IsDir() 不跟链接（DirEntry 只看链接本身），
			// 必须用 os.Stat 判断，否则 ~/.codeg/skills 软链进来的 skill
			// 会被漏扫（2026-11-28 实测：4 个链接 skill 全部隐身）。
			if st, err := os.Stat(dir); err != nil || !st.IsDir() {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
				continue
			}
			sk, err := scanSkill(dir, root.Source)
			if err != nil {
				return nil, err
			}
			// id 用目录名而不是展示名：安装单元是目录，同名 frontmatter
			// 不应改变安装落点。
			sk.ID = uniqueID(sk.DirName, root.Source, seen)
			seen[sk.ID] = struct{}{}
			reg.Skills = append(reg.Skills, *sk)
		}
	}
	sort.Slice(reg.Skills, func(i, j int) bool {
		if reg.Skills[i].Source != reg.Skills[j].Source {
			return reg.Skills[i].Source < reg.Skills[j].Source
		}
		return reg.Skills[i].ID < reg.Skills[j].ID
	})
	return reg, nil
}

// skillFront 是 SKILL.md frontmatter 支持的字段子集。
type skillFront struct {
	Name             string     `yaml:"name"`
	Description      string     `yaml:"description"`
	Tags             stringList `yaml:"tags"`
	Examples         stringList `yaml:"examples"`
	Version          string     `yaml:"version"`
	Backends         stringList `yaml:"backends"`
	BackendAllowList stringList `yaml:"backendAllowList"`
}

// stringList 同时接受 YAML 列表与逗号分隔标量：仓库现有 SKILL.md 的
// frontmatter 多为散文标量，强制列表会让它们解析失败。
type stringList []string

func (l *stringList) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind == yaml.ScalarNode {
		var s string
		if err := v.Decode(&s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*l = nil
			return nil
		}
		parts := strings.Split(s, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		*l = out
		return nil
	}
	var ss []string
	if err := v.Decode(&ss); err != nil {
		return err
	}
	*l = ss
	return nil
}

// parseFrontmatter 先按严格 YAML 解析；失败时退回逐行宽松解析。
//
// 现实里的 SKILL.md 常常不是合法 YAML——例如仓库自带的 colab-heavy-task
// 在未加引号的 description 里写了 "Examples: ..."，YAML 会报
// "mapping values are not allowed in this context"。skill 是用户内容，
// 不能因为一个冒号就整份注册表扫不出来，所以宽松兜底：已知键按行取值，
// 列表支持 [a, b] 与 "- item" 两种写法。
func parseFrontmatter(raw []byte) skillFront {
	var f skillFront
	if err := yaml.Unmarshal(raw, &f); err == nil {
		return f
	}
	return parseFrontmatterLenient(string(raw))
}

func parseFrontmatterLenient(s string) skillFront {
	var f skillFront
	var lastKey string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "- ") {
			appendListItem(&f, lastKey, trimQuotes(strings.TrimSpace(line[2:])))
			continue
		}
		i := strings.Index(line, ":")
		if i < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:i]))
		val := strings.TrimSpace(line[i+1:])
		switch val {
		case ">", "|", ">-", "|-", ">+", "|+":
			val = ""
		}
		lastKey = key
		switch key {
		case "name":
			if val != "" {
				f.Name = trimQuotes(val)
			}
		case "description":
			if val != "" {
				f.Description = trimQuotes(val)
			}
		case "version":
			if val != "" {
				f.Version = trimQuotes(val)
			}
		case "tags":
			f.Tags = parseInlineList(val)
		case "examples":
			f.Examples = parseInlineList(val)
		case "backends", "backendallowlist":
			f.Backends = append(f.Backends, parseInlineList(val)...)
		}
	}
	return f
}

func appendListItem(f *skillFront, key, val string) {
	if val == "" {
		return
	}
	switch key {
	case "tags":
		f.Tags = append(f.Tags, val)
	case "examples":
		f.Examples = append(f.Examples, val)
	case "backends", "backendallowlist":
		f.Backends = append(f.Backends, val)
	}
}

func parseInlineList(val string) stringList {
	val = strings.TrimSpace(val)
	if val == "" {
		return nil
	}
	if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
		val = strings.TrimSuffix(strings.TrimPrefix(val, "["), "]")
	}
	var out stringList
	for _, p := range strings.Split(val, ",") {
		if p = trimQuotes(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func trimQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func scanSkill(dir string, source SourceType) (*Skill, error) {
	mdPath := filepath.Join(dir, "SKILL.md")
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		return nil, fmt.Errorf("skills: 读 %s: %w", mdPath, err)
	}
	dirName := filepath.Base(dir)
	frontRaw, body := splitFrontmatter(raw)
	var front skillFront
	if len(frontRaw) > 0 {
		front = parseFrontmatter(frontRaw)
	}

	name := strings.TrimSpace(front.Name)
	desc := strings.TrimSpace(front.Description)
	if name == "" || desc == "" {
		n, d := bodyNameDesc(body, dirName)
		if name == "" {
			name = n
		}
		if desc == "" {
			desc = d
		}
	}

	prefix := source.InstallPrefix()
	// filepath.Walk 不跟随根目录的符号链接：先解析到真实目录再算 hash，
	// 否则链接 skill 的文件列表为空、ContentHash 是空内容 hash，重装时推空目录。
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("skills: 解析 %s: %w", dir, err)
	}
	files, contentHash, err := hashSkillDir(realDir, prefix, dirName)
	if err != nil {
		return nil, err
	}
	version := strings.TrimSpace(front.Version)
	if version == "" {
		version = contentHash[:12]
	}
	allow := append([]string(nil), front.Backends...)
	for _, b := range front.BackendAllowList {
		if !containsString(allow, b) {
			allow = append(allow, b)
		}
	}

	return &Skill{
		Name:             name,
		Description:      desc,
		Tags:             []string(front.Tags),
		Examples:         []string(front.Examples),
		Source:           source,
		DirName:          dirName,
		Dir:              dir,
		ContentHash:      contentHash,
		Version:          version,
		BackendAllowList: allow,
		Files:            files,
	}, nil
}

// splitFrontmatter 切出开头的 --- ... --- 块；没有 frontmatter 时返回 nil。
func splitFrontmatter(raw []byte) (front []byte, body string) {
	s := strings.TrimPrefix(string(raw), "\ufeff")
	if !strings.HasPrefix(s, "---\n") && !strings.HasPrefix(s, "---\r\n") {
		return nil, s
	}
	rest := s[3:]
	offset := 0
	lines := strings.SplitAfter(rest, "\n")
	for i, line := range lines {
		if strings.TrimRight(line, "\r\n") == "---" {
			return []byte(rest[:offset]), strings.Join(lines[i+1:], "")
		}
		offset += len(line)
	}
	return nil, s
}

// bodyNameDesc 在无 frontmatter 时取首个 # 标题与首段文本。
func bodyNameDesc(body, dirName string) (name, desc string) {
	name = dirName
	var para []string
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "#") {
			if strings.HasPrefix(t, "# ") && name == dirName {
				name = strings.TrimSpace(strings.TrimPrefix(t, "# "))
			}
			continue
		}
		para = append(para, t)
	}
	return name, strings.Join(para, " ")
}

// hashSkillDir 对 skill 目录内全部普通文件求逐文件 sha256，并合成
// contentHash（按 relPath 排序，路径与逐文件摘要都混入，保证文件改名
// 也能检出变化）。符号链接与非普通文件跳过，避免跟随到目录外。
func hashSkillDir(dir, prefix, dirName string) ([]SkillFile, string, error) {
	var files []SkillFile
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		files = append(files, SkillFile{
			LogicalPath: prefix + "/" + dirName + "/" + rel,
			RelPath:     rel,
			SHA256:      hex.EncodeToString(sum[:]),
			Size:        info.Size(),
			LocalPath:   p,
		})
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("skills: 扫描 %s: %w", dir, err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].RelPath < files[j].RelPath })
	h := sha256.New()
	_, _ = h.Write([]byte(skillContentDomain))
	for _, f := range files {
		_, _ = h.Write([]byte(f.RelPath))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(f.SHA256))
		_, _ = h.Write([]byte{'\n'})
	}
	return files, hex.EncodeToString(h.Sum(nil)), nil
}

// uniqueID 生成注册表内唯一的卡用 id。同名 skill 跨来源共存时，第一个
// 保留干净 id，后续追加 @来源后缀；仍冲突再加序号。顺序取决于 roots
// 顺序（DefaultRoots 固定），因此跨进程稳定。
func uniqueID(name string, source SourceType, seen map[string]struct{}) string {
	base := slug(name)
	if base == "" {
		base = "skill"
	}
	if _, dup := seen[base]; !dup {
		return base
	}
	withSource := base + "@" + string(source)
	if _, dup := seen[withSource]; !dup {
		return withSource
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", withSource, i)
		if _, dup := seen[cand]; !dup {
			return cand
		}
	}
}

// slug 把展示名收敛成卡 id 可用的 ASCII 片段。
func slug(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// FilterBackend 返回 backend 可用的 skill。
//
// 规则：BackendAllowList 非空 → 必须包含 backend（显式声明可跨后端）；
// 为空 → 只归该来源的原生后端（SourceType.NativeBackend）。allow-list 里
// 出现未知后端时报错，不静默放行。
func (r *Registry) FilterBackend(backend string) ([]Skill, error) {
	if !IsKnownBackend(backend) {
		return nil, fmt.Errorf("skills: 未知后端 %q（已知：%s）", backend, strings.Join(KnownBackends, ", "))
	}
	out := make([]Skill, 0, len(r.Skills))
	for _, s := range r.Skills {
		for _, b := range s.BackendAllowList {
			if !IsKnownBackend(b) {
				return nil, fmt.Errorf("skills: skill %s 的 backendAllowList 含未知后端 %q", s.ID, b)
			}
		}
		if len(s.BackendAllowList) > 0 {
			if !containsString(s.BackendAllowList, backend) {
				continue
			}
		} else if native := s.Source.NativeBackend(); native != backend {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// ChangeKind 是两次扫描之间单个 skill 的变化类型。
type ChangeKind string

const (
	ChangeAdded   ChangeKind = "added"
	ChangeRemoved ChangeKind = "removed"
	ChangeChanged ChangeKind = "changed"
)

// Change 是 Diff 的一条结果。Before/After 允许为 nil（新增/删除）。
type Change struct {
	Kind   ChangeKind `json:"kind"`
	ID     string     `json:"id"`
	Before *Skill     `json:"before,omitempty"`
	After  *Skill     `json:"after,omitempty"`
}

// Diff 与上一次扫描结果比较，按 ID 对齐。内容或展示元数据任一变化都算
// changed；contentHash 变更是最核心的可检出信号（改一个文件即变）。
func (r *Registry) Diff(prev *Registry) []Change {
	prevByID := map[string]Skill{}
	if prev != nil {
		for _, s := range prev.Skills {
			prevByID[s.ID] = s
		}
	}
	curByID := map[string]Skill{}
	for _, s := range r.Skills {
		curByID[s.ID] = s
	}

	var changes []Change
	for _, s := range r.Skills {
		old, ok := prevByID[s.ID]
		if !ok {
			sc := s
			changes = append(changes, Change{Kind: ChangeAdded, ID: s.ID, After: &sc})
			continue
		}
		if !skillEqual(old, s) {
			o, sc := old, s
			changes = append(changes, Change{Kind: ChangeChanged, ID: s.ID, Before: &o, After: &sc})
		}
	}
	if prev != nil {
		for _, s := range prev.Skills {
			if _, ok := curByID[s.ID]; !ok {
				sc := s
				changes = append(changes, Change{Kind: ChangeRemoved, ID: s.ID, Before: &sc})
			}
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].ID < changes[j].ID })
	return changes
}

func skillEqual(a, b Skill) bool {
	if a.ContentHash != b.ContentHash || a.Version != b.Version ||
		a.Name != b.Name || a.Description != b.Description ||
		a.Source != b.Source || a.DirName != b.DirName {
		return false
	}
	if len(a.Tags) != len(b.Tags) || len(a.Examples) != len(b.Examples) ||
		len(a.BackendAllowList) != len(b.BackendAllowList) {
		return false
	}
	for i := range a.Tags {
		if a.Tags[i] != b.Tags[i] {
			return false
		}
	}
	for i := range a.Examples {
		if a.Examples[i] != b.Examples[i] {
			return false
		}
	}
	for i := range a.BackendAllowList {
		if a.BackendAllowList[i] != b.BackendAllowList[i] {
			return false
		}
	}
	return true
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
