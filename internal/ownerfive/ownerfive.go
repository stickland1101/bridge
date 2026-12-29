package ownerfive
var Tables=[]string{"task","claim","deploy","enable","evidence"}
type Row struct{Owner string;DeadlineUnix,UpdatedUnix int64;Handle string}
type Input struct{NowUnix int64;Rows map[string]Row}
type Result struct{OK bool;Failures []string}
var checks=[]struct{name string;bad func(Row,int64)bool}{
 {"owner",func(r Row,_ int64)bool{return r.Owner==""}},
 {"deadline",func(r Row,n int64)bool{return r.DeadlineUnix<=n}},
 {"handle",func(r Row,_ int64)bool{return r.Handle==""}},
 {"stale",func(r Row,n int64)bool{return r.UpdatedUnix>n||n-r.UpdatedUnix>360}},
}
func Judge(in Input)Result{
 if in.NowUnix<=0{return Result{false,[]string{"now:missing"}}}
 var f []string
 for _,t:=range Tables{
  r,ok:=in.Rows[t];if !ok{f=append(f,t+":missing");continue}
  for _,c:=range checks{if c.bad(r,in.NowUnix){f=append(f,t+":"+c.name)}}
 }
 return Result{len(f)==0,f}
}
