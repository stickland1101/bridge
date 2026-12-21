package backtest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Candidate tree format constants.
const (
	TreeVersion = "backtest/candidate-tree/v1"
	RootNodeID  = "$root"
)

// Node kinds in the candidate tree.
const (
	NodeKindRoot      = "root"
	NodeKindStage     = "stage"
	NodeKindCandidate = "candidate"
)

// StageNodeID returns the structural node ID for a backtest stage.
func StageNodeID(t Type) string { return "$stage:" + string(t) }

// Candidate is one catalog entry: a task selector plus metadata to pass to the
// lane queue.
type Candidate struct {
	ID        string   `json:"id"`
	Type      Type     `json:"type"`
	Selectors []string `json:"selectors,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
	Priority  int      `json:"priority,omitempty"`
	EstMB     int64    `json:"est_mb,omitempty"`
	AgentType string   `json:"agent_type,omitempty"`
	PromptRef string   `json:"prompt_ref,omitempty"`
	Model     string   `json:"model,omitempty"`
}

// PlanInput is the catalog plus the changed paths used to select candidates.
type PlanInput struct {
	ChangedPaths []string    `json:"changed_paths,omitempty"`
	Candidates   []Candidate `json:"candidates,omitempty"`
}

// Node is one structural or candidate node in the canonical pre-order tree.
type Node struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Type      Type     `json:"type,omitempty"`
	TaskClass string   `json:"task_class,omitempty"`
	Parent    string   `json:"parent,omitempty"`
	Children  []string `json:"children,omitempty"`
	Selectors []string `json:"selectors,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
	Priority  int      `json:"priority,omitempty"`
	EstMB     int64    `json:"est_mb,omitempty"`
	AgentType string   `json:"agent_type,omitempty"`
	PromptRef string   `json:"prompt_ref,omitempty"`
	Model     string   `json:"model,omitempty"`
}

// Tree is the deterministic selected-task tree with a sha256 digest over its
// canonical JSON. The digest covers the selected task tree, not the Git change.
type Tree struct {
	Version string `json:"version"`
	RootID  string `json:"root_id"`
	Digest  string `json:"digest"`
	Nodes   []Node `json:"nodes"`
}

// Candidates returns candidate nodes in canonical pre-order.
func (t *Tree) Candidates() []Node {
	if t == nil {
		return nil
	}
	out := make([]Node, 0, len(t.Nodes))
	for _, n := range t.Nodes {
		if n.Kind == NodeKindCandidate {
			out = append(out, n)
		}
	}
	return out
}

