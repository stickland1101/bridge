package deploymanifest

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// Run executes the deploy-manifest CLI. It is separated from main so tests can
// exercise the exact command surface without spawning a process.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "build":
		return runBuild(args[1:], stdout, stderr)
	case "validate":
		return runValidate(args[1:], stdout, stderr)
	case "precheck":
		return runPrecheck(args[1:], stdout, stderr)
	case "canary-decide":
		return runCanaryDecide(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "deploy-manifest: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func lookupEnv(name string) (string, bool) { return os.LookupEnv(name) }

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage:")
	fmt.Fprintln(w, "  deploy-manifest build --out FILE --observe-dir DIR --release-id ID [--created-at RFC3339] [--known-good ID] [--rollback-json JSON] [--pin-file FILE]")
	fmt.Fprintln(w, "  deploy-manifest validate --manifest FILE")
	fmt.Fprintln(w, "  deploy-manifest precheck --manifest FILE --observe-dir DIR [--json]")
	fmt.Fprintln(w, "precheck exits 0=PASS, 1=FAIL, 2=UNKNOWN")
	fmt.Fprintln(w, "  deploy-manifest canary-decide --input FILE")
	fmt.Fprintln(w, "canary-decide exits 0=keep, 1=rollback, 2=hold/unknown")
}

func runBuild(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "manifest output path")
	observeDir := fs.String("observe-dir", "", "directory holding observed components and config-keys.json")
	pinFile := fs.String("pin-file", "", "optional explicit five-component pin source/expectation JSON")
	releaseID := fs.String("release-id", "", "release identifier")
	createdAt := fs.String("created-at", "", "RFC3339 creation time (default now UTC)")
	knownGood := fs.String("known-good", "", "previous known_good release_id (default null)")
	rollbackJSON := fs.String("rollback-json", "{}", "rollback object as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*out) == "" {
		fmt.Fprintln(stderr, "build: --out is required")
		return 2
	}
	var rollback map[string]any
	if err := json.Unmarshal([]byte(*rollbackJSON), &rollback); err != nil {
		fmt.Fprintf(stderr, "build: invalid --rollback-json: %v\n", err)
		return 2
	}
	var kg *string
	if strings.TrimSpace(*knownGood) != "" {
		v := *knownGood
		kg = &v
	}
	m, err := Build(BuildOptions{
		ObserveDir: *observeDir,
		PinFile:    *pinFile,
		ReleaseID:  *releaseID,
		CreatedAt:  *createdAt,
		KnownGood:  kg,
		Rollback:   rollback,
		Getenv:     lookupEnv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "build: %v\n", err)
		return 1
	}
	if err := WriteFile(*out, m); err != nil {
		fmt.Fprintf(stderr, "build: write %s: %v\n", *out, err)
		return 1
	}
	fmt.Fprintf(stdout, "MANIFEST_BUILT release_id=%s path=%s\n", m.ReleaseID, *out)
	return 0
}

func runValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("manifest", "", "manifest path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*path) == "" {
		fmt.Fprintln(stderr, "validate: --manifest is required")
		return 2
	}
	m, err := ReadFile(*path)
	if err != nil {
		fmt.Fprintf(stderr, "validate: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "MANIFEST_VALID release_id=%s\n", m.ReleaseID)
	if m.Declarative != nil {
		plan, _ := RollbackPlan(*m.Declarative)
		fmt.Fprintf(stdout, "GATE7_VALID deploy_method=%s rollback_image=%s\n", plan.Method, plan.Image)
	}
	return 0
}

func runPrecheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("precheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	manifest := fs.String("manifest", "", "manifest path")
	observeDir := fs.String("observe-dir", "", "directory holding observed components and config-keys.json")
	asJSON := fs.Bool("json", false, "emit JSON report")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*manifest) == "" {
		fmt.Fprintln(stderr, "precheck: --manifest is required")
		return 2
	}
	report, err := Precheck(*manifest, *observeDir, lookupEnv)
	if err != nil {
		fmt.Fprintf(stderr, "precheck: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "precheck: encode report: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(stdout, "PRECHECK %s release_id=%s\n", report.Status, report.ReleaseID)
		for _, c := range report.Checks {
			line := fmt.Sprintf("%s %s", c.State, c.Name)
			if c.Expected != "" {
				line += " expected=" + c.Expected
			}
			if c.Actual != "" {
				line += " actual=" + c.Actual
			}
			if c.Probe != "" {
				line += " probe=" + c.Probe
			}
			if c.Reason != "" {
				line += " reason=" + c.Reason
			}
			fmt.Fprintln(stdout, line)
		}
	}
	switch report.Status {
	case PASS:
		return 0
	case FAIL:
		return 1
	default:
		return 2
	}
}

type canaryInput struct {
	Spec   DeclarativeSpec `json:"spec"`
	Health HealthGate      `json:"health"`
	Effect EffectGate      `json:"effect"`
}

func runCanaryDecide(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("canary-decide", flag.ContinueOnError)
	fs.SetOutput(stderr)
	input := fs.String("input", "", "canary input JSON path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*input) == "" {
		fmt.Fprintln(stderr, "canary-decide: --input is required")
		return 2
	}
	raw, err := os.ReadFile(*input)
	if err != nil {
		fmt.Fprintf(stderr, "canary-decide: %v\n", err)
		return 2
	}
	var in canaryInput
	if err := json.Unmarshal(raw, &in); err != nil {
		fmt.Fprintf(stderr, "canary-decide: invalid input: %v\n", err)
		return 2
	}
	d := DecideCanary(in.Spec, in.Health, in.Effect)
	enc, _ := json.Marshal(d)
	fmt.Fprintln(stdout, string(enc))
	switch d.Action {
	case CanaryKeep:
		return 0
	case CanaryRollback:
		return 1
	default:
		return 2
	}
}
