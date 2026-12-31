package unicomgate

import (
	"reflect"
	"strings"
	"testing"
)

func good() Probe {
	return Probe{OS: "windows", Arch: "amd64", Env: "native", ShellOK: true, PathsOK: true, ProcessOK: true, ServiceOK: true, WhitelistOK: true, CanaryOK: true, Owner: "ops", DeadlineUnix: 2000, NowUnix: 1000, Handle: "h1"}
}

func TestJudgeUnicomEnable(t *testing.T) {
	if v := JudgeUnicomEnable(good()); !v.OK || len(v.Blockers) != 0 {
		t.Fatalf("S1 happy: %+v", v)
	}
	// S2 boundary: deadline == now is expired; now+1 ok
	p := good(); p.DeadlineUnix = 1000
	if v := JudgeUnicomEnable(p); v.OK || !reflect.DeepEqual(v.Blockers, []string{"deadline_expired"}) { t.Fatalf("S2 eq: %+v", v) }
	p.DeadlineUnix = 1001
	if v := JudgeUnicomEnable(p); !v.OK { t.Fatalf("S2 +1: %+v", v) }
	// S3 error cases exact blockers
	cases := []struct{mut func(*Probe); want []string}{
		{func(p *Probe){p.OS="linux"}, []string{"os_not_windows"}},
		{func(p *Probe){p.OS=""}, []string{"os_unknown"}},
		{func(p *Probe){p.Arch="386"}, []string{"arch_unknown"}},
		{func(p *Probe){p.Env="wsl"}, []string{"env_not_native"}},
		{func(p *Probe){p.Env=""}, []string{"env_unknown"}},
		{func(p *Probe){p.ShellOK=false}, []string{"shell_not_ok"}},
		{func(p *Probe){p.PathsOK=false}, []string{"paths_not_ok"}},
		{func(p *Probe){p.ProcessOK=false}, []string{"process_not_ok"}},
		{func(p *Probe){p.ServiceOK=false}, []string{"service_not_ok"}},
		{func(p *Probe){p.WhitelistOK=false}, []string{"whitelist_not_ok"}},
		{func(p *Probe){p.CanaryOK=false}, []string{"canary_not_ok"}},
		{func(p *Probe){p.Owner=" "}, []string{"owner_missing"}},
		{func(p *Probe){p.Handle=""}, []string{"handle_missing"}},
		{func(p *Probe){p.NowUnix=0}, []string{"now_missing"}},
		{func(p *Probe){p.DeadlineUnix=0}, []string{"deadline_missing"}},
	}
	for i,c := range cases { p:=good(); c.mut(&p); v:=JudgeUnicomEnable(p); if v.OK || !reflect.DeepEqual(v.Blockers,c.want){t.Fatalf("case %d %+v want %v",i,v,c.want)} }
	// multiple blockers deterministic order
	p = Probe{}
	v := JudgeUnicomEnable(p)
	want := []string{"os_unknown","arch_unknown","env_unknown","shell_not_ok","paths_not_ok","process_not_ok","service_not_ok","whitelist_not_ok","canary_not_ok","owner_missing","handle_missing","now_missing","deadline_missing"}
	if !reflect.DeepEqual(v.Blockers, want) { t.Fatalf("empty %+v", v) }
	// S5 regression: WSL never enables even if all else ok (unicom native only)
	p=good(); p.Env="wsl"; if JudgeUnicomEnable(p).OK { t.Fatal("wsl regression") }
	// audit line keywords
	line := AuditLine(JudgeUnicomEnable(good()))
	if !strings.Contains(line, "unicom_enable_ok=true") { t.Fatalf("audit %s", line) }
	line = AuditLine(JudgeUnicomEnable(Probe{}))
	if !strings.Contains(line, "unicom_enable_ok=false") || !strings.Contains(line, "os_unknown") { t.Fatalf("audit %s", line) }
}

func TestPropertyJudgeInvariants(t *testing.T) {
	oses := []string{"windows","linux","","win32"}
	envs := []string{"native","wsl","container",""}
	for i:=0;i<500;i++ {
		p:=good(); p.OS=oses[i%len(oses)]; p.Env=envs[(i/4)%len(envs)]; p.CanaryOK=i%3!=0; p.DeadlineUnix=int64(900+i)
		v:=JudgeUnicomEnable(p)
		if v.OK != (len(v.Blockers)==0) { t.Fatalf("inv ok %d %+v",i,v) }
		if v.OK && (p.OS!="windows"||p.Env!="native"||!p.CanaryOK||p.DeadlineUnix<=p.NowUnix) { t.Fatalf("inv enable %d %+v",i,p) }
	}
}
