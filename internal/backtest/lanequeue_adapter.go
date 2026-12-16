package backtest

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

// EnqueueOptions supplies the runtime fields that are not part of a candidate
// definition. EnqueueRequests is a pure planning adapter: it builds lane queue
// requests and never writes to the queue.
type EnqueueOptions struct {
	// DispatchPrefix is prepended to candidate IDs to form dispatch IDs. When
	// empty it defaults to "bt-<first 12 hex chars of the tree digest>", which
	// makes the same tree idempotent across repeated planning calls.
	DispatchPrefix string
	// AgentType is the fallback when a candidate does not set its own.
	AgentType string
	// WorkingDir is required; the control plane does not stat it.
	WorkingDir string
	// PromptRefPrefix is used when a candidate has no explicit PromptRef:
	// PromptRefPrefix + candidate ID.
	PromptRefPrefix string
	// TTL is copied to each lane queue request (zero means queue default).
	TTL time.Duration
}

var dispatchPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

// EnqueueRequests converts candidate nodes into lane queue enqueue requests in
// a deterministic topological order. Each request carries the type's task_class
// and maps explicit candidate depends_on edges to dispatch IDs.
//
// Alignment point with lane 5475 (lane-backtest-lease-model): the queue phase 1
// treats task_class/depends_on as opaque metadata. This adapter deliberately
// does not add implicit stage barriers or define readiness/failure propagation.
func (t *Tree) EnqueueRequests(opts EnqueueOptions) ([]lanequeue.EnqueueRequest, error) {
	if t == nil {
		return nil, fmt.Errorf("backtest: nil candidate tree")
	}
	if !t.VerifyDigest() {
		return nil, fmt.Errorf("backtest: candidate tree digest does not verify")
	}
	prefix := strings.TrimSpace(opts.DispatchPrefix)
	if prefix == "" {
		if len(t.Digest) < 12 {
			return nil, fmt.Errorf("backtest: tree digest too short for default dispatch prefix")
		}
		prefix = "bt-" + t.Digest[:12]
	}
	if len(prefix) > 63 || !dispatchPrefixPattern.MatchString(prefix) {
		return nil, fmt.Errorf("backtest: invalid dispatch prefix %q (want 1..63 chars of [A-Za-z0-9._:-])", opts.DispatchPrefix)
	}
	workingDir := strings.TrimSpace(opts.WorkingDir)
	if workingDir == "" {
		return nil, fmt.Errorf("backtest: working_dir is required")
	}

	candidates := t.Candidates()
	byID := make(map[string]Node, len(candidates))
	indegree := make(map[string]int, len(candidates))
	dependents := make(map[string][]string, len(candidates))
	for _, n := range candidates {
		if _, exists := byID[n.ID]; exists {
			return nil, fmt.Errorf("backtest: duplicate candidate node %q", n.ID)
		}
		if !n.Type.Valid() {
			return nil, fmt.Errorf("backtest: candidate %q has invalid type %q", n.ID, n.Type)
		}
		if n.TaskClass != n.Type.TaskClass() {
			return nil, fmt.Errorf("backtest: candidate %q task_class %q does not match type %q", n.ID, n.TaskClass, n.Type)
		}
		if n.EstMB < 0 {
			return nil, fmt.Errorf("backtest: candidate %q has negative est_mb", n.ID)
		}
		byID[n.ID] = n
	}
	for _, n := range candidates {
		seenDeps := make(map[string]bool, len(n.DependsOn))
		for _, dep := range n.DependsOn {
			if dep == n.ID {
				return nil, fmt.Errorf("backtest: candidate %q depends on itself", n.ID)
			}
			if seenDeps[dep] {
				return nil, fmt.Errorf("backtest: candidate %q has duplicate dependency %q", n.ID, dep)
			}
			seenDeps[dep] = true
			depNode, ok := byID[dep]
			if !ok {
				return nil, fmt.Errorf("backtest: candidate %q depends on unknown candidate %q", n.ID, dep)
			}
			if depNode.Type.Stage() > n.Type.Stage() {
				return nil, fmt.Errorf("backtest: %s candidate %q cannot depend on later-stage %s candidate %q",
					n.Type, n.ID, depNode.Type, dep)
			}
			indegree[n.ID]++
			dependents[dep] = append(dependents[dep], n.ID)
		}
	}

	ready := make([]string, 0, len(candidates))
	for _, n := range candidates {
		if indegree[n.ID] == 0 {
			ready = append(ready, n.ID)
		}
	}
	less := func(a, b string) bool {
		sa, sb := byID[a].Type.Stage(), byID[b].Type.Stage()
		if sa != sb {
			return sa < sb
		}
		return a < b
	}
	order := make([]string, 0, len(candidates))
	for len(ready) > 0 {
		sort.Slice(ready, func(i, j int) bool { return less(ready[i], ready[j]) })
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)
		for _, next := range dependents[id] {
			indegree[next]--
			if indegree[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	if len(order) != len(candidates) {
		return nil, fmt.Errorf("backtest: candidate dependency cycle")
	}

	dispatchIDs := make(map[string]string, len(order))
	for _, id := range order {
		did := prefix + "-" + id
		if len(did) > 128 || strings.ContainsAny(did, "\r\n\t ") {
			return nil, fmt.Errorf("backtest: dispatch id for candidate %q is invalid or too long", id)
		}
		dispatchIDs[id] = did
	}

	fallbackAgent := strings.TrimSpace(opts.AgentType)
	requests := make([]lanequeue.EnqueueRequest, 0, len(order))
	for _, id := range order {
		n := byID[id]
		agent := strings.TrimSpace(n.AgentType)
		if agent == "" {
			agent = fallbackAgent
		}
		if agent == "" {
			return nil, fmt.Errorf("backtest: candidate %q has no agent_type and no fallback was provided", id)
		}
		promptRef := strings.TrimSpace(n.PromptRef)
		if promptRef == "" && opts.PromptRefPrefix != "" {
			promptRef = opts.PromptRefPrefix + id
		}
		var deps []string
		for _, dep := range n.DependsOn {
			deps = append(deps, dispatchIDs[dep])
		}
		requests = append(requests, lanequeue.EnqueueRequest{
			DispatchID: dispatchIDs[id], AgentType: agent, WorkingDir: workingDir,
			PromptRef: promptRef, Model: n.Model, Priority: n.Priority, EstMB: n.EstMB,
			TTL: opts.TTL, TaskClass: n.Type.TaskClass(), DependsOn: deps,
		})
	}
	return requests, nil
}
