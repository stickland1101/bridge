package bridgedb

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"time"
)

// Supported check input formats. auto sniffs the first non-space byte/JSON key.
const (
	CheckFormatAuto       = "auto"
	CheckFormatGoTestJSON = "go-test-json"
	CheckFormatJUnit      = "junit"
	CheckFormatUnified    = "unified"

	// MaxCheckInputBytes bounds one ingest payload.
	MaxCheckInputBytes = 64 << 20
)

// CheckIngestOptions carries the metadata a raw Go/JUnit stream does not have.
// Unified JSON values win when present; these fill the gaps.
type CheckIngestOptions struct {
	Repo          string
	Head          string
	Suite         string
	Trigger       string
	LaneID        string
	RunID         string
	StartedAtMS   int64
	DurationMS    int64
	SourceRef     string
	DefaultModule string
}

// ParseCheckInput parses Go `go test -json`, Python JUnit XML, or the bridge
// unified JSON into one normalized run. It is pure: nothing is written here.
func ParseCheckInput(format string, data []byte, opts CheckIngestOptions) (CheckRunInput, error) {
	if len(data) == 0 {
		return CheckRunInput{}, fmt.Errorf("%w: empty check input", ErrInvalid)
	}
	if len(data) > MaxCheckInputBytes {
		return CheckRunInput{}, fmt.Errorf("%w: check input exceeds %d bytes", ErrInvalid, MaxCheckInputBytes)
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" || format == CheckFormatAuto {
		format = detectCheckFormat(data)
	}
	var (
		in  CheckRunInput
		err error
	)
	switch format {
	case CheckFormatGoTestJSON:
		in, err = parseGoTestJSON(data, opts)
	case CheckFormatJUnit:
		in, err = parseJUnitXML(data, opts)
	case CheckFormatUnified:
		in, err = parseUnifiedCheckJSON(data, opts)
	default:
		return CheckRunInput{}, fmt.Errorf("%w: check format %q", ErrInvalid, format)
	}
	if err != nil {
		return CheckRunInput{}, err
	}
	in.Format = format
	return in, nil
}

func detectCheckFormat(data []byte) string {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if len(trimmed) == 0 {
		return CheckFormatUnified
	}
	if trimmed[0] == '<' {
		return CheckFormatJUnit
	}
	var first map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&first); err == nil {
		if _, ok := first["Action"]; ok {
			return CheckFormatGoTestJSON
		}
		if _, ok := first["cases"]; ok {
			return CheckFormatUnified
		}
		if _, ok := first["run"]; ok {
			return CheckFormatUnified
		}
	}
	return CheckFormatUnified
}

func parseCheckTime(v string) (int64, bool) {
	v = strings.TrimSpace(v)
	for _, layout := range []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02T15:04:05", "2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC().UnixMilli(), true
		}
	}
	return 0, false
}

var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")

// checkFingerprint hashes normalized failure text. The text itself is never
// returned or stored; only the 64-hex sha256 digest leaves this function.
func checkFingerprint(text string) string {
	text = ansiEscape.ReplaceAllString(text, "")
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "=== RUN") || strings.HasPrefix(trimmed, "--- PASS") ||
			strings.HasPrefix(trimmed, "--- FAIL") || strings.HasPrefix(trimmed, "--- SKIP") {
			continue
		}
		kept = append(kept, line)
	}
	joined := strings.TrimSpace(strings.Join(kept, "\n"))
	if joined == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(joined))
	return hex.EncodeToString(sum[:])
}