// Node looks up one node by ID.
func (t *Tree) Node(id string) (Node, bool) {
	if t == nil {
		return Node{}, false
	}
	for _, n := range t.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

// VerifyDigest recomputes the digest over the current nodes and checks the
// structural version/root header. Gates must reject trees whose digest fails.
func (t *Tree) VerifyDigest() bool {
	if t == nil || t.Version != TreeVersion || t.RootID != RootNodeID {
		return false
	}
	got, err := treeDigest(t.Nodes)
	return err == nil && got == t.Digest
}

type planCandidate struct {
	id        string
	typ       Type
	selectors []string
	dependsOn []string
	priority  int
	estMB     int64
	agentType string
	promptRef string
	model     string
}

var candidateIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// BuildTree validates the catalog, selects candidates matching changed paths,
// closes over their dependencies, and emits a canonical pre-order tree.
//
// Selection is repo-relative: glob segments use path.Match, and a whole "**"
// segment matches zero or more path segments. An empty selector list means the
// candidate is always selected. Dependencies are pulled in transitively even
// when their own selectors do not match. Dependencies may only point to the
// same or an earlier stage (check < gate < post).
func BuildTree(input PlanInput) (*Tree, error) {
	changed := make([]string, 0, len(input.ChangedPaths))
	seenPaths := make(map[string]bool, len(input.ChangedPaths))
	for _, raw := range input.ChangedPaths {
		p, err := cleanRepoPath(raw)
		if err != nil {
			return nil, err
		}
		if !seenPaths[p] {
			seenPaths[p] = true
			changed = append(changed, p)
		}
	}

	candidates := make(map[string]*planCandidate, len(input.Candidates))
	ids := make([]string, 0, len(input.Candidates))
	for _, raw := range input.Candidates {
		if !candidateIDPattern.MatchString(raw.ID) {
			return nil, fmt.Errorf("backtest: invalid candidate id %q", raw.ID)
		}
		id := raw.ID
		if _, dup := candidates[id]; dup {
			return nil, fmt.Errorf("backtest: duplicate candidate id %q", id)
		}
		if !raw.Type.Valid() {
			return nil, fmt.Errorf("backtest: candidate %q has invalid type %q", id, raw.Type)
		}
		if raw.EstMB < 0 {
			return nil, fmt.Errorf("backtest: candidate %q has negative est_mb", id)
		}
		selectors, err := normalizeSelectors(raw.Selectors)
		if err != nil {
			return nil, fmt.Errorf("backtest: candidate %q: %w", id, err)
		}
		deps, err := normalizeDependsOn(id, raw.DependsOn)
		if err != nil {
			return nil, err
		}
		candidates[id] = &planCandidate{
			id: id, typ: raw.Type, selectors: selectors, dependsOn: deps,
			priority: raw.Priority, estMB: raw.EstMB,
			agentType: strings.TrimSpace(raw.AgentType),
			promptRef: strings.TrimSpace(raw.PromptRef),
			model:     strings.TrimSpace(raw.Model),
		}
		ids = append(ids, id)
	}

	// Validate cross-candidate references and stage direction.
	for _, id := range ids {
		c := candidates[id]
		for _, dep := range c.dependsOn {
			depC, ok := candidates[dep]
			if !ok {
				return nil, fmt.Errorf("backtest: candidate %q depends on unknown candidate %q", id, dep)
			}
			if depC.typ.Stage() > c.typ.Stage() {
				return nil, fmt.Errorf("backtest: %s candidate %q cannot depend on later-stage %s candidate %q",
					c.typ, id, depC.typ, dep)
			}
		}
	}
	if err := validateAcyclic(ids, candidates); err != nil {
		return nil, err
	}

	// Direct selection from changed paths.
	selected := make(map[string]bool, len(candidates))
	for _, id := range ids {
		c := candidates[id]
		if len(c.selectors) == 0 {
			selected[id] = true
			continue
		}
		for _, selector := range c.selectors {
			for _, target := range changed {
				if matchSelector(selector, target) {
					selected[id] = true
					break
				}
			}
			if selected[id] {
				break
			}
		}
	}

	// Transitive dependency closure.
	selectedIDs := make([]string, 0, len(selected))
	for id := range selected {
		selectedIDs = append(selectedIDs, id)
	}
	sort.Strings(selectedIDs)
	for len(selectedIDs) > 0 {
		id := selectedIDs[0]
		selectedIDs = selectedIDs[1:]
		for _, dep := range candidates[id].dependsOn {
			if !selected[dep] {
				selected[dep] = true
				selectedIDs = append(selectedIDs, dep)
			}
		}
	}

	root := Node{ID: RootNodeID, Kind: NodeKindRoot}
	nodes := make([]Node, 0, len(selected)+4)
	nodes = append(nodes, root)
	rootChildren := make([]string, 0, 3)
	for _, typ := range []Type{TypeCheck, TypeGate, TypePost} {
		stageIDs := make([]string, 0)
		for id := range selected {
			if candidates[id].typ == typ {
				stageIDs = append(stageIDs, id)
			}
		}
		sort.Strings(stageIDs)
		if len(stageIDs) == 0 {
			continue
		}
		stageID := StageNodeID(typ)
		rootChildren = append(rootChildren, stageID)
		stageNode := Node{
			ID: stageID, Kind: NodeKindStage, Type: typ, TaskClass: typ.TaskClass(),
			Parent: RootNodeID, Children: stageIDs,
		}
		nodes = append(nodes, stageNode)
		for _, id := range stageIDs {
			c := candidates[id]
			node := Node{
				ID: id, Kind: NodeKindCandidate, Type: c.typ, TaskClass: c.typ.TaskClass(),
				Parent: stageID, Selectors: c.selectors, DependsOn: c.dependsOn,
				Priority: c.priority, EstMB: c.estMB,
				AgentType: c.agentType, PromptRef: c.promptRef, Model: c.model,
			}
			nodes = append(nodes, node)
		}
	}
	if len(rootChildren) > 0 {
		nodes[0].Children = rootChildren
	}
	digest, err := treeDigest(nodes)
	if err != nil {
		return nil, err
	}
	return &Tree{Version: TreeVersion, RootID: RootNodeID, Digest: digest, Nodes: nodes}, nil
}

func normalizeSelectors(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		s := strings.TrimSpace(r)
		if err := validateSelectorPattern(s); err != nil {
			return nil, err
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, nil
}

func validateSelectorPattern(s string) error {
	if s == "" {
		return fmt.Errorf("empty selector pattern")
	}
	if strings.HasPrefix(s, "/") {
		return fmt.Errorf("selector %q must be repo-relative", s)
	}
	if strings.Contains(s, "\\") {
		return fmt.Errorf("selector %q must use forward slashes", s)
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid selector %q", s)
		}
		if seg == "**" {
			continue
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("invalid selector %q: %w", s, err)
		}
	}
	return nil
}

func normalizeDependsOn(id string, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		dep := strings.TrimSpace(r)
		if dep == "" {
			return nil, fmt.Errorf("backtest: candidate %q has empty dependency", id)
		}
		if dep == id {
			return nil, fmt.Errorf("backtest: candidate %q depends on itself", id)
		}
		if seen[dep] {
			return nil, fmt.Errorf("backtest: candidate %q has duplicate dependency %q", id, dep)
		}
		seen[dep] = true
		out = append(out, dep)
	}
	sort.Strings(out)
	return out, nil
}

