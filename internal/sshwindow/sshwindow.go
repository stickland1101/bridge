// Package sshwindow plans one batched SSH write window from a manifest and
// pull-based desired state: all writes/pulls are validated and budgeted
// before the single connection is opened, and a converged host is a NOOP.
package sshwindow

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type Write struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Mode   string `json:"mode"`
	Size   int64  `json:"size"`
}

type Pull struct {
	Image string `json:"image"`
	Size  int64  `json:"size"`
}

type Budget struct {
	TrafficCapBytes  int64 `json:"traffic_cap_bytes"`
	TrafficUsedBytes int64 `json:"traffic_used_bytes"`
	DiskFreeBytes    int64 `json:"disk_free_bytes"`
	DiskReserveBytes int64 `json:"disk_reserve_bytes"`
}

type Manifest struct {
	WindowID     string  `json:"window_id"`
	Host         string  `json:"host"`
	SingleWriter bool    `json:"single_writer"`
	Writes       []Write `json:"writes"`
	Pulls        []Pull  `json:"pulls"`
	Budget       Budget  `json:"budget"`
}

type Observed struct {
	Files  map[string]string `json:"files"`
	Images []string          `json:"images"`
}

type PlanResult struct {
	Verdict        string   `json:"verdict"`
	Reasons        []string `json:"reasons"`
	Actions        int      `json:"actions"`
	SSHConnections int      `json:"ssh_connections"`
	TotalBytes     int64    `json:"total_bytes"`
	ManifestHash   string   `json:"manifest_hash"`
}

func Parse(data []byte) (Manifest, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func secretPath(p string) bool {
	base := p[strings.LastIndex(p, "/")+1:]
	for _, prefix := range []string{".env", "id_rsa", "id_ed25519"} {
		if base == prefix || strings.HasPrefix(base, prefix) && prefix != ".env" {
			return true
		}
	}
	return strings.Contains(p, "/.ssh/") || strings.Contains(base, "credentials")
}

func checkBudget(b Budget, total int64, add func(string)) {
	if b.TrafficCapBytes <= 0 {
		add("traffic_cap_required")
	} else if b.TrafficUsedBytes+total > b.TrafficCapBytes {
		add("traffic_budget_exceeded")
	}
	if b.DiskFreeBytes-total < b.DiskReserveBytes {
		add("disk_budget_exceeded")
	}
}

func dedupWrites(in []Write) ([]Write, bool) {
	seen := map[string]Write{}
	var out []Write
	conflict := false
	for _, w := range in {
		if prev, ok := seen[w.Path]; ok {
			if prev != w {
				conflict = true
			}
			continue
		}
		seen[w.Path] = w
		out = append(out, w)
	}
	return out, conflict
}

// Plan validates the whole manifest before any SSH connection: BLOCKED
// opens zero connections, READY batches every action into exactly one,
// and NOOP (observed == desired) opens none.
func Plan(m Manifest, obs Observed) PlanResult {
	reasons := map[string]bool{}
	add := func(r string) { reasons[r] = true }
	if m.WindowID == "" {
		add("window_id_required")
	}
	if m.Host == "" {
		add("host_required")
	}
	if !m.SingleWriter {
		add("single_writer_required")
	}
	writes, conflict := dedupWrites(m.Writes)
	if conflict {
		add("duplicate_path_conflict")
	}
	if len(writes) == 0 && len(m.Pulls) == 0 {
		add("empty_manifest")
	}
	var total int64
	for _, w := range writes {
		if !strings.HasPrefix(w.Path, "/") {
			add("path_not_absolute")
		}
		if strings.Contains(w.Path, "/../") || strings.HasSuffix(w.Path, "/..") {
			add("path_traversal")
		}
		if secretPath(w.Path) {
			add("secret_path_denied")
		}
		if !isHex64(w.SHA256) {
			add("sha256_invalid")
		}
		mode, err := strconv.ParseUint(w.Mode, 8, 32)
		if err != nil || len(w.Mode) < 3 || len(w.Mode) > 4 {
			add("mode_invalid")
		} else if mode&0o002 != 0 {
			add("mode_world_writable")
		}
		if w.Size < 0 {
			add("size_negative")
		} else {
			total += w.Size
		}
	}
	for _, p := range m.Pulls {
		idx := strings.LastIndex(p.Image, "@sha256:")
		if idx <= 0 || !isHex64(p.Image[idx+len("@sha256:"):]) {
			add("pull_not_digest_pinned")
		}
		if p.Size < 0 {
			add("size_negative")
		} else {
			total += p.Size
		}
	}
	checkBudget(m.Budget, total, add)
	res := PlanResult{TotalBytes: total, ManifestHash: ManifestHash(m), Reasons: []string{}}
	for r := range reasons {
		res.Reasons = append(res.Reasons, r)
	}
	sort.Strings(res.Reasons)
	if len(res.Reasons) > 0 {
		res.Verdict = "BLOCKED"
		return res
	}
	actions := 0
	for _, w := range writes {
		if obs.Files[w.Path] != w.SHA256 {
			actions++
		}
	}
	present := map[string]bool{}
	for _, img := range obs.Images {
		present[img] = true
	}
	for _, p := range m.Pulls {
		if !present[p.Image] {
			actions++
		}
	}
	res.Actions = actions
	if actions == 0 {
		res.Verdict = "NOOP"
		return res
	}
	res.Verdict = "READY"
	res.SSHConnections = 1
	return res
}

// ManifestHash is order-independent over writes/pulls.
func ManifestHash(m Manifest) string {
	writes, _ := dedupWrites(m.Writes)
	sort.Slice(writes, func(i, j int) bool { return writes[i].Path < writes[j].Path })
	pulls := append([]Pull(nil), m.Pulls...)
	sort.Slice(pulls, func(i, j int) bool { return pulls[i].Image < pulls[j].Image })
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%v|%+v\n", m.WindowID, m.Host, m.SingleWriter, m.Budget)
	for _, w := range writes {
		fmt.Fprintf(&b, "W %s %s %s %d\n", w.Path, w.SHA256, w.Mode, w.Size)
	}
	for _, p := range pulls {
		fmt.Fprintf(&b, "P %s %d\n", p.Image, p.Size)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
