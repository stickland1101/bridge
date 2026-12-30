package flagaudit

import "testing"

func reg() Registry { return Registry{Knobs: []Knob{
 {Name:"b-flag",Verdict:DeleteCandidate,Owner:"o",Exit:"e",Deadline:"2026-12-29"},
 {Name:"a-flag",Verdict:DeleteCandidate,Owner:"o",Exit:"e",Deadline:"2026-12-29"},
 {Name:"c-flag",Verdict:DeleteCandidate,Owner:"o",Exit:"e",Deadline:"2026-12-28"},
 {Name:"keep",Verdict:KeepConfig,Owner:"o",Exit:"e",Deadline:"2026-01-01"},
 {Name:"future",Verdict:DeleteCandidate,Owner:"o",Exit:"e",Deadline:"2027-01-01"},
}}}

func TestCleanupDue(t *testing.T){
 due:=reg().CleanupDue("2026-12-29")
 if len(due)!=3||due[0].Name!="c-flag"||due[1].Name!="a-flag"||due[2].Name!="b-flag"{t.Fatalf("due=%v",due)}
 if got:=reg().CleanupDue("2026-12-27");len(got)!=0{t.Fatalf("early=%v",got)}
 if got:=reg().CleanupDue("bad");got!=nil{t.Fatalf("invalid=%v",got)}
 if got:=(Registry{}).CleanupDue("2026-12-29");len(got)!=0{t.Fatalf("empty=%v",got)}
}
func TestValidateStrict(t *testing.T){
 if err:=reg().ValidateStrict();err!=nil{t.Fatal(err)}
 bad:=[]Registry{
  {Knobs:[]Knob{{Name:"x",Verdict:"bogus",Owner:"o",Exit:"e",Deadline:"2026-12-29"}}},
  {Knobs:[]Knob{{Name:"x",Verdict:KeepConfig,Owner:"o",Exit:"e",Deadline:"2026-13-01"}}},
  {Knobs:[]Knob{{Name:"x",Verdict:KeepConfig,Owner:"",Exit:"e",Deadline:"2026-12-29"}}},
  {Knobs:[]Knob{{Name:"x",Verdict:KeepConfig,Owner:"o",Exit:"e",Deadline:"2026-12-29"},{Name:"x",Verdict:KeepTuning,Owner:"o",Exit:"e",Deadline:"2026-12-29"}}},
 }
 for i,r:=range bad{if err:=r.ValidateStrict();err==nil{t.Fatalf("bad %d accepted",i)}}
 for _,v:=range []Verdict{KeepConfig,KeepTuning,RegisterFlag,DeleteCandidate,Adjudicate}{
  r:=Registry{Knobs:[]Knob{{Name:"x",Verdict:v,Owner:"o",Exit:"e",Deadline:"2026-02-28"}}}
  if err:=r.ValidateStrict();err!=nil{t.Fatalf("%s: %v",v,err)}}
}
