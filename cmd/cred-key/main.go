// Command cred-key is the administrator CLI for the encrypted credential
// keystore (internal/credbroker/keystore.go).
//
// Security rules this binary enforces, because a CLI is where secrets usually
// leak:
//
//   - a credential value is never accepted as an argv flag (argv is world
//     readable on Linux), only from stdin or a 0600 file named by -in;
//   - a value is never printed back: there is no "show secret" command;
//   - `list`/`show` print metadata only (name, kind, policy, version, rotation,
//     use counters) and never a credential value or value-derived fingerprint;
//   - the master key file must be 0600 and is never printed.
//
// Subcommands: init-key, import, update, rotate, delete, list, show,
// rotate-master, migrate-staged.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "init-key":
		err = cmdInitKey(args)
	case "import":
		err = cmdImport(args, false)
	case "update":
		err = cmdImport(args, true)
	case "rotate":
		err = cmdRotate(args)
	case "delete":
		err = cmdDelete(args)
	case "list":
		err = cmdList(args)
	case "show":
		err = cmdShow(args)
	case "rotate-master":
		err = cmdRotateMaster(args)
	case "migrate-staged":
		err = cmdMigrateStaged(args)
	case "-h", "--help", "help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "cred-key: unknown subcommand %q\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "cred-key: "+err.Error())
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `cred-key — encrypted credential keystore CLI

  init-key      -key-file PATH                      generate the 32-byte AES master key (0600, never overwrites)
  import        -store DIR -key-file PATH -name NAME -kind git|ai|api|site [policy flags] [-in FILE|-]
  update        same as import but replaces an existing entry (bumps version)
  rotate        -store DIR -key-file PATH -name NAME [-in FILE|-]
  delete        -store DIR -key-file PATH -name NAME
  list          -store DIR -key-file PATH
  show          -store DIR -key-file PATH -name NAME
  rotate-master -store DIR -key-file PATH -new-key-file PATH
  migrate-staged -store DIR -key-file PATH -staged PATH -name NAME [-search-roots DIRS] [-delete-roots DIRS]

A credential value is only ever read from stdin or from the 0600 file named by
-in. It is never taken from an argv flag and never printed.
`)
}

// stringList is a repeatable/comma-separated flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
		if part = strings.TrimSpace(part); part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

type common struct {
	store   string
	keyFile string
	audit   string
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.store, "store", "", "state directory holding keys.json (required)")
	fs.StringVar(&c.keyFile, "key-file", "", "master key file (0600, 32 bytes; required)")
	fs.StringVar(&c.audit, "audit", "", "audit log path (default <store>/audit.jsonl)")
}

// open builds the keystore, failing closed when the store or key is missing.
func (c *common) open() (*credbroker.KeyStore, error) {
	if strings.TrimSpace(c.store) == "" {
		return nil, fmt.Errorf("-store is required")
	}
	master, err := credbroker.LoadKeyMaster(c.keyFile)
	if err != nil {
		return nil, err
	}
	auditPath := c.audit
	if auditPath == "" {
		auditPath = filepath.Join(c.store, "audit.jsonl")
	}
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		return nil, err
	}
	return credbroker.OpenKeyStore(filepath.Join(c.store, credbroker.KeystoreFile), master, audit)
}

func cmdInitKey(args []string) error {
	fs := flag.NewFlagSet("init-key", flag.ExitOnError)
	path := fs.String("key-file", "", "master key file to create (0600)")
	_ = fs.Parse(args)
	if strings.TrimSpace(*path) == "" {
		return fmt.Errorf("-key-file is required")
	}
	if err := credbroker.GenerateKeyMaster(*path); err != nil {
		return err
	}
	fmt.Printf("master key written: %s (mode 0600, %d bytes; back it up offline — losing it makes every entry unrecoverable)\n",
		*path, credbroker.KeyMasterBytes)
	return nil
}