func validateAcyclic(ids []string, candidates map[string]*planCandidate) error {
	indegree := make(map[string]int, len(ids))
	dependents := make(map[string][]string, len(ids))
	for _, id := range ids {
		for _, dep := range candidates[id].dependsOn {
			if _, ok := candidates[dep]; !ok {
				continue // unknown dependency is reported before this check
			}
			indegree[id]++
			dependents[dep] = append(dependents[dep], id)
		}
	}
	ready := make([]string, 0, len(ids))
	for _, id := range ids {
		if indegree[id] == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	count := 0
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		count++
		for _, next := range dependents[id] {
			indegree[next]--
			if indegree[next] == 0 {
				ready = append(ready, next)
			}
		}
		sort.Strings(ready)
	}
	if count != len(ids) {
		return fmt.Errorf("backtest: candidate dependency cycle")
	}
	return nil
}

func cleanRepoPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("backtest: empty changed path")
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return "", fmt.Errorf("backtest: invalid changed path %q (want repo-relative with forward slashes)", raw)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("backtest: invalid changed path %q", raw)
		}
	}
	return p, nil
}

func matchSelector(pattern, target string) bool {
	ps := strings.Split(pattern, "/")
	ts := strings.Split(target, "/")
	memo := make([][]int8, len(ps)+1)
	for i := range memo {
		memo[i] = make([]int8, len(ts)+1)
		for j := range memo[i] {
			memo[i][j] = -1
		}
	}
	var rec func(i, j int) bool
	rec = func(i, j int) bool {
		if memo[i][j] != -1 {
			return memo[i][j] == 1
		}
		ok := false
		switch {
		case i == len(ps):
			ok = j == len(ts)
		case ps[i] == "**":
			// "**" matches zero or more whole path segments.
			ok = rec(i+1, j) || (j < len(ts) && rec(i, j+1))
		case j < len(ts):
			matched, err := path.Match(ps[i], ts[j])
			ok = err == nil && matched && rec(i+1, j+1)
		}
		if ok {
			memo[i][j] = 1
		} else {
			memo[i][j] = 0
		}
		return ok
	}
	return rec(0, 0)
}

func treeDigest(nodes []Node) (string, error) {
	canonical := struct {
		Version string `json:"version"`
		RootID  string `json:"root_id"`
		Nodes   []Node `json:"nodes"`
	}{Version: TreeVersion, RootID: RootNodeID, Nodes: nodes}
	b, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("backtest: encode candidate tree: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
