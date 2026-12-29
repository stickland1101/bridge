package ownerfive
var Tables=[]string{"task","claim","deploy","enable","evidence"}
type Row struct{Owner string;DeadlineUnix,UpdatedUnix int64;Handle string}
type Input struct{NowUnix int64;Rows map[string]Row}
type Result struct{OK bool;Failures []string}
func Judge(in Input) Result{
 if in.NowUnix<=0 {return Result{false,[]string{"now:missing"}}}
 var f []string
 for _,t:=range Tables{
  r,ok:=in.Rows[t]; if !ok {f=append(f,t+":missing");continue}
  if r.Owner=="" {f=append(f,t+":owner")}
  if r.DeadlineUnix<=in.NowUnix {f=append(f,t+":deadline")}
  if r.Handle=="" {f=append(f,t+":handle")}
  if r.UpdatedUnix>in.NowUnix || in.NowUnix-r.UpdatedUnix>360 {f=append(f,t+":stale")}
 }
 return Result{len(f)==0,f}
}
