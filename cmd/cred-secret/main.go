// Command cred-secret is the local, admin-only import path for the cred-broker
// encrypted keyring.
//
// Secrets are read from a 0600 file or stdin, never from argv. The command only
// prints non-secret metadata (name/type/fingerprint/version); the private key
// and token are never echoed, logged or put in an error string.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/stickland1101/bridge/internal/credbroker"
)

const maxSecretBytes = 1 << 20

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	switch cmd {
	case "import", "update":
		runPut(cmd == "update", os.Args[2:])
	case "delete":
		runDelete(os.Args[2:])
	case "list":
		runList(os.Args[2:])
	case "rotate-key":
		runRotate(os.Args[2:])
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "cred-secret: unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: cred-secret <command> [flags]

  import         -name NAME -type github_app|git_pat|api_key [secret input]
  update         same as import, but replaces an existing entry
  delete         -name NAME
  list
  rotate-key     -new-master-key-file FILE [-write-key]

common flags:
  -secrets FILE        keyring path (or BRIDGE_CRED_SECRETS_FILE)
  -master-key FILE     AES-256 key file (or BRIDGE_CRED_MASTER_KEY)
  -audit FILE          audit JSONL (default: <keyring dir>/audit.jsonl)
  -actor NAME          audit actor (default: cli)

github_app secret input (exactly one):
  -private-key-file FILE
  -private-key-stdin
static token input (exactly one):
  -token-file FILE
  -token-stdin

Never put a private key or token on the command line.
`)
}

type common struct {
	secretsPath string
	masterPath  string
	auditPath   string
	actor       string
}

func addCommon(fs *flag.FlagSet) *common {
	c := &common{}
	fs.StringVar(&c.secretsPath, "secrets", os.Getenv("BRIDGE_CRED_SECRETS_FILE"), "encrypted keyring path")
	fs.StringVar(&c.masterPath, "master-key", "", "master key file (or BRIDGE_CRED_MASTER_KEY)")
	fs.StringVar(&c.auditPath, "audit", os.Getenv("BRIDGE_CRED_AUDIT_FILE"), "audit JSONL path")
	fs.StringVar(&c.actor, "actor", "cli", "audit actor")
	return c
}

func (c *common) open() (*credbroker.SecretStore, *credbroker.AuditLog, error) {
	secrets := strings.TrimSpace(c.secretsPath)
	if secrets == "" {
		return nil, nil, fmt.Errorf("cred-secret: -secrets (or BRIDGE_CRED_SECRETS_FILE) is required")
	}
	if !filepath.IsAbs(secrets) {
		abs, err := filepath.Abs(secrets)
		if err != nil {
			return nil, nil, err
		}
		secrets = abs
	}
	key, err := credbroker.LoadMasterKey(c.masterPath)
	if err != nil {
		return nil, nil, err
	}
	auditPath := strings.TrimSpace(c.auditPath)
	if auditPath == "" {
		auditPath = filepath.Join(filepath.Dir(secrets), "audit.jsonl")
	}
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		return nil, nil, err
	}
	ss, err := credbroker.OpenSecretStore(secrets, key, audit)
	if err != nil {
		return nil, nil, err
	}
	return ss, audit, nil
}

func runPut(replace bool, args []string) {
	fs := flag.NewFlagSet("cred-secret", flag.ExitOnError)
	c := addCommon(fs)
	name := fs.String("name", "", "entry name (e.g. cred/github_app/bridge)")
	typ := fs.String("type", "", "github_app, git_pat or api_key")
	upstream := fs.String("upstream", "", "optional upstream URL hint")
	username := fs.String("username", "", "optional git username (default x-access-token at use time)")
	appID := fs.Int64("app-id", 0, "GitHub App ID")
	installID := fs.Int64("installation-id", 0, "GitHub App installation ID")
	keyFile := fs.String("private-key-file", "", "read the App private key PEM from this 0600 file")
	keyStdin := fs.Bool("private-key-stdin", false, "read the App private key PEM from stdin")
	tokenFile := fs.String("token-file", "", "read a static token from this 0600 file")
	tokenStdin := fs.Bool("token-stdin", false, "read a static token from stdin")
	_ = fs.Parse(args)

	ss, _, err := c.open()
	must(err)
	in := credbroker.SecretInput{
		Name: *name, Type: *typ, Upstream: *upstream, Username: *username,
		AppID: *appID, InstallationID: *installID,
	}
	switch strings.ToLower(strings.TrimSpace(*typ)) {
	case credbroker.SecretKindGitHubApp:
		if strings.TrimSpace(*tokenFile) != "" || *tokenStdin {
			must(fmt.Errorf("cred-secret: github_app does not take a token input"))
		}
		in.PrivateKeyPEM, err = readOneSecret("private key", *keyFile, *keyStdin)
		must(err)
	case credbroker.SecretKindGitPAT, credbroker.SecretKindAPIKey:
		if strings.TrimSpace(*keyFile) != "" || *keyStdin {
			must(fmt.Errorf("cred-secret: static token import does not take a private-key input"))
		}
		in.Token, err = readOneSecret("token", *tokenFile, *tokenStdin)
		must(err)
	}
	info, err := ss.Put(c.actor, in, replace)
	must(err)
	printJSON(info)
}

func runDelete(args []string) {
	fs := flag.NewFlagSet("cred-secret", flag.ExitOnError)
	c := addCommon(fs)
	name := fs.String("name", "", "entry name")
	_ = fs.Parse(args)
	ss, _, err := c.open()
	must(err)
	must(ss.Delete(c.actor, *name))
	printJSON(map[string]any{"ok": true, "deleted": *name})
}

func runList(args []string) {
	fs := flag.NewFlagSet("cred-secret", flag.ExitOnError)
	c := addCommon(fs)
	asJSON := fs.Bool("json", true, "JSON output")
	_ = fs.Parse(args)
	ss, _, err := c.open()
	must(err)
	list := ss.List()
	if *asJSON {
		printJSON(list)
		return
	}
	for _, e := range list {
		fmt.Printf("%s\t%s\tv%d\t%s\n", e.Name, e.Type, e.Version, e.Fingerprint)
	}
}

func runRotate(args []string) {
	fs := flag.NewFlagSet("cred-secret", flag.ExitOnError)
	c := addCommon(fs)
	newKeyFile := fs.String("new-master-key-file", "", "new AES-256 key file (0600, 32 bytes raw/base64/hex)")
	writeKey := fs.Bool("write-key", false, "after a successful re-encrypt, replace the -master-key file")
	_ = fs.Parse(args)
	if *newKeyFile == "" {
		must(fmt.Errorf("cred-secret: -new-master-key-file is required"))
	}
	if *writeKey && strings.TrimSpace(c.masterPath) == "" {
		must(fmt.Errorf("cred-secret: -write-key requires -master-key"))
	}
	newKey, err := credbroker.LoadMasterKey(*newKeyFile)
	must(err)
	ss, _, err := c.open()
	must(err)
	must(ss.RotateMasterKey(c.actor, newKey))
	if *writeKey {
		must(credbroker.WriteMasterKey(c.masterPath, newKey))
		printJSON(map[string]any{"ok": true, "rotated": true, "key_file_updated": true})
		return
	}
	printJSON(map[string]any{"ok": true, "rotated": true, "key_file_updated": false})
}

// readOneSecret enforces exactly one input source.
func readOneSecret(label, file string, stdin bool) (string, error) {
	if (strings.TrimSpace(file) != "") == stdin {
		return "", fmt.Errorf("cred-secret: provide exactly one %s input", label)
	}
	var raw []byte
	var err error
	if f := strings.TrimSpace(file); f != "" {
		fi, statErr := os.Lstat(f)
		if statErr != nil {
			err = statErr
		} else if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			err = fmt.Errorf("input must be a regular file")
		} else if fi.Mode().Perm()&0o077 != 0 {
			err = fmt.Errorf("input mode %04o is not 0600", fi.Mode().Perm())
		} else if fi.Size() > maxSecretBytes {
			err = fmt.Errorf("input exceeds %d bytes", maxSecretBytes)
		} else {
			raw, err = os.ReadFile(f)
		}
	} else {
		raw, err = io.ReadAll(io.LimitReader(os.Stdin, maxSecretBytes+1))
		if err == nil && len(raw) > maxSecretBytes {
			err = fmt.Errorf("input exceeds %d bytes", maxSecretBytes)
		}
	}
	if err != nil {
		return "", fmt.Errorf("cred-secret: read %s: %w", label, err)
	}
	v := string(raw)
	if strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("cred-secret: %s is empty", label)
	}
	return v, nil
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
