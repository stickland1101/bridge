package routinggate

import "testing"

func good() Evidence {
 return Evidence{SourceHost:"8.221.108.244", ExportedAtMs:1000, RoutingAppliedReadback:true, RoutingMode:"applied", RoutingDecisionRows:1, DecisionHasScoreComponents:true, DynamicConcurrencyApplied:true, ConcurrencyDerivedFromMeasuredSignals:true, DefaultUnlimitedCircuitBreak:true, RoutedSessionTrueRows:1, RoutedFramesOrTurns:1}
}
func TestJudge(t *testing.T){
 if rc,_:=Judge(good(),2000); rc!=0 {t.Fatalf("good rc=%d",rc)}
 e:=good(); e.RoutingMode="shadow"; e.RoutingDecisionRows=20; z:=0; e.ShadowFalseTransfers=&z
 if rc,_:=Judge(e,2000); rc!=3 {t.Fatalf("shadow rc=%d",rc)}
 e=good(); e.SourceHost="1.2.3.4"
 if rc,_:=Judge(e,2000); rc!=2 {t.Fatalf("source rc=%d",rc)}
 e=good(); e.RoutedSessionTrueRows=0
 if rc,_:=Judge(e,2000); rc!=1 {t.Fatalf("fail rc=%d",rc)}
}
