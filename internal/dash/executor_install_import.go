package dash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	executorImportMaxBytes = 1 << 20 // 单个导入文件上限 1 MiB
	executorImportTimeout  = 15 * time.Second
	executorGitTimeout     = 30 * time.Second
	executorImportMaxURL   = 2048
)

var (
	executorProfileNameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)
	executorSecretKeyRe   = regexp.MustCompile(`(?i)(token|password|passwd|secret|api[_-]?key|access[_-]?key|client[_-]?secret|credential|authorization|private[_-]?key)`)
	executorURLSecretRe   = regexp.MustCompile(`(?i)https?://[^/\s:@]+:[^@\s]+@`)
	executorMCPNameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.[a-z0-9-]+/[a-z0-9][a-z0-9._-]*$`)
	executorAgentNameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	executorSkillNameRe   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)
)

// assertNoCredentials 与 colab-lab loader 的规则保持一致：递归拒绝凭据字段，
// bool 值（isSecret 这类能力开关）装不下凭据，跳过。
func assertNoCredentials(value any, at string) error {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if _, isBool := item.(bool); !isBool && !emptyAny(item) && executorSecretKeyRe.MatchString(key) {
				return fmt.Errorf("%s.%s 不允许出现凭据字段", at, key)
			}
			if err := assertNoCredentials(item, at+"."+key); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range v {
			if err := assertNoCredentials(item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case string:
		if executorURLSecretRe.MatchString(v) {
			return fmt.Errorf("%s 不允许 URL 内联凭据", at)
		}
	}
	return nil
}

func emptyAny(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// scanExecutorOverlay 读取 <config-dir>/manifests 下新增/覆盖的单元。
// 读不懂的文件不让整个页面失败：登记成不可用并回一条错误。
func scanExecutorOverlay(root string) ([]execCatalogItem, []string) {
	items := []execCatalogItem{}
	errs := []string{}
	add := func(section, rel string) {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return
		}
		meta, name, err := executorManifestMeta(section, raw)
		item := execCatalogItem{
			Key: rel, Section: section, Source: "overlay", Available: true,
		}
		if section == "skills" {
			item.Dir = rel
		} else {
			item.Manifest = rel
		}
		if err != nil {
			item.Error = err.Error()
			item.Available = false
			item.Name = filepath.Base(rel)
			items = append(items, item)
			errs = append(errs, rel+"："+err.Error())
			return
		}
		item.Name = name
		if item.Name == "" {
			item.Name = filepath.Base(rel)
		}
		item.Description = asString(meta["description"])
		if b, ok := asBool(meta["enabled"]); ok {
			item.EnabledDefault = b
		} else if section == "skills" {
			item.EnabledDefault = true
		}
		items = append(items, item)
	}
	for _, section := range []string{"agents", "artifacts"} {
		matches, _ := filepath.Glob(filepath.Join(root, section, "*.json"))
		for _, m := range matches {
			rel, err := filepath.Rel(root, m)
			if err != nil {
				continue
			}
			add(section, filepath.ToSlash(rel))
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(root, "mcp", "*", "server.json")); len(matches) > 0 {
		for _, m := range matches {
			rel, err := filepath.Rel(root, m)
			if err != nil {
				continue
			}
			add("mcp", filepath.ToSlash(rel))
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(root, "skills", "*", "SKILL.md")); len(matches) > 0 {
		for _, m := range matches {
			rel, err := filepath.Rel(root, filepath.Dir(m))
			if err != nil {
				continue
			}
			add("skills", filepath.ToSlash(rel))
		}
	}
	return items, errs
}

// executorManifestMeta 从 manifest 文本抽 name/description/kind 等展示字段。
func executorManifestMeta(section string, raw []byte) (map[string]any, string, error) {
	switch section {
	case "skills":
		text := string(raw)
		meta, err := parseSkillFrontmatter(text)
		if err != nil {
			return nil, "", err
		}
		return meta, asString(meta["name"]), nil
	default:
		doc, err := parseExecutorDoc(raw)
		if err != nil {
			return nil, "", err
		}
		if err := assertNoCredentials(doc, "manifest"); err != nil {
			return nil, "", err
		}
		return doc, asString(doc["name"]), nil
	}
}

func parseSkillFrontmatter(text string) (map[string]any, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, fmt.Errorf("SKILL.md 缺少 frontmatter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, fmt.Errorf("SKILL.md frontmatter 未闭合")
	}
	var front map[string]any
	if err := yaml.Unmarshal([]byte(strings.Join(lines[1:end], "\n")), &front); err != nil {
		return nil, fmt.Errorf("SKILL.md frontmatter 解析失败：%w", err)
	}
	if front == nil {
		return nil, fmt.Errorf("SKILL.md frontmatter 为空")
	}
	return front, nil
}

type executorImportRequest struct {
	Kind    string `json:"kind"` // auto | agents | mcp | skills
	URL     string `json:"url"`
	Profile string `json:"profile"`
}

type executorImportResult struct {
	OK       bool   `json:"ok"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Manifest string `json:"manifest"`
	Profile  string `json:"profile"`
}

