package dispatch

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LedgerStatus is the read-only summary exposed by `bridge laneq status`.
type LedgerStatus struct {
	Status          string   `json:"status"` // ok|no_data|invalid
	Path            string   `json:"path"`
	Missing         bool     `json:"missing,omitempty"`
	Lines           int      `json:"lines"`
	Malformed       int      `json:"malformed"`
	Started         int      `json:"started"`
	Accepted        int      `json:"accepted"`
	Settled         int      `json:"settled"`
	Abandoned       int      `json:"abandoned"`
	Receipt         int      `json:"receipt"`
	Duplicate       int      `json:"duplicate"`
	OpenStarted     int      `json:"open_started"`
	Violations      int      `json:"violations"`
	ViolationSample []string `json:"violation_sample,omitempty"`
}

type statusEvent struct {
	DispatchID string `json:"dispatch_id"`
	Kind       string `json:"kind"`
	Seq        int64  `json:"seq"`
	ExternalID string `json:"external_id"`
}

// ReadLedgerStatus mirrors the acceptance ledger checks without mutating the
// dispatch ledger. Missing files (and ledgers with zero events) report
// no_data; malformed events or duplicate-open starts report invalid.
func ReadLedgerStatus(path string) (LedgerStatus, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultLedgerPath()
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return LedgerStatus{}, fmt.Errorf("dispatch ledger status: resolve path: %w", err)
	}
	out := LedgerStatus{Path: abs}
	files := make([]string, 0, 2)
	for _, p := range []string{abs + ".1", abs} {
		if _, statErr := os.Stat(p); statErr == nil {
			files = append(files, p)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return LedgerStatus{}, fmt.Errorf("dispatch ledger status: stat %s: %w", p, statErr)
		}
	}
	if len(files) == 0 {
		out.Status = "no_data"
		out.Missing = true
		return out, nil
	}
	open := map[string]struct {
		seq        int64
		acceptedEX string
	}{}
	for _, p := range files {
		f, err := os.Open(p)
		if err != nil {
			return LedgerStatus{}, fmt.Errorf("dispatch ledger status: open %s: %w", p, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		lineNo := 0
		for sc.Scan() {
			lineNo++
			raw := strings.TrimSpace(sc.Text())
			if raw == "" {
				continue
			}
			out.Lines++
			if !strings.HasPrefix(raw, "{") {
				out.Malformed++
				continue
			}
			var ev statusEvent
			if err := json.Unmarshal([]byte(raw), &ev); err != nil {
				out.Malformed++
				continue
			}
			did := strings.TrimSpace(ev.DispatchID)
			if did == "" {
				continue
			}
			switch ev.Kind {
			case KindStarted:
				out.Started++
				if st, ok := open[did]; ok {
					out.Violations++
					out.addViolation(fmt.Sprintf("%s second started while seq=%d open (line %d)", did, st.seq, lineNo))
				} else {
					open[did] = struct {
						seq        int64
						acceptedEX string
					}{seq: ev.Seq, acceptedEX: ""}
				}
			case KindAccepted:
				out.Accepted++
				if st, ok := open[did]; ok {
					ext := strings.TrimSpace(ev.ExternalID)
					if st.acceptedEX != "" && ext != "" && st.acceptedEX != ext {
						out.Violations++
						out.addViolation(fmt.Sprintf("%s accepted external_id changed %s -> %s (line %d)", did, st.acceptedEX, ext, lineNo))
					} else if ext != "" {
						st.acceptedEX = ext
						open[did] = st
					}
				}
			case KindSettled:
				out.Settled++
				delete(open, did)
			case KindAbandoned:
				out.Abandoned++
				delete(open, did)
			case KindReceipt:
				out.Receipt++
				delete(open, did)
			case KindDuplicate:
				out.Duplicate++
			}
		}
		serr := sc.Err()
		_ = f.Close()
		if serr != nil {
			return LedgerStatus{}, fmt.Errorf("dispatch ledger status: scan %s: %w", p, serr)
		}
	}
	out.OpenStarted = len(open)
	switch {
	case out.Lines == 0:
		out.Status = "no_data"
	case out.Malformed > 0 || out.Violations > 0:
		out.Status = "invalid"
	default:
		out.Status = "ok"
	}
	return out, nil
}

func (l *LedgerStatus) addViolation(msg string) {
	if len(l.ViolationSample) < 5 {
		l.ViolationSample = append(l.ViolationSample, msg)
	}
}
