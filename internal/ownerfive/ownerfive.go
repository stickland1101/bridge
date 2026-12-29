// Owner five-table true-row judge.
package ownerfive
var Tables=[]string{"task","claim","deploy","enable","evidence"}
type Row struct{Owner string;DeadlineUnix,UpdatedUnix int64;Handle string}
type Input struct{NowUnix int64;Rows map[string]Row}
type Result struct{OK bool;Failures []string}
func Judge(in Input)Result{
 if in.NowUnix<=0{return Result{false,[]string{"now:missing"}}}
 var f []string
 checks:=[]struct{suffix string;bad func(Row)bool}{
  {"owner",func(r Row)bool{return r.Owner==""}},
  {"deadline",func(r Row)bool{return r.DeadlineUnix<=in.NowUnix}},
  {"handle",func(r Row)bool{return r.Handle==""}},
  {"stale",func(r Row)bool{return r.UpdatedUnix>in.NowUnix||in.NowUnix-r.UpdatedUnix>360}},
 }
 for _,t:=range Tables{
  r,ok:=in.Rows[t];if !ok{f=append(f,t+":missing");continue}
  for _,c:=range checks{if c.bad(r){f=append(f,t+":"+c.suffix)}}
 }
 return Result{len(f)==0,f}
}