func (c *Collector) handleExecutorImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只接受 POST"})
		return
	}
	if !c.requireAdmin(w, r, "executor-install", "import") {
		return
	}
	var req executorImportRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	cfgPath := c.executorConfigPath()
	if _, err := os.Stat(cfgPath); err != nil {
		if os.IsNotExist(err) {
			writeJSONStatus(w, http.StatusConflict, map[string]any{
				"ok": false, "error": "运行时配置尚未创建：请先在执行端安装页保存 profile，再导入单元",
			})
			return
		}
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	u, err := validateExecutorImportURL(req.URL)
	if err != nil {
		c.audit(r, "executor-install", "import", false, err.Error())
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	fetch := c.cfg.ExecutorFetch
	var raw []byte
	var ctype string
	if fetch == nil {
		if looksLikeGitRepoURL(u) {
			gctx, cancel := context.WithTimeout(r.Context(), executorGitTimeout)
			defer cancel()
			var src string
			raw, ctype, src, err = fetchGitRepoManifest(gctx, u)
			if err != nil {
				c.audit(r, "executor-install", "import", false, err.Error())
				writeJSONStatus(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			c.finishExecutorImport(w, r, req, src, ctype, raw)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), executorImportTimeout)
		defer cancel()
		raw, ctype, err = executorDefaultFetch(ctx, u.String())
	} else {
		raw, ctype, err = fetch(r.Context(), u.String())
	}
	if err != nil {
		c.audit(r, "executor-install", "import", false, err.Error())
		writeJSONStatus(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	c.finishExecutorImport(w, r, req, u.String(), ctype, raw)
}

func (c *Collector) finishExecutorImport(w http.ResponseWriter, r *http.Request, req executorImportRequest, source, ctype string, raw []byte) {
	if len(raw) == 0 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "导入地址返回空内容"})
		return
	}
	if len(raw) > executorImportMaxBytes {
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]any{
			"ok": false, "error": fmt.Sprintf("导入内容超过 %d 字节上限", executorImportMaxBytes),
		})
		return
	}
	kind, name, err := validateImportedExecutorUnit(req.Kind, source, ctype, raw)
	if err != nil {
		c.audit(r, "executor-install", "import", false, err.Error())
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	res, err := c.installExecutorUnit(req.Profile, kind, name, raw)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errConfigConflict) {
			status = http.StatusConflict
		}
		c.audit(r, "executor-install", "import", false, err.Error())
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	c.audit(r, "executor-install", "import", true, "")
	writeJSON(w, map[string]any{"ok": true, "imported": res, "view": c.executorViewOf()})
}