func msFromSeconds(sec float64) int64 {
	if sec <= 0 {
		return 0
	}
	return int64(math.Round(sec * 1000))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ---------------------------------------------------------------- Go test JSON

type goTestEvent struct {
	Time    string  `json:"Time"`
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

type goCaseState struct {
	pkg        string
	test       string
	attempt    int
	output     strings.Builder
	conclusion string
	elapsed    float64
}

func parseGoTestJSON(data []byte, opts CheckIngestOptions) (CheckRunInput, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	byKey := map[string][]*goCaseState{}
	current := func(key string) *goCaseState {
		list := byKey[key]
		if len(list) == 0 {
			return nil
		}
		return list[len(list)-1]
	}
	pkgOutput := map[string]*strings.Builder{}
	pkgTerminal := map[string]string{}
	pkgHasCase := map[string]bool{}
	pkgHasFail := map[string]bool{}

	var minMS, maxMS int64
	haveTime := false
	for {
		var ev goTestEvent
		err := dec.Decode(&ev)
		if err == io.EOF {
			break
		}
		if err != nil {
			return CheckRunInput{}, fmt.Errorf("%w: go test -json: %v", ErrInvalid, err)
		}
		if ms, ok := parseCheckTime(ev.Time); ok {
			if !haveTime || ms < minMS {
				minMS = ms
			}
			if !haveTime || ms > maxMS {
				maxMS = ms
			}
			haveTime = true
		}
		if ev.Package == "" {
			continue
		}
		if ev.Test == "" {
			switch ev.Action {
			case "output":
				if pkgOutput[ev.Package] == nil {
					pkgOutput[ev.Package] = &strings.Builder{}
				}
				pkgOutput[ev.Package].WriteString(ev.Output)
			case "pass", "fail", "skip":
				pkgTerminal[ev.Package] = ev.Action
			}
			continue
		}
		key := ev.Package + "\x00" + ev.Test
		st := current(key)
		switch ev.Action {
		case "run":
			if st == nil || st.conclusion != "" {
				attempt := len(byKey[key]) + 1
				st = &goCaseState{pkg: ev.Package, test: ev.Test, attempt: attempt}
				byKey[key] = append(byKey[key], st)
			}
		case "output":
			if st == nil {
				st = &goCaseState{pkg: ev.Package, test: ev.Test, attempt: len(byKey[key]) + 1}
				byKey[key] = append(byKey[key], st)
			}
			st.output.WriteString(ev.Output)
		case "pass", "fail", "skip":
			if st == nil {
				st = &goCaseState{pkg: ev.Package, test: ev.Test, attempt: len(byKey[key]) + 1}
				byKey[key] = append(byKey[key], st)
			}
			st.elapsed = ev.Elapsed
			switch ev.Action {
			case "pass":
				st.conclusion = CheckConclusionPass
			case "fail":
				st.conclusion = CheckConclusionFail
				pkgHasFail[ev.Package] = true
			case "skip":
				st.conclusion = CheckCaseSkip
			}
			pkgHasCase[ev.Package] = true
		}
	}

	in := CheckRunInput{
		RunID: opts.RunID, Repo: opts.Repo, Head: opts.Head, Suite: opts.Suite,
		Trigger: opts.Trigger, LaneID: opts.LaneID, SourceRef: opts.SourceRef,
	}
	for _, list := range byKey {
		for _, st := range list {
			conc := st.conclusion
			if conc == "" {
				conc = CheckConclusionUnknown
			}
			module := st.pkg
			if module == "" {
				module = opts.DefaultModule
			}
			c := CheckCaseInput{
				Name: st.test, Module: module, Attempt: st.attempt, Conclusion: conc,
				DurationMS: msFromSeconds(st.elapsed),
			}
			if conc == CheckConclusionFail {
				c.FailureFingerprint = checkFingerprint(st.output.String())
			}
			in.Cases = append(in.Cases, c)
		}
	}
	// A package verdict with no corresponding test case (build failure, no
	// test files, package-level skip) still gets one honest row.
	for pkg, action := range pkgTerminal {
		if pkgHasCase[pkg] && !(action == "fail" && !pkgHasFail[pkg]) {
			continue
		}
		conc := CheckConclusionPass
		switch action {
		case "fail":
			conc = CheckConclusionFail
		case "skip":
			conc = CheckCaseSkip
		}
		c := CheckCaseInput{Name: "<package>", Module: pkg, Attempt: 1, Conclusion: conc}
		if action == "fail" {
			if pkgOutput[pkg] != nil {
				c.FailureFingerprint = checkFingerprint(pkgOutput[pkg].String())
			}
		}
		in.Cases = append(in.Cases, c)
	}

	switch {
	case opts.StartedAtMS > 0:
		in.StartedAtMS = opts.StartedAtMS
	case haveTime:
		in.StartedAtMS = minMS
	}
	if opts.DurationMS > 0 {
		in.DurationMS = opts.DurationMS
	} else if haveTime && maxMS >= minMS {
		in.DurationMS = maxMS - minMS
	} else {
		for _, c := range in.Cases {
			in.DurationMS += c.DurationMS
		}
	}
	if in.RunID == "" && in.StartedAtMS > 0 {
		in.RunID = DeriveCheckRunID(in.Repo, in.Head, in.Suite, in.Trigger, in.LaneID, in.StartedAtMS)
	}
	return in, nil
}

// ---------------------------------------------------------------- JUnit XML

type junitMessage struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

type junitCase struct {
	Name      string        `xml:"name,attr"`
	Classname string        `xml:"classname,attr"`
	Time      float64       `xml:"time,attr"`
	Failure   *junitMessage `xml:"failure"`
	Error     *junitMessage `xml:"error"`
	Skipped   *junitMessage `xml:"skipped"`
}

type junitSuite struct {
	Name      string      `xml:"name,attr"`
	Timestamp string      `xml:"timestamp,attr"`
	Time      float64     `xml:"time,attr"`
	Cases     []junitCase `xml:"testcase"`
}

type junitDoc struct {
	XMLName   xml.Name
	Suites    []junitSuite `xml:"testsuite"`
	Cases     []junitCase  `xml:"testcase"`
	Name      string       `xml:"name,attr"`
	Timestamp string       `xml:"timestamp,attr"`
	Time      float64      `xml:"time,attr"`
}

func parseJUnitXML(data []byte, opts CheckIngestOptions) (CheckRunInput, error) {
	var doc junitDoc
	if err := xml.Unmarshal(data, &doc); err != nil {
		return CheckRunInput{}, fmt.Errorf("%w: junit xml: %v", ErrInvalid, err)
	}
	suites := doc.Suites
	if len(suites) == 0 && (len(doc.Cases) > 0 || doc.Name != "") {
		suites = []junitSuite{{Name: doc.Name, Timestamp: doc.Timestamp, Time: doc.Time, Cases: doc.Cases}}
	}
	if len(suites) == 0 {
		return CheckRunInput{}, fmt.Errorf("%w: junit document has no testsuite/testcase", ErrInvalid)
	}
	in := CheckRunInput{
		RunID: opts.RunID, Repo: opts.Repo, Head: opts.Head, Suite: opts.Suite,
		Trigger: opts.Trigger, LaneID: opts.LaneID, SourceRef: opts.SourceRef,
	}
	attempts := map[string]int{}
	var minMS int64
	haveTime := false
	var totalMS int64
	for _, suite := range suites {
		if ms, ok := parseCheckTime(suite.Timestamp); ok {
			if !haveTime || ms < minMS {
				minMS = ms
			}
			haveTime = true
		}
		totalMS += msFromSeconds(suite.Time)
		for _, tc := range suite.Cases {
			module := firstNonEmpty(tc.Classname, suite.Name, opts.DefaultModule)
			key := module + "\x00" + tc.Name
			attempts[key]++
			c := CheckCaseInput{
				Name: tc.Name, Module: module, Attempt: attempts[key],
				DurationMS: msFromSeconds(tc.Time), Conclusion: CheckConclusionPass,
			}
			switch {
			case tc.Error != nil || tc.Failure != nil:
				c.Conclusion = CheckConclusionFail
				msg := ""
				if tc.Error != nil {
					msg = tc.Error.Message + "\n" + tc.Error.Text
				} else {
					msg = tc.Failure.Message + "\n" + tc.Failure.Text
				}
				c.FailureFingerprint = checkFingerprint(msg)
			case tc.Skipped != nil:
				c.Conclusion = CheckCaseSkip
			}
			in.Cases = append(in.Cases, c)
			if c.DurationMS > 0 && suite.Time <= 0 {
				totalMS += c.DurationMS
			}
		}
	}
	switch {
	case opts.StartedAtMS > 0:
		in.StartedAtMS = opts.StartedAtMS
	case haveTime:
		in.StartedAtMS = minMS
	}
	if opts.DurationMS > 0 {
		in.DurationMS = opts.DurationMS
	} else {
		in.DurationMS = totalMS
	}
	if in.RunID == "" && in.StartedAtMS > 0 {
		in.RunID = DeriveCheckRunID(in.Repo, in.Head, in.Suite, in.Trigger, in.LaneID, in.StartedAtMS)
	}
	return in, nil
}

// ---------------------------------------------------------------- unified JSON

type unifiedCheckRun struct {
	ID          string `json:"id"`
	RunID       string `json:"run_id"`
	Repo        string `json:"repo"`
	Head        string `json:"head"`
	Suite       string `json:"suite"`
	Trigger     string `json:"trigger"`
	LaneID      string `json:"lane_id"`
	Lane        string `json:"lane"`
	StartedAtMS int64  `json:"started_at_ms"`
	StartedAt   string `json:"started_at"`
	DurationMS  int64  `json:"duration_ms"`
	SourceRef   string `json:"source_ref"`
}

type unifiedCheckCase struct {
	Name               string `json:"name"`
	Module             string `json:"module"`
	Attempt            int    `json:"attempt"`
	Conclusion         string `json:"conclusion"`
	DurationMS         int64  `json:"duration_ms"`
	FailureFingerprint string `json:"failure_fingerprint"`
	Failure            string `json:"failure"`
	SourceRef          string `json:"source_ref"`
}

type unifiedCheckDoc struct {
	Run        json.RawMessage    `json:"run"`
	Cases      []unifiedCheckCase `json:"cases"`
	Conclusion string             `json:"conclusion"`
}

func parseUnifiedCheckJSON(data []byte, opts CheckIngestOptions) (CheckRunInput, error) {
	var doc unifiedCheckDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return CheckRunInput{}, fmt.Errorf("%w: unified check json: %v", ErrInvalid, err)
	}
	var run unifiedCheckRun
	if len(doc.Run) > 0 {
		var id string
		if err := json.Unmarshal(doc.Run, &id); err == nil {
			run.ID = id
		} else if err := json.Unmarshal(doc.Run, &run); err != nil {
			return CheckRunInput{}, fmt.Errorf("%w: unified run must be a string id or object: %v", ErrInvalid, err)
		}
	}
	in := CheckRunInput{
		RunID:   firstNonEmpty(run.ID, run.RunID, opts.RunID),
		Repo:    firstNonEmpty(run.Repo, opts.Repo),
		Head:    firstNonEmpty(run.Head, opts.Head),
		Suite:   firstNonEmpty(run.Suite, opts.Suite),
		Trigger: firstNonEmpty(run.Trigger, opts.Trigger),
		LaneID:  firstNonEmpty(run.LaneID, run.Lane, opts.LaneID),
	}
	if run.StartedAtMS > 0 {
		in.StartedAtMS = run.StartedAtMS
	} else if ms, ok := parseCheckTime(run.StartedAt); ok {
		in.StartedAtMS = ms
	} else {
		in.StartedAtMS = opts.StartedAtMS
	}
	if run.DurationMS > 0 {
		in.DurationMS = run.DurationMS
	} else {
		in.DurationMS = opts.DurationMS
	}
	in.SourceRef = firstNonEmpty(run.SourceRef, opts.SourceRef)
	in.Conclusion = doc.Conclusion
	for _, c := range doc.Cases {
		module := firstNonEmpty(c.Module, opts.DefaultModule)
		fp := strings.TrimSpace(c.FailureFingerprint)
		if fp == "" && strings.TrimSpace(c.Failure) != "" {
			fp = checkFingerprint(c.Failure)
		}
		in.Cases = append(in.Cases, CheckCaseInput{
			Name: c.Name, Module: module, Attempt: c.Attempt, Conclusion: c.Conclusion,
			DurationMS: c.DurationMS, FailureFingerprint: fp,
			SourceRef: firstNonEmpty(c.SourceRef, in.SourceRef),
		})
	}
	if in.RunID == "" && in.StartedAtMS > 0 {
		in.RunID = DeriveCheckRunID(in.Repo, in.Head, in.Suite, in.Trigger, in.LaneID, in.StartedAtMS)
	}
	return in, nil
}
