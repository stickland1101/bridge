// Package harnessadapter is the HarnessAdapter contract
// (reuse-2): native adapter first, ACP as fallback only,
// one unified event stream regardless of source.
package harnessadapter

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

type Kind string

const (
	KindText Kind = "text"
	KindTool Kind = "tool"
	KindDone Kind = "done"
	KindErr  Kind = "error"
)

type Event struct {
	Kind   Kind   `json:"kind"`
	Text   string `json:"text,omitempty"`
	Source string `json:"source"` // adapter name, stamped by Selector
}

type Request struct {
	Prompt string
}

type Adapter interface {
	Name() string
	Run(ctx context.Context, req Request, emit func(Event)) error
}

type Selector struct {
	Native Adapter
	ACP    Adapter
}

// Run tries native first; ACP only on native failure or when no
// native adapter is registered. A nil emit discards events and
// no adapter at all is an explicit error. Returns the adapter
// actually used. No synthetic done event.
func (s Selector) Run(ctx context.Context, req Request, emit func(Event)) (string, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	var failures []string
	var lastErr error
	for _, c := range [...]struct {
		role    string
		adapter Adapter
	}{{"native", s.Native}, {"acp fallback", s.ACP}} {
		a := c.adapter
		if a == nil {
			continue
		}
		err := a.Run(ctx, req, func(e Event) { e.Source = a.Name(); emit(e) })
		if err == nil {
			return a.Name(), nil
		}
		failures = append(failures, fmt.Sprintf("%s: %v", c.role, err))
		lastErr = err
	}
	if lastErr == nil {
		return "", errors.New("harnessadapter: no adapter registered")
	}
	return "", fmt.Errorf("%s: %w", strings.Join(failures, "; "), lastErr)
}