// installExecutorUnit 在配置写锁内二次查重、写 overlay manifest、更新 profile。
// 网络拉取在锁外完成，避免慢请求堵住普通保存。
func (c *Collector) installExecutorUnit(profile, kind, name string, raw []byte) (executorImportResult, error) {
	cfgPath := c.executorConfigPath()
	root := c.executorManifestRoot()
	var out executorImportResult
	err := c.withExecutorWrite(cfgPath, "", func() error {
		base, err := os.ReadFile(cfgPath)
		if err != nil {
			return fmt.Errorf("读取 executor.yaml 失败：%w", err)
		}
		doc, err := parseExecutorDoc(base)
		if err != nil {
			return fmt.Errorf("现有 executor.yaml 解析失败：%w", err)
		}
		profiles := asMap(doc["profiles"])
		if profile == "" {
			profile = asString(doc["default_profile"])
		}
		pm := asMap(profiles[profile])
		if pm == nil {
			return fmt.Errorf("profile %q 不存在", profile)
		}

		var section, rel, target string
		switch kind {
		case "agents":
			section, rel = "agents", "agents/"+name+".json"
			target = filepath.Join(root, filepath.FromSlash(rel))
		case "mcp":
			section = "mcp"
			dirName := executorMCPDirName(name)
			rel = "mcp/" + dirName + "/server.json"
			target = filepath.Join(root, filepath.FromSlash(rel))
		case "skills":
			section, rel = "skills", "skills/"+name
			target = filepath.Join(root, filepath.FromSlash(rel), "SKILL.md")
		default:
			return fmt.Errorf("不支持的单元类型 %q", kind)
		}
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("overlay 中已存在同名单元（%s），不覆盖；如需更新请先手工删除旧文件", rel)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("检查 overlay 目标失败：%w", err)
		}
		for _, row := range asSlice(pm[section]) {
			entry := asMap(row)
			if entry == nil {
				continue
			}
			if executorUnitKey(entry) == rel {
				return fmt.Errorf("profile %q 已引用 %s，不重复导入", profile, rel)
			}
		}

		entry := map[string]any{"enabled": true}
		if kind == "skills" {
			entry["dir"] = rel
		} else {
			entry["manifest"] = rel
		}
		pm[section] = append(asSlice(pm[section]), entry)
		profiles[profile] = pm
		doc["profiles"] = profiles
		if err := validateExecutorDoc(doc); err != nil {
			return err
		}
		out = executorImportResult{OK: true, Kind: kind, Name: name, Path: target, Profile: profile}
		if kind == "skills" {
			out.Manifest = rel
		} else {
			out.Manifest = rel
		}

		body, err := marshaledImportBody(kind, raw)
		if err != nil {
			return err
		}
		if err := atomicWriteFile(target, body); err != nil {
			return fmt.Errorf("写入 overlay manifest 失败：%w", err)
		}
		cfgOut, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			_ = os.Remove(target)
			return err
		}
		cfgOut = append(cfgOut, '\n')
		if _, err := backupFileKeep(cfgPath, executorBackupKeep); err != nil {
			_ = os.Remove(target)
			return fmt.Errorf("备份 executor.yaml 失败：%w", err)
		}
		if err := atomicWriteFile(cfgPath, cfgOut); err != nil {
			_ = os.Remove(target)
			return fmt.Errorf("写入 executor.yaml 失败：%w", err)
		}
		return nil
	})
	return out, err
}

func marshaledImportBody(kind string, raw []byte) ([]byte, error) {
	if kind == "skills" {
		return raw, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("manifest 不是合法 JSON：%w", err)
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func executorMCPDirName(name string) string {
	s := strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(strings.ToLower(name))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		out = "mcp-server"
	}
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}

func validateExecutorImportURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("缺少导入地址")
	}
	if len(raw) > executorImportMaxURL {
		return nil, fmt.Errorf("导入地址过长")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("导入地址非法：%w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("导入地址只允许 https")
	}
	if u.User != nil {
		return nil, fmt.Errorf("导入地址禁止携带 userinfo（用户名/口令）")
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("导入地址缺少主机名")
	}
	if ip := net.ParseIP(host); ip != nil && !isPublicImportIP(ip) {
		return nil, fmt.Errorf("导入地址指向非公网 IP：%s", host)
	}
	return u, nil
}

