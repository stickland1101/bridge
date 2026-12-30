package session

import "testing"

// TestWriterSetters pins setField semantics: empty ignored except SetCwd,
// nil Writer is a no-op for every setter.
func TestWriterSetters(t *testing.T) {
	var nilW *Writer
	nilW.SetCwd("x")
	nilW.SetSID("x")
	nilW.SetTrace("x")
	nilW.SetLaneID("x")
	nilW.SetExternalID("x")
	nilW.SetDispatchID("x")

	w := NewWriter("", "id", "/orig")
	w.SetCwd("")
	if w.cwd != "" {
		t.Fatalf("SetCwd empty: cwd=%q want empty (allowEmpty)", w.cwd)
	}
	w.SetCwd("/new")
	w.SetSID("sid")
	w.SetTrace("tr")
	w.SetLaneID("lane")
	w.SetExternalID("ext")
	w.SetDispatchID("disp")
	w.SetSID("")
	w.SetTrace("")
	w.SetLaneID("")
	w.SetExternalID("")
	w.SetDispatchID("")
	if w.cwd != "/new" || w.sid != "sid" || w.trace != "tr" || w.laneID != "lane" || w.externalID != "ext" || w.dispatchID != "disp" {
		t.Fatalf("setters: %+v", w)
	}
}
