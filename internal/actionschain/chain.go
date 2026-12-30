package actionschain

type Run struct {
	Stage   string `json:"stage"`
	RunID   int64  `json:"run_id"`
	HeadSHA string `json:"head_sha"`
	OK      *bool  `json:"ok"`
	Verdict string `json:"verdict"`
}

type Canary struct {
	Pass *bool `json:"pass"`
}

var Stages = []string{"session", "green-gate", "build-deploy"}

// Judge: three runs green (ok=true) on same head + canary pass => PASS;
// any ok=false => FAIL; missing/unknown => UNKNOWN.
func Judge(runs []Run, canary Canary) string {
	head := ""
	for _, stage := range Stages {
		r, found := find(runs, stage)
		if !found || r.RunID == 0 || r.HeadSHA == "" || r.OK == nil {
			return "UNKNOWN"
		}
		if !*r.OK || (head != "" && r.HeadSHA != head) {
			return "FAIL"
		}
		head = r.HeadSHA
	}
	switch {
	case canary.Pass == nil:
		return "UNKNOWN"
	case !*canary.Pass:
		return "FAIL"
	}
	return "PASS"
}

func find(runs []Run, stage string) (Run, bool) {
	for _, r := range runs {
		if r.Stage == stage {
			return r, true
		}
	}
	return Run{}, false
}