// isPublicImportIP 拒绝回环/私网/链路本地/组播/保留段，防 SSRF。
func isPublicImportIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // 0.0.0.0/8
			return false
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // 100.64/10 CGNAT
			return false
		case v4[0] == 169 && v4[1] == 254: // 169.254/16
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0/24
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 2: // 192.0.2/24
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // 198.18/15
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100: // 198.51.100/24
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113: // 203.0.113/24
			return false
		case v4[0] >= 240: // 240/4 + 255.255.255.255
			return false
		}
	}
	return true
}

// executorDefaultFetch 是生产环境的导入拉取：https、禁 userinfo、DNS 解析后
// 只连公网 IP、禁代理、限制大小与超时、重定向逐跳复验。
func executorDefaultFetch(ctx context.Context, raw string) ([]byte, string, error) {
	u, err := validateExecutorImportURL(raw)
	if err != nil {
		return nil, "", err
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("解析导入地址失败：%w", err)
			}
			for _, cand := range ips {
				if !isPublicImportIP(cand.IP) {
					continue
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(cand.IP.String(), port))
			}
			return nil, fmt.Errorf("导入地址解析不到公网 IP")
		},
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		MaxIdleConns:          2,
		IdleConnTimeout:       30 * time.Second,
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   executorImportTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("导入地址重定向过多")
			}
			_, err := validateExecutorImportURL(req.URL.String())
			return err
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "bridge-dash-executor-import/1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("拉取导入地址失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", fmt.Errorf("拉取导入地址失败：HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, executorImportMaxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("读取导入内容失败：%w", err)
	}
	if len(body) > executorImportMaxBytes {
		return nil, "", fmt.Errorf("导入内容超过 %d 字节上限", executorImportMaxBytes)
	}
	return body, resp.Header.Get("Content-Type"), nil
}

func looksLikeGitRepoURL(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	p := strings.TrimSuffix(u.Path, "/")
	if strings.HasSuffix(strings.ToLower(p), ".git") {
		return true
	}
	seg := strings.Split(strings.Trim(p, "/"), "/")
	switch host {
	case "github.com", "gitlab.com", "gitee.com":
		return len(seg) == 2
	}
	return false
}

