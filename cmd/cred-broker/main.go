// Command cred-broker is the minimal cred-broker POC: capability tokens over a
// 0600 unix socket plus a policy-checked git smart-HTTP relay on loopback.
//
// It does not touch the production staged PAT, does not deploy anything and
// does not read any real credential. Upstream credentials are referenced by
// env-var name or file path in the config and are read per request.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

func main() {
	// 不预设 GOMEMLIMIT/GOGC 自设帽；需要边界时由部署显式设置 env。
	cfgPath := flag.String("config", "", "path to cred-broker JSON config (required)")
	dataAddr := flag.String("data-addr", "", "override data plane address (must be loopback)")
	adminSock := flag.String("admin-socket", "", "override admin unix socket path")
	stateDir := flag.String("state-dir", "", "override state dir (capabilities.json, audit.jsonl)")
	keystoreSource := flag.String("keystore-source", "", "secret store source: db (default, unified bridge.db + keys.json fallback) or keys_json (escape hatch)")
	keystoreDual := flag.String("keystore-dualwrite", "", "mirror DB secret mutations to keys.json during observation: on (default) or off")
	flag.Parse()

	log.SetFlags(log.LstdFlags | log.LUTC)
	if *cfgPath == "" {
		fmt.Fprintln(os.Stderr, "cred-broker: -config is required")
		os.Exit(2)
	}
	cfg, err := credbroker.LoadConfig(*cfgPath)
	if err != nil {
		log.Printf("cred-broker: %v", err)
		os.Exit(2)
	}
	if *dataAddr != "" {
		cfg.DataAddr = *dataAddr
	}
	if *adminSock != "" {
		cfg.AdminSocket = *adminSock
	}
	if *stateDir != "" {
		cfg.StateDir = *stateDir
	}
	if err := cfg.Validate(); err != nil {
		log.Printf("cred-broker: %v", err)
		os.Exit(2)
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		log.Printf("cred-broker: state dir: %v", err)
		os.Exit(1)
	}

	store, err := credbroker.OpenStore(filepath.Join(cfg.StateDir, "capabilities.json"))
	if err != nil {
		log.Printf("cred-broker: %v", err)
		os.Exit(1)
	}
	audit, err := credbroker.OpenAuditLog(filepath.Join(cfg.StateDir, "audit.jsonl"))
	if err != nil {
		log.Printf("cred-broker: %v", err)
		os.Exit(1)
	}

	// Unified credential event/current-state store (cred_events and
	// cred_capabilities in bridge.db). Open never fails broker startup: if the
	// database is unavailable the sink buffers rows in a local 0600 spool and
	// replays them when a writable DB peer appears.
	credSink := credevents.OpenSink(credevents.Options{})
	defer credSink.Close()
	audit.SetSink(credevents.NewBrokerAuditSink(credSink))
	store.SetCapabilitySink(credevents.NewBrokerCapabilitySink(credSink))
	// JSONL remains a dual-write transition until operators flip dash to read
	// the unified DB and set BRIDGE_CRED_AUDIT_JSONL=off.
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_CRED_AUDIT_JSONL"))); v == "off" || v == "0" || v == "false" || v == "no" {
		audit.SetFileEnabled(false)
		log.Printf("cred-broker: legacy audit.jsonl disabled; unified cred_events is authoritative")
	}
	if err := store.SyncCapabilities(); err != nil {
		log.Printf("cred-broker: capability unified-db sync deferred to spool: %v", err)
	}
	log.Printf("cred-broker: unified cred events sink %v", credSink.Health())

	entries := cfg.EntryMap()
	srv := credbroker.NewServer(store, audit, entries)
	// Broker-side mirror (CRED_MIRROR): env overrides config, default off.
	// It only ever serves upload-pack; pushes keep the upstream ref policy.
	mirrorMode := strings.TrimSpace(os.Getenv("CRED_MIRROR"))
	if mirrorMode == "" {
		mirrorMode = cfg.Mirror
	}
	if mirrorMode != "" && strings.ToLower(mirrorMode) != "off" {
		mirrorDir := cfg.MirrorDir
		if mirrorDir == "" {
			mirrorDir = filepath.Join(cfg.StateDir, "git-mirror")
		}
		if err := srv.Git.EnableGitMirror(credbroker.MirrorConfig{
			Mode:      mirrorMode,
			Dir:       mirrorDir,
			TTL:       time.Duration(cfg.MirrorTTLSeconds) * time.Second,
			MaxBytes:  cfg.MirrorMaxBytes,
			Retention: time.Duration(cfg.MirrorRetentionSeconds) * time.Second,
			Repos:     cfg.MirrorRepos,
		}); err != nil {
			log.Printf("cred-broker: git mirror: %v", err)
			os.Exit(2)
		}
		srv.Git.SetMirrorLogger(log.Printf)
		log.Printf("cred-broker: git mirror enabled mode=%s dir=%s", mirrorMode, mirrorDir)
	}
	if cfg.BundlePush {
		// Stage5 banner: the bundle-push plane is opt-in and logged so an
		// operator can see exactly which broker has it open.
		srv.EnableBundlePush(cfg.BundleMaxBytes)
		log.Printf("cred-broker: bundle-push plane enabled (max_bytes=%d)", cfg.BundleMaxBytes)
	}
	if cfg.LeaseBootstrap {
		// Stage6 banner: lease-scoped issuance is opt-in and admin-socket only.
		srv.EnableLeaseBootstrap()
		log.Printf("cred-broker: lease-bootstrap issuance enabled (admin socket only)")
	}
	if cfg.CapabilityOnly {
		// Stage8: every capability must be bound to a lease; an unbound
		// /v1/capability request is refused instead of minting a token that
		// could outlive the lane. This is a fail-closed operator choice.
		srv.CapabilityOnly = true
		log.Printf("cred-broker: capability-only mode: unbound capability issue refused")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	credSink.StartReplay(ctx, 15*time.Second)

	// Encrypted entry keystore (opt-in). When off, nothing below changes: no key
	// file is read, no keys.json is created, key_ref entries were already
	// refused by config validation.
	if cfg.Keystore {
		master, err := credbroker.LoadKeyMaster(cfg.KeyFile)
		if err != nil {
			log.Printf("cred-broker: keystore master key: %v", err)
			os.Exit(1)
		}
		sourceRaw := strings.TrimSpace(*keystoreSource)
		if sourceRaw == "" {
			sourceRaw = strings.TrimSpace(os.Getenv("BRIDGE_CRED_SECRETS_SOURCE"))
		}
		source := "db"
		switch strings.ToLower(sourceRaw) {
		case "", "db", "bridge.db", "sqlite":
			source = "db"
		case "keys_json", "keys.json", "legacy", "file":
			source = "keys_json"
		default:
			log.Printf("cred-broker: unknown keystore source %q (want db or keys_json)", sourceRaw)
			os.Exit(2)
		}
		dualRaw := strings.TrimSpace(*keystoreDual)
		if dualRaw == "" {
			dualRaw = strings.TrimSpace(os.Getenv("BRIDGE_CRED_SECRETS_DUALWRITE"))
		}
		disableMirror := false
		switch strings.ToLower(dualRaw) {
		case "off", "0", "false", "no":
			disableMirror = true
		case "", "on", "1", "true", "yes":
		default:
			log.Printf("cred-broker: unknown keystore-dualwrite %q (want on or off)", dualRaw)
			os.Exit(2)
		}
		ksPath := filepath.Join(cfg.StateDir, credbroker.KeystoreFile)
		var secretDB credbroker.SecretStore
		if source == "db" {
			secretDB = credevents.NewBrokerSecretStore(credSink)
		}
		ks, err := credbroker.OpenKeyStoreWithOptions(ksPath, master, audit, credbroker.KeyStoreOptions{
			DB: secretDB, Source: source, DisableKeysJSONMirror: disableMirror,
		})
		if err != nil {
			log.Printf("cred-broker: keystore: %v", err)
			os.Exit(1)
		}
		if source == "db" {
			res, ierr := ks.ImportLegacy(context.Background())
			if ierr != nil {
				log.Printf("cred-broker: legacy keys.json import deferred: %v (entries=%d existing=%d imported=%d)",
					ierr, res.Total, res.Existing, res.Imported)
				if ks.DBError() != "" {
					log.Printf("cred-broker: database unavailable at open; serving keys.json fallback (entries=%d)", len(ks.List()))
				}
			} else {
				log.Printf("cred-broker: legacy keys.json import entries=%d existing=%d imported=%d names=%v",
					res.Total, res.Existing, res.Imported, res.Names)
			}
		}
		// Fail fast on a typo: a key_ref that does not resolve would otherwise
		// only surface on the first lane request, as a deny.
		for _, e := range cfg.Entries {
			refs := []string{e.KeyRef}
			for _, h := range e.Headers {
				refs = append(refs, h.KeyRef)
			}
			for _, ref := range refs {
				if strings.TrimSpace(ref) == "" {
					continue
				}
				if err := ks.Verify(ref); err != nil {
					log.Printf("cred-broker: entry %q: %v", e.Name, err)
					os.Exit(1)
				}
			}
		}
		// Fail loud on ref-policy drift: a persisted git entry ceiling that
		// no longer covers the code lane policy (fix/feat/*)
		// would otherwise look healthy here and refuse every affected lane
		// at mint time with an opaque 403 scope-exceeded. Refuse to start
		// instead, naming the entry and the missing patterns; the operator
		// repairs the entry with cred-key update (which does not run this
		// check) and restarts. Only entries this config references by
		// key_ref are checked (ValidateLaneRefSync itself skips non-git
		// entries): a lane-only git entry is valid, an ai/api entry has no
		// ref ceiling. With no key_ref entries there is nothing to check and
		// the store-wide form must not run.
		if refs := cfg.KeyRefs(); len(refs) > 0 {
			if err := ks.ValidateLaneRefSync(refs...); err != nil {
				log.Printf("cred-broker: ref-policy-sync check failed (fail-loud): %v", err)
				os.Exit(1)
			}
		}
		cfg.BindKeyStore(ks)
		srv.SetKeyStore(ks)
		log.Printf("cred-broker: encrypted keystore enabled (source=%s, keys_json_mirror=%v, entries=%d)",
			source, source == "db" && !disableMirror, len(ks.List()))
		if cfg.DirectMint {
			// Fail fast on a missing direct-mint key without decrypting it here:
			// the key is resolved and decoded only when minting a token.
			if _, err := ks.Get(credDirectKeyRef); err != nil {
				log.Printf("cred-broker: direct_mint key_ref %s: %v", credDirectKeyRef, err)
				os.Exit(1)
			}
			entryName := strings.TrimSpace(cfg.DirectEntry)
			if entryName == "" {
				entryName = "git/github"
			}
			if err := srv.EnableDirectMint(credDirectMintConfig(cfg, entryName)); err != nil {
				log.Printf("cred-broker: direct_mint: %v", err)
				os.Exit(1)
			}
			log.Printf("cred-broker: direct git mint enabled (entry=%s app_id=%s install_id=%s key_ref=%s)",
				entryName, cfg.DirectAppID, cfg.DirectInstallID, credDirectKeyRef)
		}
	}

	if cfg.DirectFetch {
		if err := srv.EnableDirectFetch(credbroker.DirectFetchConfig{
			APIBaseURL: cfg.DirectFetchAPIBase,
		}); err != nil {
			log.Printf("cred-broker: direct-fetch plane: %v", err)
			os.Exit(1)
		}
		log.Printf("cred-broker: direct-fetch exchange enabled (POST %s, entry=%s)", credbroker.DirectFetchPath, credbroker.DirectFetchEntry)
	}

	// Admin plane: unix socket only, 0600. Remove a stale socket first, but
	// only if it is a socket (never clobber a regular file).
	if fi, statErr := os.Lstat(cfg.AdminSocket); statErr == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			log.Printf("cred-broker: admin socket path %s exists and is not a socket", cfg.AdminSocket)
			os.Exit(1)
		}
		_ = os.Remove(cfg.AdminSocket)
	}
	if err := os.MkdirAll(filepath.Dir(cfg.AdminSocket), 0o700); err != nil {
		log.Printf("cred-broker: admin socket dir: %v", err)
		os.Exit(1)
	}
	adminLn, err := net.Listen("unix", cfg.AdminSocket)
	if err != nil {
		log.Printf("cred-broker: listen admin socket: %v", err)
		os.Exit(1)
	}
	if err := os.Chmod(cfg.AdminSocket, 0o600); err != nil {
		log.Printf("cred-broker: chmod admin socket: %v", err)
		os.Exit(1)
	}

	dataLn, err := net.Listen("tcp", cfg.DataAddr)
	if err != nil {
		log.Printf("cred-broker: listen data plane: %v", err)
		os.Exit(1)
	}

	adminSrv := &http.Server{Handler: srv.AdminHandler(), ReadHeaderTimeout: 10 * time.Second}
	dataSrv := &http.Server{Handler: srv.DataHandler(), ReadHeaderTimeout: 30 * time.Second}

	go func() {
		log.Printf("cred-broker: admin plane on unix:%s (0600)", cfg.AdminSocket)
		if err := adminSrv.Serve(adminLn); err != nil && err != http.ErrServerClosed {
			log.Printf("cred-broker: admin server: %v", err)
			stop()
		}
	}()
	go func() {
		log.Printf("cred-broker: data plane on %s (entries=%d)", cfg.DataAddr, len(entries))
		if err := dataSrv.Serve(dataLn); err != nil && err != http.ErrServerClosed {
			log.Printf("cred-broker: data server: %v", err)
			stop()
		}
	}()

	<-ctx.Done()
	log.Printf("cred-broker: shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = dataSrv.Shutdown(shutdownCtx)
	_ = adminSrv.Shutdown(shutdownCtx)
	_ = os.Remove(cfg.AdminSocket)
}

const credDirectKeyRef = credbroker.DirectKeyRef

func credDirectMintConfig(cfg *credbroker.Config, entryName string) credbroker.DirectMintConfig {
	return credbroker.DirectMintConfig{
		AppID: cfg.DirectAppID, InstallID: cfg.DirectInstallID,
		Entry: entryName, KeyRef: credDirectKeyRef, APIBase: cfg.DirectAPIBase,
	}
}
