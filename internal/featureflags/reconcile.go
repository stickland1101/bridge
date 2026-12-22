package featureflags

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// Reference is one code mention of a flag key.
type Reference struct {
	Key  string `json:"key"`
	Path string `json:"path"`
	Line int    `json:"line"`
	Kind string `json:"kind"`
}

// Alert is one reconciliation finding.
type Alert struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Flag     string `json:"flag,omitempty"`
	Detail   string `json:"detail"`
}

func (a Alert) String() string {
	flag := a.Flag
	if flag == "" {
		flag = "-"
	}
	return fmt.Sprintf("%s %s %s: %s", strings.ToUpper(a.Severity), a.Code, flag, a.Detail)
}

// ReconcileReport is the diff between the registry and code references.
type ReconcileReport struct {
	NowMS                  int64       `json:"now_ms"`
	Registry               []string    `json:"registry"`
	References             []Reference `json:"references"`
	OrphanFlags            []string    `json:"orphan_flags"`
	UnregisteredReferences []Reference `json:"unregistered_references"`
	ExpiredNotCleanup      []string    `json:"expired_not_cleanup"`
	Alerts                 []Alert     `json:"alerts"`
	OK                     bool        `json:"ok"`
}

var (
	reMarker = regexp.MustCompile(`\bflag:\s*([a-z0-9][a-z0-9._:-]{0,159})`)
	reCall   = regexp.MustCompile(`\b(?:featureflags|featureflag|flags)\.(?:Use|Get|Require|Declare|Evaluate)\(\s*(?:[^,\n)]*,\s*)?"([a-z0-9][a-z0-9._:-]{0,159})"`)
)

var scanExts = map[string]bool{
	".go": true, ".py": true, ".sh": true, ".bash": true, ".ts": true, ".tsx": true,
	".js": true, ".jsx": true, ".json": true, ".yaml": true, ".yml": true,
	".toml": true, ".md": true, ".sql": true, ".rs": true, ".java": true, ".kt": true,
}

var skipDirs = map[string]bool{
	".git": true, "vendor": true, "node_modules": true, ".bridge-preserve": true,
	"dist": true, "build": true, "__pycache__": true, ".venv": true,
}

// ScanReferences walks root for explicit flag markers and registry accessor
// calls. It never guesses from arbitrary prose, so an unrelated word cannot
// turn into a reference.
func ScanReferences(root string) ([]Reference, error) {
	var refs []Reference
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !scanExts[strings.ToLower(filepath.Ext(path))] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > 2<<20 {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		line := 0
		for sc.Scan() {
			line++
			text := sc.Text()
			for _, m := range reMarker.FindAllStringSubmatch(text, -1) {
				refs = append(refs, Reference{Key: m[1], Path: path, Line: line, Kind: "marker"})
			}
			for _, m := range reCall.FindAllStringSubmatch(text, -1) {
				refs = append(refs, Reference{Key: m[1], Path: path, Line: line, Kind: "call"})
			}
		}
		return sc.Err()
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Key != refs[j].Key {
			return refs[i].Key < refs[j].Key
		}
		if refs[i].Path != refs[j].Path {
			return refs[i].Path < refs[j].Path
		}
		return refs[i].Line < refs[j].Line
	})
	return refs, nil
}

// Reconcile compares registry rows with references and expiry state.
func Reconcile(flags []bridgedb.Flag, refs []Reference, nowMS int64) ReconcileReport {
	rep := ReconcileReport{NowMS: nowMS, Registry: []string{}, References: refs,
		OrphanFlags: []string{}, UnregisteredReferences: []Reference{}, ExpiredNotCleanup: []string{}, Alerts: []Alert{}}
	known := map[string]bridgedb.Flag{}
	for _, f := range flags {
		known[f.Key] = f
		rep.Registry = append(rep.Registry, f.Key)
	}
	sort.Strings(rep.Registry)
	referenced := map[string]bool{}
	for _, ref := range refs {
		referenced[ref.Key] = true
		if _, ok := known[ref.Key]; !ok {
			rep.UnregisteredReferences = append(rep.UnregisteredReferences, ref)
			rep.Alerts = append(rep.Alerts, Alert{Code: "unregistered-reference", Severity: "warning",
				Flag: ref.Key, Detail: fmt.Sprintf("%s:%d references a flag absent from the registry", ref.Path, ref.Line)})
		}
	}
	for _, f := range flags {
		if f.Status != bridgedb.FlagStatusRemoved && !referenced[f.Key] {
			rep.OrphanFlags = append(rep.OrphanFlags, f.Key)
			rep.Alerts = append(rep.Alerts, Alert{Code: "orphan-flag", Severity: "warning",
				Flag: f.Key, Detail: "registry entry has no code reference"})
		}
		if f.ExpiresAtMS > 0 && f.ExpiresAtMS <= nowMS &&
			f.Status != bridgedb.FlagStatusCleanup && f.Status != bridgedb.FlagStatusRemoved {
			rep.ExpiredNotCleanup = append(rep.ExpiredNotCleanup, f.Key)
			rep.Alerts = append(rep.Alerts, Alert{Code: "expired-not-cleanup", Severity: "alert",
				Flag: f.Key, Detail: fmt.Sprintf("expired at %s but status=%s", f.ExpiresAt(), f.Status)})
		}
	}
	sort.Strings(rep.OrphanFlags)
	sort.Strings(rep.ExpiredNotCleanup)
	rep.OK = len(rep.Alerts) == 0
	return rep
}
