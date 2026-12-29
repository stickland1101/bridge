package ownerfive

import "testing"

func good() Input {
 rows := map[string]Row{}
 for _, t := range Tables { rows[t]=Row{Owner:"alice",DeadlineUnix:2000,Handle:"h-"+t,UpdatedUnix:1900} }
 return Input{NowUnix:1000,Rows:rows}
}
func TestJudge(t *testing.T){
 if r:=Judge(good()); !r.OK || len(r.Failures)!=0 { t.Fatalf("good %+v",r) }
 cases:=[]struct{name string; mut func(*Input); want string}{
  {"missing",func(i *Input){delete(i.Rows,"claim")},"claim:missing"},
  {"owner",func(i *Input){r:=i.Rows["task"];r.Owner="";i.Rows["task"]=r},"task:owner"},
  {"deadlinePast",func(i *Input){r:=i.Rows["deploy"];r.DeadlineUnix=999;i.Rows["deploy"]=r},"deploy:deadline"},
  {"deadlineEqNow",func(i *Input){r:=i.Rows["deploy"];r.DeadlineUnix=1000;i.Rows["deploy"]=r},"deploy:deadline"},
  {"handle",func(i *Input){r:=i.Rows["enable"];r.Handle="";i.Rows["enable"]=r},"enable:handle"},
  {"stale",func(i *Input){r:=i.Rows["evidence"];r.UpdatedUnix=639;i.Rows["evidence"]=r},"evidence:stale"},
  {"freshEdge",func(i *Input){r:=i.Rows["evidence"];r.UpdatedUnix=640;i.Rows["evidence"]=r},""},
  {"future",func(i *Input){r:=i.Rows["task"];r.UpdatedUnix=1001;i.Rows["task"]=r},"task:stale"},
  {"nowZero",func(i *Input){i.NowUnix=0},"now:missing"},
 }
 for _,c:=range cases{ in:=good(); c.mut(&in); r:=Judge(in)
   if c.want=="" { if !r.OK {t.Fatalf("%s %+v",c.name,r)}; continue }
   if r.OK || len(r.Failures)!=1 || r.Failures[0]!=c.want {t.Fatalf("%s %+v want %s",c.name,r,c.want)} }
 if len(Tables)!=5 {t.Fatal("five")}
}
