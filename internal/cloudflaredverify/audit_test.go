package cloudflaredverify

import ("strings";"testing";"time")
func abp(b bool)*bool{return &b}
func aip(v int64)*int64{return &v}
func good()([]Check,Budget){cs:=make([]Check,37);for i:=range cs{cs[i]=Check{Name:string(rune(97+i%26))+string(rune(48+i/26)),OK:abp(true)}}
return cs,Budget{DailyCapBytes:aip(10000000000),UsedTodayBytes:aip(0),EstimateBytes:aip(1),DiskFreeBytes:aip(900),DiskTotalBytes:aip(1000),DiskNeedBytes:aip(0),SingleWriter:true,WriterID:"w1"}}
func TestAuditLinePass(t *testing.T){c,b:=good();s:=AuditLine(time.Unix(1000,0),c,b)
for _,k:=range []string{"cloudflaredverify.Judge","single_writer","VERDICT=pass","failures=0"}{if !strings.Contains(s,k){t.Fatalf("missing %s in %s",k,s)}}}
func TestAuditLineFailMissing(t *testing.T){s:=AuditLine(time.Unix(0,0),nil,Budget{})
if !strings.Contains(s,"VERDICT=fail")||!strings.Contains(s,"budget_missing")||!strings.Contains(s,"single_writer"){t.Fatal(s)}}
func TestAuditLineDeterministic(t *testing.T){c,b:=good();b.SingleWriter=false
a:=AuditLine(time.Unix(5,0),c,b);d:=AuditLine(time.Unix(5,0),c,b)
if a!=d||!strings.Contains(a,"failures=1"){t.Fatal(a,d)}}