// readSecret reads the value from -in FILE or from stdin. It refuses a TTY:
// an interactive paste would land in the terminal scrollback.
func readSecret(in, kind string) (string, error) {
	if in != "" && in != "-" {
		raw, _, err := credbroker.ReadStagedFile(in)
		if err != nil {
			return "", err
		}
		return credbroker.ReadKeySecretFromKind(strings.NewReader(string(raw)), kind)
	}
	fi, err := os.Stdin.Stat()
	if err != nil {
		return "", fmt.Errorf("stdin: %w", err)
	}
	if fi.Mode()&os.ModeCharDevice != 0 {
		return "", fmt.Errorf("refusing to read a secret from a terminal; pipe it in or use -in FILE")
	}
	return credbroker.ReadKeySecretFromKind(os.Stdin, kind)
}

func parseExpiry(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "never" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return time.Now().Add(d).UTC(), nil
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n > 0 {
			return time.Now().Add(time.Duration(n) * 24 * time.Hour).UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("-expires must be RFC3339, a duration (72h) or Nd")
}

func cmdImport(args []string, replace bool) error {
	name := "import"
	if replace {
		name = "update"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	c := &common{}
	c.register(fs)
	in := &credbroker.KeyInput{}
	var ops, repos, refs, hosts, models stringList
	fs.StringVar(&in.Name, "name", "", "entry name (e.g. git/github, ai/openai, api/stripe, site/example)")
	fs.StringVar(&in.Kind, "kind", "", "git|git_app|ai|api|site")
	fs.StringVar(&in.Username, "username", "", "git basic-auth user or site account name")
	fs.StringVar(&in.Upstream, "upstream", "", "upstream base URL (default https://<host> from the source)")
	fs.Var(&ops, "ops", "allowed operations: git fetch,push / api HTTP methods / ai chat,models")
	fs.Var(&repos, "repos", "git allowed owner/repo globs")
	fs.Var(&refs, "refs", "git allowed ref globs")
	fs.Var(&hosts, "hosts", "api allowed host[:port][/path] specs")
	fs.Var(&models, "models", "ai allowed model globs")
	secretIn := fs.String("in", "", "read the value from this 0600 file, or - for stdin (default stdin)")
	expires := fs.String("expires", "", "entry expiry: RFC3339, 72h or 90d (default never)")
	rotate := fs.Int("rotate-days", 0, "rotation reminder in days (0 = off)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	in.Policy = credbroker.KeyPolicy{Ops: ops, Repos: repos, Refs: refs, Hosts: hosts, Models: models}
	t, err := parseExpiry(*expires)
	if err != nil {
		return err
	}
	in.ExpiresAt = t
	in.RotateAfterDays = *rotate

	secret, err := readSecret(*secretIn, in.Kind)
	if err != nil {
		return err
	}
	in.Secret = secret

	ks, err := c.open()
	if err != nil {
		return err
	}
	entry, err := ks.Put(actor(), *in, replace)
	if err != nil {
		return err
	}
	return printJSON(entry)
}

func cmdRotate(args []string) error {
	fs := flag.NewFlagSet("rotate", flag.ExitOnError)
	c := &common{}
	c.register(fs)
	name := fs.String("name", "", "entry name")
	in := fs.String("in", "", "read the new value from this 0600 file, or - for stdin")
	_ = fs.Parse(args)
	if *name == "" {
		return fmt.Errorf("-name is required")
	}
	secret, err := readSecret(*in, "auto")
	if err != nil {
		return err
	}
	ks, err := c.open()
	if err != nil {
		return err
	}
	entry, err := ks.Rotate(actor(), *name, secret)
	if err != nil {
		return err
	}
	return printJSON(entry)
}

func cmdDelete(args []string) error {
	fs := flag.NewFlagSet("delete", flag.ExitOnError)
	c := &common{}
	c.register(fs)
	name := fs.String("name", "", "entry name")
	_ = fs.Parse(args)
	if *name == "" {
		return fmt.Errorf("-name is required")
	}
	ks, err := c.open()
	if err != nil {
		return err
	}
	if err := ks.Delete(actor(), *name); err != nil {
		return err
	}
	fmt.Printf("deleted entry %s\n", *name)
	return nil
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	c := &common{}
	c.register(fs)
	_ = fs.Parse(args)
	ks, err := c.open()
	if err != nil {
		return err
	}
	entries := ks.List()
	now := time.Now()
	for _, e := range entries {
		rot := ""
		if e.NeedsRotation(now) {
			rot = " ROTATE-DUE"
		}
		fmt.Printf("%-24s %-5s v%-3d %-8s uses=%-6d exp=%s%s\n",
			e.Name, e.Kind, e.Version, e.Status, e.UseCount, credbroker.FormatExpiry(e.ExpiresAt), rot)
	}
	if len(entries) == 0 {
		fmt.Println("(no entries)")
	}
	return nil
}

func cmdShow(args []string) error {
	fs := flag.NewFlagSet("show", flag.ExitOnError)
	c := &common{}
	c.register(fs)
	name := fs.String("name", "", "entry name")
	_ = fs.Parse(args)
	ks, err := c.open()
	if err != nil {
		return err
	}
	e, err := ks.Get(*name)
	if err != nil {
		return err
	}
	return printJSON(e)
}

func cmdRotateMaster(args []string) error {
	fs := flag.NewFlagSet("rotate-master", flag.ExitOnError)
	c := &common{}
	c.register(fs)
	newKey := fs.String("new-key-file", "", "path to the new master key (created with init-key)")
	_ = fs.Parse(args)
	ks, err := c.open()
	if err != nil {
		return err
	}
	master, err := credbroker.LoadKeyMaster(*newKey)
	if err != nil {
		return err
	}
	if err := ks.RotateMasterKey(actor(), master); err != nil {
		return err
	}
	fmt.Println("master key rotated; all entries re-encrypted. Destroy the old key file out of band.")
	return nil
}

func cmdMigrateStaged(args []string) error {
	fs := flag.NewFlagSet("migrate-staged", flag.ExitOnError)
	c := &common{}
	c.register(fs)
	staged := fs.String("staged", "", "staged git-credentials file (0600)")
	name := fs.String("name", "", "keystore entry name for the migrated PAT")
	search := &stringList{}
	deleteRoots := &stringList{}
	fs.Var(search, "search-roots", "directories scanned for copies (read only)")
	fs.Var(deleteRoots, "delete-roots", "directories deletion may happen under (default: none, report only)")
	replace := fs.Bool("replace", false, "update an existing entry instead of failing")
	upstream := fs.String("upstream", "", "upstream base URL (default https://<host>)")
	expires := fs.String("expires", "", "entry expiry: RFC3339, 72h or 90d")
	rotate := fs.Int("rotate-days", 0, "rotation reminder in days")
	_ = fs.Parse(args)
	if *staged == "" || *name == "" {
		return fmt.Errorf("-staged and -name are required")
	}
	t, err := parseExpiry(*expires)
	if err != nil {
		return err
	}
	ks, err := c.open()
	if err != nil {
		return err
	}
	rep, err := credbroker.MigrateStagedGitCredential(ks, credbroker.MigrateOptions{
		StagedPath: *staged, EntryName: *name, Actor: actor(), Replace: *replace,
		SearchRoots: *search, DeleteRoots: *deleteRoots, Upstream: *upstream,
		ExpiresAt: t, RotateAfterDays: *rotate,
	})
	if err != nil {
		if rep != nil {
			_ = printJSON(rep)
		}
		return err
	}
	return printJSON(rep)
}

func actor() string {
	if u := strings.TrimSpace(os.Getenv("CRED_KEY_ACTOR")); u != "" {
		return u
	}
	return "admin"
}

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}