// fetchGitRepoManifest 只 clone 仓库并读取 SKILL.md / server.json / agent.json /
// manifest.json，不执行仓库里的任何代码（hooks/submodule 全部关掉）。
func fetchGitRepoManifest(ctx context.Context, u *url.URL) ([]byte, string, string, error) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return nil, "", "", fmt.Errorf("导入 git 仓库需要容器内有 git（当前不可用）")
	}
	if err := ensurePublicImportHost(ctx, u.Hostname()); err != nil {
		return nil, "", "", err
	}
	tmp, err := os.MkdirTemp("", "bridge-executor-import-*")
	if err != nil {
		return nil, "", "", err
	}
	defer os.RemoveAll(tmp)
	cmd := exec.CommandContext(ctx, gitBin,
		"-c", "core.hooksPath=/dev/null",
		"-c", "protocol.file.allow=never",
		"-c", "submodule.recurse=false",
		"-c", "http.followRedirects=false",
		"clone", "--depth", "1", "--single-branch", "--no-tags", u.String(), tmp,
	)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false",
		"GIT_SSH_COMMAND=/bin/false", "GIT_CONFIG_NOSYSTEM=1",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return nil, "", "", fmt.Errorf("git clone 失败：%v %s", err, msg)
	}
	candidates := []string{}
	for _, name := range []string{"SKILL.md", "server.json", "agent.json", "manifest.json"} {
		p := filepath.Join(tmp, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			candidates = append(candidates, p)
		}
	}
	if len(candidates) == 0 {
		// 允许一层子目录（如 skill-name/SKILL.md），但仍然只认固定文件名。
		_ = filepath.WalkDir(tmp, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if strings.Contains(p, string(filepath.Separator)+".git"+string(filepath.Separator)) {
				return nil
			}
			switch d.Name() {
			case "SKILL.md", "server.json", "agent.json", "manifest.json":
				rel, _ := filepath.Rel(tmp, p)
				if strings.Count(rel, string(filepath.Separator)) <= 1 {
					candidates = append(candidates, p)
				}
			}
			return nil
		})
	}
	candidates = uniqueStrings(candidates)
	if len(candidates) == 0 {
		return nil, "", "", fmt.Errorf("git 仓库根目录（或一层子目录）没有 SKILL.md / server.json / agent.json / manifest.json")
	}
	if len(candidates) > 1 {
		names := make([]string, 0, len(candidates))
		for _, p := range candidates {
			rel, _ := filepath.Rel(tmp, p)
			names = append(names, filepath.ToSlash(rel))
		}
		return nil, "", "", fmt.Errorf("git 仓库里找到多个可导入文件（%s），请改用单文件直链", strings.Join(names, ", "))
	}
	p := candidates[0]
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, "", "", err
	}
	if len(raw) > executorImportMaxBytes {
		return nil, "", "", fmt.Errorf("导入内容超过 %d 字节上限", executorImportMaxBytes)
	}
	rel, _ := filepath.Rel(tmp, p)
	return raw, "", u.String() + "#" + filepath.ToSlash(rel), nil
}

