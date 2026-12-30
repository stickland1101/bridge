// Owner five-table true-row judge (trunk gate #9).
package ownerfive

var Tables = []string{"task", "claim", "deploy", "enable", "evidence"}

type Row struct {
	Owner        string
	DeadlineUnix int64
	UpdatedUnix  int64
	Handle       string
}
type Input struct {
	NowUnix int64
	Rows    map[string]Row
}
type Result struct {
	OK       bool
	Failures []string
}

func Judge(in Input) Result { return JudgeTables(Tables, in) }

// JudgeTables judges the named tables: each needs a named owner, a
// future deadline, a handle, and a fresh (<=360s, not future) update.
// A missing row is <table>:missing, never a zero row.
func JudgeTables(tables []string, in Input) Result {
	if in.NowUnix <= 0 {
		return Result{false, []string{"now:missing"}}
	}
	var f []string
	checks := []struct {
		suffix string
		bad    func(Row) bool
	}{
		{"owner", func(r Row) bool { return r.Owner == "" }},
		{"deadline", func(r Row) bool { return r.DeadlineUnix <= in.NowUnix }},
		{"handle", func(r Row) bool { return r.Handle == "" }},
		{"stale", func(r Row) bool { return r.UpdatedUnix > in.NowUnix || in.NowUnix-r.UpdatedUnix > 360 }},
	}
	for _, t := range tables {
		r, ok := in.Rows[t]
		if !ok {
			f = append(f, t+":missing")
			continue
		}
		for _, c := range checks {
			if c.bad(r) {
				f = append(f, t+":"+c.suffix)
			}
		}
	}
	return Result{len(f) == 0, f}
}
