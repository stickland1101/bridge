package piauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

// CredRefPrefix is the reference syntax understood in pi's auth.json/models.json:
//
//	"apiKey": "cred://ai/gptload"
//
// The reference is resolved on the control plane at sync time; the remote files
// only ever carry an environment reference ("$PI_CRED_KEY_<hash>") and the
// value is delivered through the child process environment (or a transient
// 0600 env file in the acp-remote/shim paths). The control-plane source files
// and the remote copies never contain the plaintext key.
const CredRefPrefix = "cred://"

// CredResolver resolves one cred://<entry> reference to its secret. It must
// audit the read (KeyStore.ResolveEntrySecret does) and return an error on any
// failure so the sync is fail-closed.
type CredResolver func(entry string) (string, error)

// CredEnvVar returns the deterministic environment variable name for an entry.
// The entry name is hashed instead of embedded so arbitrary keystore names can
// never inject characters into a shell or an env key. The output matches
// ^[A-Z][A-Z0-9_]*$ and is always a valid pi "$VAR" reference.
func CredEnvVar(entry string) string {
	sum := sha256.Sum256([]byte(entry))
	return "PI_CRED_KEY_" + strings.ToUpper(hex.EncodeToString(sum[:8]))
}

// ParseCredRef reports whether s is a cred:// reference and returns the entry
// name. Surrounding whitespace is tolerated for the prefix check, but names
// containing whitespace/control characters are rejected so a malformed value
// can never reach the environment.
func ParseCredRef(s string) (string, bool) {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, CredRefPrefix) {
		return "", false
	}
	entry := strings.TrimPrefix(t, CredRefPrefix)
	if entry == "" || entry != strings.TrimSpace(entry) {
		return "", false
	}
	for _, r := range entry {
		if r <= 0x20 || r == 0x7f {
			return "", false
		}
	}
	return entry, true
}

// newKeystoreCredResolver builds a lazy keystore resolver from env-file-aware
// lookup. No keystore is opened unless a cred:// reference is actually seen.
//
// Configuration (same env-file-first lookup as acp-remote):
//
//	BRIDGE_PI_CRED_STORE    directory holding keys.json
//	BRIDGE_PI_CRED_KEY_FILE 0600 master key file
//	BRIDGE_PI_CRED_AUDIT    optional audit.jsonl path (default <store>/audit.jsonl)
//
// When BRIDGE_CRED_AUDIT_JSONL=off, the resolve audit goes through the unified
// cred_events sink (BRIDGE_DB / BRIDGE_CRED_EVENTS_DB / DefaultPath) instead.
func newKeystoreCredResolver(lookup func(string) string) CredResolver {
	if lookup == nil {
		lookup = os.Getenv
	}
	var once sync.Once
	var ks *credbroker.KeyStore
	var openErr error
	open := func() error {
		storeDir := strings.TrimSpace(expandHome(lookup("BRIDGE_PI_CRED_STORE")))
		keyFile := strings.TrimSpace(expandHome(lookup("BRIDGE_PI_CRED_KEY_FILE")))
		if storeDir == "" || keyFile == "" {
			return fmt.Errorf("cred:// 需要 BRIDGE_PI_CRED_STORE 与 BRIDGE_PI_CRED_KEY_FILE")
		}
		master, err := credbroker.LoadKeyMaster(keyFile)
		if err != nil {
			return err
		}
		jsonlOff := auditJSONLDisabled(lookup("BRIDGE_CRED_AUDIT_JSONL"))
		auditPath := strings.TrimSpace(expandHome(lookup("BRIDGE_PI_CRED_AUDIT")))
		if jsonlOff {
			auditPath = ""
		} else if auditPath == "" {
			auditPath = filepath.Join(storeDir, "audit.jsonl")
		}
		audit, err := credbroker.OpenAuditLog(auditPath)
		if err != nil {
			return err
		}
		if jsonlOff {
			dbPath := strings.TrimSpace(expandHome(lookup("BRIDGE_CRED_EVENTS_DB")))
			if dbPath == "" {
				dbPath = strings.TrimSpace(expandHome(lookup("BRIDGE_DB")))
			}
			if dbPath == "" {
				dbPath = credevents.DefaultPath()
			}
			sink := credevents.OpenSink(credevents.Options{Path: dbPath})
			audit.SetSink(credevents.NewBrokerAuditSink(sink))
			audit.SetFileEnabled(false)
		}
		ks, err = credbroker.OpenKeyStore(filepath.Join(storeDir, credbroker.KeystoreFile), master, audit)
		return err
	}
	return func(entry string) (string, error) {
		once.Do(func() { openErr = open() })
		if openErr != nil {
			return "", openErr
		}
		e, err := ks.Get(entry)
		if err != nil {
			return "", err
		}
		if e.Kind != credbroker.KindAI && e.Kind != credbroker.KindAPI {
			return "", fmt.Errorf("cred-keystore: entry %q kind %q cannot be injected as a pi provider key (need ai or api)", entry, e.Kind)
		}
		if e.Status == "expired" {
			return "", fmt.Errorf("cred-keystore: entry %q is expired", entry)
		}
		secret, err := ks.ResolveEntrySecret(entry)
		if err != nil {
			return "", err
		}
		if err := checkEnvSecret(secret); err != nil {
			return "", fmt.Errorf("cred-keystore: entry %q: %w", entry, err)
		}
		return secret, nil
	}
}

func auditJSONLDisabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// checkEnvSecret mirrors keystore.checkKeySecret (single line, no NUL, no
// surrounding whitespace). A secret that cannot be rendered into a 0600 env
// file is refused rather than truncated or escaped silently.
func checkEnvSecret(secret string) error {
	if secret == "" {
		return fmt.Errorf("secret value is empty")
	}
	if len(secret) > 64<<10 {
		return fmt.Errorf("secret value is larger than 64 KiB")
	}
	if strings.ContainsAny(secret, "\r\n\x00") {
		return fmt.Errorf("secret value must be a single line without NUL")
	}
	if strings.TrimSpace(secret) != secret {
		return fmt.Errorf("secret value has leading/trailing whitespace")
	}
	return nil
}

// rewriteCredRefs replaces cred:// references in auth.json/models.json with
// "$PI_CRED_KEY_<hash>" and records the resolved value in env under the same
// key. It never logs or embeds the value in the returned JSON. Returns the
// rewritten bytes, whether anything changed and how many references were
// rewritten.
func rewriteCredRefs(fileName string, raw []byte, resolve CredResolver, env map[string]string) ([]byte, bool, int, error) {
	if !bytes.Contains(raw, []byte(CredRefPrefix)) {
		return raw, false, 0, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return raw, false, 0, fmt.Errorf("%s: 解析以改写 cred:// 失败: %w", fileName, err)
	}
	cache := map[string]string{}
	resolveEntry := func(entry string) (string, error) {
		if sec, ok := cache[entry]; ok {
			return sec, nil
		}
		sec, err := resolve(entry)
		if err != nil {
			return "", err
		}
		if err := checkEnvSecret(sec); err != nil {
			return "", err
		}
		cache[entry] = sec
		return sec, nil
	}
	refs := 0
	var walk func(field string, obj map[string]any) error
	rewriteValue := func(field, raw string) (string, bool, error) {
		entry, ok := ParseCredRef(raw)
		if !ok {
			return "", false, nil
		}
		sec, err := resolveEntry(entry)
		if err != nil {
			return "", false, fmt.Errorf("%s: %s cred://%s: %w", fileName, field, entry, err)
		}
		varName := CredEnvVar(entry)
		if prev, exists := env[varName]; exists && prev != sec {
			return "", false, fmt.Errorf("%s: %s: cred env collision for %s", fileName, field, varName)
		}
		env[varName] = sec
		refs++
		return "$" + varName, true, nil
	}
	rewriteHeaders := func(prefix string, obj map[string]any) error {
		headers, ok := obj["headers"].(map[string]any)
		if !ok {
			return nil
		}
		for k, v := range headers {
			s, ok := v.(string)
			if !ok {
				continue
			}
			nv, changed, err := rewriteValue(prefix+".headers."+k, s)
			if err != nil {
				return err
			}
			if changed {
				headers[k] = nv
			}
		}
		return nil
	}
	rewriteProvider := func(prefix string, obj map[string]any) error {
		for _, key := range []string{"apiKey", "key"} {
			s, ok := obj[key].(string)
			if !ok {
				continue
			}
			nv, changed, err := rewriteValue(prefix+"."+key, s)
			if err != nil {
				return err
			}
			if changed {
				obj[key] = nv
			}
		}
		return rewriteHeaders(prefix, obj)
	}
	walk = func(field string, obj map[string]any) error {
		return rewriteProvider(field, obj)
	}
	switch fileName {
	case "models.json":
		if providers, ok := root["providers"].(map[string]any); ok {
			names := make([]string, 0, len(providers))
			for name := range providers {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				pobj, ok := providers[name].(map[string]any)
				if !ok {
					continue
				}
				if err := walk("providers."+name, pobj); err != nil {
					return raw, false, 0, err
				}
			}
		}
	case "auth.json":
		names := make([]string, 0, len(root))
		for name := range root {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			pobj, ok := root[name].(map[string]any)
			if !ok {
				continue
			}
			if err := walk(name, pobj); err != nil {
				return raw, false, 0, err
			}
		}
	default:
		return raw, false, 0, nil
	}
	if refs == 0 {
		return raw, false, 0, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return raw, false, 0, fmt.Errorf("%s: 序列化 cred:// 改写结果失败: %w", fileName, err)
	}
	return buf.Bytes(), true, refs, nil
}

// envPairs returns sorted KEY=VALUE pairs for a resolved env map.
func envPairs(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// RenderEnvFile renders KEY=VALUE pairs as a POSIX sh-sourceable 0600 file.
// It mirrors acp-remote's renderEnvFile (single-quote escaping, rejects
// newline/NUL/surrounding whitespace, validates key names). Values stay out
// of argv and are deleted by the session wrapper after exit.
func RenderEnvFile(pairs []string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("# generated by bridge pi-cred injection; deleted by the wrapper after exit\n")
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !validEnvKey(k) {
			return nil, fmt.Errorf("非法环境变量名: %q", k)
		}
		if err := checkEnvSecret(v); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		b.WriteString(k)
		b.WriteString("='")
		b.WriteString(strings.ReplaceAll(v, "'", `'\''`))
		b.WriteString("'\n")
	}
	return b.Bytes(), nil
}

func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if i == 0 {
			if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
				return false
			}
			continue
		}
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// MergeEnvPairs merges base and extra KEY=VALUE slices; later entries (extra)
// override earlier ones with the same key, preserving first-seen order.
func MergeEnvPairs(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	idx := map[string]int{}
	add := func(pair string) {
		k, _, _ := strings.Cut(pair, "=")
		if i, ok := idx[k]; ok {
			out[i] = pair
			return
		}
		idx[k] = len(out)
		out = append(out, pair)
	}
	for _, p := range base {
		add(p)
	}
	for _, p := range extra {
		add(p)
	}
	return out
}
