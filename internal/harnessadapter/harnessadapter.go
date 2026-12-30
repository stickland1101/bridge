// Package harnessadapter is the HarnessAdapter contract
// (reuse-2): native adapter first, ACP as fallback only,
// one unified event stream regardless of source.
package harnessadapter

import (
	"context"
	"errors"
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

// Run tries native first; ACP only on native failure or when no
// native adapter is registered. Nil adapters are skipped, a nil
// emit discards events, and no adapter at all is an explicit
// error. Returns the adapter actually used. No synthetic done.
func (s Selector) Run(ctx context.Context, req Request, emit func(Event)) (string, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	if s.Native == nil && s.ACP == nil {
		return "", errors.New("harnessadapter: no adapter registered")
	}
	var firstErr error
	for i, a := range []Adapter{s.Native, s.ACP} {
		if a == nil {
			continue
		}
		err := a.Run(ctx, req, func(e Event) { e.Source = a.Name(); emit(e) })
		if err == nil {
			return a.Name(), nil
		}
		if i == 0 {
			firstErr = err
		} else if firstErr != nil {
			return "", fmt.Errorf("native: %v; acp fallback: %w", firstErr, err)
		} else {
			return "", fmt.Errorf("acp fallback: %w", err)
		}
	}
	return "", fmt.Errorf("native: %w", firstErr)
}
