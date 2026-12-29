package harnessadapter

import (
	"context"
	"errors"
	"testing"
)

type fake struct {
	name string
	err  error
}

func (f fake) Name() string { return f.name }
func (f fake) Run(ctx context.Context, req Request, emit func(Event)) error {
	if f.err != nil {
		return f.err
	}
	emit(Event{Kind: KindText, Text: "hi from " + f.name})
	emit(Event{Kind: KindDone})
	return nil
}

// S1: native first; ACP only as fallback on native failure.
func TestNativeFirstACPFallback(t *testing.T) {
	var got []Event
	sel := Selector{Native: fake{name: "native"}, ACP: fake{name: "acp"}}
	used, err := sel.Run(context.Background(), Request{Prompt: "p"}, func(e Event) { got = append(got, e) })
	if err != nil || used != "native" || len(got) != 2 {
		t.Fatal(used, err, got)
	}
	got = nil
	sel.Native = fake{name: "native", err: errors.New("boom")}
	used, err = sel.Run(context.Background(), Request{Prompt: "p"}, func(e Event) { got = append(got, e) })
	if err != nil || used != "acp" {
		t.Fatal(used, err)
	}
	if got[0].Source != "acp" {
		t.Fatal("events must carry source", got[0])
	}
}

// S2: both fail = error naming both, no fake done event.
func TestBothFail(t *testing.T) {
	sel := Selector{Native: fake{name: "native", err: errors.New("n")}, ACP: fake{name: "acp", err: errors.New("a")}}
	var got []Event
	if _, err := sel.Run(context.Background(), Request{}, func(e Event) { got = append(got, e) }); err == nil {
		t.Fatal("must error")
	}
	for _, e := range got {
		if e.Kind == KindDone {
			t.Fatal("no fake done")
		}
	}
}
