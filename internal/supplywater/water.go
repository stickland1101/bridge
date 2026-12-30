package supplywater
import "sort"
type Sample struct { Pool string; Live, Warm *int; SampledAt int64 }
type Config struct { MinLive int; MaxAgeSec int64; MinPools int }
type Alert struct { Code, Pool, Severity string }
var critical=map[string]bool{"low_water":true,"unknown_live":true,"missing_sample":true}
func Severity(code string) string { if critical[code] {return "critical"}; return "warning" }
func Evaluate(samples []Sample, cfg Config, now int64) []Alert {
 var out []Alert
 add:=func(code,pool string){out=append(out,Alert{code,pool,Severity(code)})}
 if len(samples)==0 { add("missing_sample","") }
 seen:=map[string]bool{}
 for _,s:=range samples {
  switch { case s.Pool=="": add("missing_pool_name",""); continue; case seen[s.Pool]: add("duplicate_pool",s.Pool); continue }
  seen[s.Pool]=true
  checks:=[]struct{bad bool;code string}{
   {s.Live==nil,"unknown_live"},{s.Live!=nil&&*s.Live<cfg.MinLive,"low_water"},
   {s.Warm==nil,"unknown_warm"},{s.Warm!=nil&&*s.Warm<0,"invalid_warm"},
   {s.SampledAt<=0||s.SampledAt>now||now-s.SampledAt>cfg.MaxAgeSec,"stale"}}
  for _,c:=range checks { if c.bad {add(c.code,s.Pool)} }
 }
 if len(seen)<cfg.MinPools { add("pool_count_low","") }
 sort.Slice(out,func(i,j int)bool{ a,b:=out[i].Pool,out[j].Pool; if (a=="")!=(b=="") {return b==""}; if a!=b {return a<b}; return out[i].Code<out[j].Code })
 return out
}