// ensurePublicImportHost 解析主机名，要求全部地址都是公网，避免 git 在
// 解析到私网/回环地址后直连。DNS 仍可能在后续变化，这里只能挡住解析时
// 已经指向内网的地址；https 直链另有逐次 dial 时的同规则校验。
func ensurePublicImportHost(ctx context.Context, host string) error {
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicImportIP(ip) {
			return fmt.Errorf("导入地址指向非公网 IP：%s", host)
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("解析导入地址失败：%w", err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("导入地址解析不到 IP")
	}
	for _, cand := range ips {
		if !isPublicImportIP(cand.IP) {
			return fmt.Errorf("导入地址解析到非公网 IP：%s → %s", host, cand.IP)
		}
	}
	return nil
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// validateImportedExecutorUnit 识别类型并校验必填字段/凭据/名称。
func validateImportedExecutorUnit(requested, source, ctype string, raw []byte) (kind, name string, err error) {
	requested = strings.ToLower(strings.TrimSpace(requested))
	switch requested {
	case "", "auto", "agent", "agents":
		requested = "auto"
	case "mcp":
	case "skill", "skills":
		requested = "skills"
	default:
		return "", "", fmt.Errorf("导入类型只能是 auto/agents/mcp/skills")
	}
	kind = detectExecutorImportKind(requested, source, ctype, raw)
	switch kind {
	case "agents":
		name, err = validateImportedAgentManifest(raw)
	case "mcp":
		name, err = validateImportedMCPManifest(raw)
	case "skills":
		name, err = validateImportedSkillManifest(raw)
	default:
		return "", "", fmt.Errorf("无法识别导入内容类型：请显式选择 agents/mcp/skills")
	}
	if err != nil {
		return "", "", err
	}
	return kind, name, nil
}

func detectExecutorImportKind(requested, source, ctype string, raw []byte) string {
	if requested == "agents" || requested == "mcp" || requested == "skills" {
		return requested
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "---") || strings.HasSuffix(strings.ToLower(source), "/skill.md") {
		return "skills"
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err == nil {
		if _, ok := doc["packages"]; ok {
			return "mcp"
		}
		if _, ok := doc["remotes"]; ok {
			return "mcp"
		}
		if k := asString(doc["kind"]); k == "mcp" {
			return "mcp"
		}
		if k := asString(doc["kind"]); k == "agent" || asString(doc["kind"]) == "agents" {
			return "agents"
		}
		if inst := asString(doc["installer"]); inst == "mcp" {
			return "mcp"
		}
		if _, ok := doc["source"]; ok {
			return "agents"
		}
	}
	if strings.Contains(strings.ToLower(ctype), "markdown") {
		return "skills"
	}
	return ""
}

func validateImportedAgentManifest(raw []byte) (string, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("agent manifest 不是合法 JSON：%w", err)
	}
	if err := assertNoCredentials(doc, "manifest"); err != nil {
		return "", err
	}
	name := strings.TrimSpace(asString(doc["name"]))
	if !executorAgentNameRe.MatchString(name) {
		return "", fmt.Errorf("agent manifest.name 非法：%q（小写字母数字 . _ -）", name)
	}
	if k := asString(doc["kind"]); k != "" && k != "agent" && k != "agents" {
		return "", fmt.Errorf("agent manifest.kind 必须是 agent")
	}
	if strings.TrimSpace(asString(doc["installer"])) == "" {
		return "", fmt.Errorf("agent manifest 缺少 installer")
	}
	if asMap(doc["source"]) == nil && asMap(doc["artifact"]) == nil {
		return "", fmt.Errorf("agent manifest 缺少 source 或 artifact")
	}
	if strings.TrimSpace(asString(doc["version"])) == "" {
		return "", fmt.Errorf("agent manifest 缺少 version")
	}
	return name, nil
}

func validateImportedMCPManifest(raw []byte) (string, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("MCP server.json 不是合法 JSON：%w", err)
	}
	if err := assertNoCredentials(doc, "manifest"); err != nil {
		return "", err
	}
	name := strings.TrimSpace(asString(doc["name"]))
	if !executorMCPNameRe.MatchString(name) {
		return "", fmt.Errorf("MCP name 非法：%q（需为反向域名/名字，如 io.github.user/server）", name)
	}
	if strings.TrimSpace(asString(doc["version"])) == "" {
		return "", fmt.Errorf("MCP server.json 缺少 version")
	}
	packages := asSlice(doc["packages"])
	remotes := asSlice(doc["remotes"])
	if len(packages) == 0 && len(remotes) == 0 {
		return "", fmt.Errorf("MCP server.json 缺少 packages 或 remotes")
	}
	for i, row := range packages {
		pkg := asMap(row)
		if pkg == nil || strings.TrimSpace(asString(pkg["identifier"])) == "" {
			return "", fmt.Errorf("MCP packages[%d] 缺少 identifier", i)
		}
		if tr := asMap(pkg["transport"]); tr != nil && strings.TrimSpace(asString(tr["type"])) == "" {
			return "", fmt.Errorf("MCP packages[%d].transport 缺少 type", i)
		}
	}
	for i, row := range remotes {
		remote := asMap(row)
		if remote == nil || strings.TrimSpace(asString(remote["url"])) == "" {
			return "", fmt.Errorf("MCP remotes[%d] 缺少 url", i)
		}
	}
	return name, nil
}

func validateImportedSkillManifest(raw []byte) (string, error) {
	front, err := parseSkillFrontmatter(string(raw))
	if err != nil {
		return "", err
	}
	if err := assertNoCredentials(front, "SKILL.md frontmatter"); err != nil {
		return "", err
	}
	name := strings.TrimSpace(asString(front["name"]))
	if !executorSkillNameRe.MatchString(name) {
		return "", fmt.Errorf("SKILL.md name 非法：%q（小写字母数字连字符）", name)
	}
	if strings.TrimSpace(asString(front["description"])) == "" {
		return "", fmt.Errorf("SKILL.md 缺少 description")
	}
	if executorURLSecretRe.MatchString(string(raw)) {
		return "", fmt.Errorf("SKILL.md 不允许 URL 内联凭据")
	}
	return name, nil
}
