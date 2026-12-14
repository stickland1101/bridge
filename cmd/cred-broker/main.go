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
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

func main() {
	cfgPath := flag.String("config", "", "path to cred-broker JSON config (required)")
	dataAddr := flag.String("data-addr", "", "override data plane address (must be loopback)")
	adminSock := flag.String("admin-socket", "", "override admin unix socket path")
	stateDir := flag.String("state-dir", "", "override state dir (capabilities.json, audit.jsonl)")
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

	entries := cfg.EntryMap()
	srv := credbroker.NewServer(store, audit, entries)
	if cfg.SecretStore != "" {
		// The keyring is fail-closed: a missing/wrong master key stops the
		// broker before it can serve a request. No key material is logged.
		key, err := credbroker.LoadMasterKey(cfg.MasterKeyFile)
		if err != nil {
			log.Printf("cred-broker: %v", err)
			os.Exit(1)
		}
		ssecrets, err := credbroker.OpenSecretStore(cfg.SecretStore, key, audit)
		if err != nil {
			log.Printf("cred-broker: %v", err)
			os.Exit(1)
		}
		if cfg.GitHubAPIBase != "" {
			if err := ssecrets.SetGitHubAPIBase(cfg.GitHubAPIBase); err != nil {
				log.Printf("cred-broker: %v", err)
				os.Exit(1)
			}
		}
		srv.EnableSecretStore(ssecrets)
		log.Printf("cred-broker: encrypted secret store enabled (entries=%d)", len(ssecrets.List()))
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
