// Package harnessadapter is the HarnessAdapter contract
// (reuse-2): native adapter first, ACP as fallback only,
// one unified event stream regardless of source.
package harnessadapter

import (
	"context"
	"fmt"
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

// Run tries native first; ACP only on native failure.
// Returns the adapter actually used. No synthetic done event.
func (s Selector) Run(ctx context.Context, req Request, emit func(Event)) (string, error) {
	var firstErr error
	for i, a := range []Adapter{s.Native, s.ACP} {
		err := a.Run(ctx, req, func(e Event) { e.Source = a.Name(); emit(e) })
		if err == nil {
			return a.Name(), nil
		}
		if i == 0 {
			firstErr = err
		} else {
			return "", fmt.Errorf("native: %v; acp fallback: %w", firstErr, err)
		}
	}
	return "", firstErr // unreachable: loop returns on ACP outcome
}
