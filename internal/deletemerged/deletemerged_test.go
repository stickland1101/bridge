package deletemerged

import "testing"

func TestJudgeArmed(t *testing.T) {
	r := Judge(Env{Gate: "enforce", True: "1", DeleteMerged: "on"}, nil, 24)
	if !r.Armed {
		t.Fatal("want armed", r)
	}
}

func TestJudgeMissingPassthroughFailClosed(t *testing.T) {
	for _, env := range []Env{
		{},
		{Gate: "enforce"},
		{Gate: "enforce", True: "1"},
		{Gate: "shadow", True: "1", DeleteMerged: "on"},
		{Gate: "enforce", True: "0", DeleteMerged: "on"},
		{Gate: "enforce", True: "1", DeleteMerged: "off"},
	} {
		if Judge(env, nil, 24).Armed {
			t.Fatal("want not armed", env)
		}
	}
}

func TestJudgeSLABreachesSorted(t *testing.T) {
	r := Judge(Env{Gate: "enforce", True: "true", DeleteMerged: "on"},
		[]Branch{{Name: "b", AgeHours: 30}, {Name: "a", AgeHours: 25}, {Name: "c", AgeHours: 24}}, 24)
	if len(r.Breaches) != 2 || r.Breaches[0] != "a" || r.Breaches[1] != "b" {
		t.Fatal("breaches", r.Breaches)
	}
}
