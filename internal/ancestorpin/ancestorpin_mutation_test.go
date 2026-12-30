package ancestorpin

import ("bytes";"strings";"testing")

func TestMutationKillExact(t *testing.T){
 cases:=[]struct{in Input;v Verdict;r string}{
  {Input{Candidate:shaC,PinnedBaseline:"",AncestorsKnown:true},Fail,"baseline_not_pinned"},
  {Input{Candidate:shaC,PinnedBaseline:"zz"+shaA[2:],AncestorsKnown:true},Fail,"baseline_malformed"},
  {Input{Candidate:"",PinnedBaseline:shaA,AncestorsKnown:true},Unknown,"candidate_missing"},
  {Input{Candidate:shaC[:39],PinnedBaseline:shaA,AncestorsKnown:true},Unknown,"candidate_malformed"},
  {Input{Candidate:shaC+"a",PinnedBaseline:shaA,AncestorsKnown:true},Unknown,"candidate_malformed"},
  {Input{Candidate:shaC,PinnedBaseline:shaA},Unknown,"ancestors_unknown"},
  {Input{Candidate:shaC,PinnedBaseline:shaA,Ancestors:[]string{shaB},AncestorsKnown:true},Fail,"baseline_not_ancestor"},
 }
 for _,c:=range cases{ r:=Check(c.in); if r.Verdict!=c.v||r.Reason!=c.r{t.Fatalf("%+v got %+v",c.in,r)} }
 if r:=Check(Input{Candidate:shaC,PinnedBaseline:shaA}); r.AncestorCount!=nil{t.Fatal("unknown count must nil")}
 // Pin exact
 if r:=Pin("",shaA);r.Verdict!=Pass||r.Reason!="baseline_pinned"||r.PinnedBaseline!=shaA{t.Fatalf("%+v",r)}
 if r:=Pin(shaA,shaA);r.Verdict!=Pass||r.Reason!="baseline_pin_held"{t.Fatalf("%+v",r)}
 if r:=Pin(shaA,shaB);r.Verdict!=Fail||r.Reason!="baseline_drift"||r.PinnedBaseline!=shaA{t.Fatalf("%+v",r)}
 if r:=Pin(shaA,"");r.Verdict!=Unknown||r.Reason!="observed_missing"{t.Fatalf("%+v",r)}
 if r:=Pin(shaA,"xyz");r.Verdict!=Unknown||r.Reason!="observed_malformed"{t.Fatalf("%+v",r)}
 if r:=Pin("xyz",shaA);r.Verdict!=Fail||r.Reason!="baseline_malformed"{t.Fatalf("%+v",r)}
 // Run exact exit + output
 var b bytes.Buffer
 if rc:=Run([]string{"-candidate",shaC,"-baseline",shaA,"-ancestors",shaB+","+shaA,"-ancestors-known"},&b);rc!=0||!strings.Contains(b.String(),"verdict=PASS")||!strings.Contains(b.String(),"ancestor_count=2"){t.Fatalf("%d %s",rc,b.String())}
 b.Reset(); if rc:=Run([]string{"-candidate",shaC,"-baseline",shaA,"-ancestors-known"},&b);rc!=1||!strings.Contains(b.String(),"ancestor_count=0"){t.Fatalf("%d %s",rc,b.String())}
 b.Reset(); if rc:=Run([]string{"-candidate",shaC,"-baseline",shaA},&b);rc!=2||!strings.Contains(b.String(),"ancestor_count=unknown"){t.Fatalf("%d %s",rc,b.String())}
 b.Reset(); if rc:=Run([]string{"-pin-existing",shaA,"-pin-observed",shaB},&b);rc!=1||!strings.Contains(b.String(),"baseline_drift"){t.Fatalf("%d %s",rc,b.String())}
 b.Reset(); if rc:=Run([]string{"-pin-observed",shaA},&b);rc!=0||!strings.Contains(b.String(),"baseline_pinned"){t.Fatalf("%d %s",rc,b.String())}
 b.Reset(); if rc:=Run([]string{"-bogus"},&b);rc!=2{t.Fatalf("flag rc %d",rc)}
 if countString(nil)!="unknown"{t.Fatal("countString nil")}
 n:=3; if countString(&n)!="3"{t.Fatal("countString 3")}
 if exitCode(Pass)!=0||exitCode(Fail)!=1||exitCode(Unknown)!=2||exitCode(Verdict("X"))!=2{t.Fatal("exitCode")}
}
