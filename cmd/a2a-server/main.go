// Command a2a-server serves one (backend, runtime) pair over A2A v1.0.
// JSON-RPC is always mounted; gRPC (-grpc-addr) and HTTP+JSON (-rest-path) are
// opt-in and share the same SDK RequestHandler. Serving requires a real ACP
// adapter (-acp-command) and a bearer credential (-bearer-token-file).
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	bridgea2a "github.com/stickland1101/bridge/internal/a2a"
	"github.com/stickland1101/bridge/internal/a2aacp"
	"github.com/stickland1101/bridge/internal/a2aserver"
	"google.golang.org/grpc"
)

// stringList is a repeatable string flag (-acp-arg, -acp-env).
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// resolveSigningKey returns the artifact-URL signing key from either the inline
// flag or a file. The file form keeps the secret out of `ps`. An unreadable or
// empty file is a hard error. The key value is never logged nor echoed in an
// error message; only the file path appears.
func resolveSigningKey(inline, filePath string) (string, error) {
	if filePath == "" {
		return inline, nil
	}
	if inline != "" {
		return "", errors.New("a2a-server: set only one of -file-store-signing-key or -file-store-signing-key-file")
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("a2a-server: read -file-store-signing-key-file: %w", err)
	}
	key := strings.TrimSpace(string(raw))
	if key == "" {
		return "", fmt.Errorf("a2a-server: -file-store-signing-key-file %q is empty", filePath)
	}
	return key, nil
}

// openStores builds the durable task/file stores when their directories are
// configured. An empty directory means "not configured" (nil store, SDK
// in-memory behaviour). A file store without an explicit signing key gets an
// ephemeral random key: its signed URLs are only valid for this process, so
// pass -file-store-signing-key for any store that must survive a restart.
func openStores(taskDir, fileDir, signingKey, fileBaseURL string) (taskstore.Store, *bridgea2a.FileStore, error) {
	var ts taskstore.Store
	if taskDir != "" {
		s, err := bridgea2a.NewFileTaskStore(taskDir, nil)
		if err != nil {
			return nil, nil, err
		}
		ts = s
	}
	var fs *bridgea2a.FileStore
	if fileDir != "" {
		key := []byte(signingKey)
		if len(key) == 0 {
			key = make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return nil, nil, err
			}
			slog.Warn("a2a-server: no -file-store-signing-key; using an ephemeral key, signed URLs die with this process")
		}
		s, err := bridgea2a.NewFileStore(bridgea2a.FileStoreConfig{
			Root:       fileDir,
			SigningKey: key,
			BaseURL:    fileBaseURL,
		})
		if err != nil {
			return nil, nil, err
		}
		fs = s
	}
	return ts, fs, nil
}

// workspaceResolver maps a task to the workspace it ran in. The Snapshotter
// contract carries only a task ID, so the mapping is assembled here:
//
//	taskID -> TaskStore.Get -> Task.ContextID -> SessionStore.Get -> Cwd
//
// The executor stores the binding with the process -cwd (ExecutorConfig.Cwd),
// so a single-cwd runtime resolves trivially; the chain keeps working if a
// future SessionStore is per-context. A missing record or binding falls back to
// the process -cwd. With neither available the resolver fails rather than
// guessing a directory.
func workspaceResolver(tasks taskstore.Store, sessions a2aserver.SessionStore, fallbackCwd string) bridgea2a.WorkspaceResolver {
	return func(ctx context.Context, taskID a2a.TaskID) (bridgea2a.Workspace, error) {
		if tasks != nil {
			if stored, err := tasks.Get(ctx, taskID); err == nil && stored != nil && stored.Task != nil {
				if b, ok, err := sessions.Get(ctx, stored.Task.ContextID); err == nil && ok && b.Cwd != "" {
					return bridgea2a.Workspace{Root: b.Cwd, Backend: b.Backend}, nil
				}
			}
		}
		if fallbackCwd != "" {
			return bridgea2a.Workspace{Root: fallbackCwd}, nil
		}
		return bridgea2a.Workspace{}, fmt.Errorf("a2a-server: no workspace for task %s (no stored binding and -cwd is empty)", taskID)
	}
}

func main() {
	// 不预设 GOMEMLIMIT/GOGC 自设帽；需要边界时由部署显式设置 env。
	var (
		addr             = flag.String("addr", ":8080", "listen address")
		publicURL        = flag.String("public-url", "", "externally reachable base URL (default derived from -addr)")
		backend          = flag.String("backend", "claude", "backend: claude|pi|opencode|codex")
		backendVersion   = flag.String("backend-version", "", "backend version to prefix onto the card version")
		runtimeID        = flag.String("runtime-id", "", "runtime or lease identifier")
		runtimeKind      = flag.String("runtime-kind", "colab", "runtime kind: control|exec|colab")
		runtimeURL       = flag.String("runtime-url", "", "JSON-RPC base URL advertised in the card (default -public-url)")
		rpcPath          = flag.String("rpc-path", "/", "JSON-RPC mount path")
		grpcAddr         = flag.String("grpc-addr", "", "gRPC listen address, e.g. 127.0.0.1:18994 (empty: disabled)")
		restPath         = flag.String("rest-path", "", "HTTP+JSON path prefix, e.g. /rest (empty: disabled)")
		cwd              = flag.String("cwd", "", "ACP session working directory")
		printCard        = flag.Bool("print-card", false, "print the public AgentCard JSON and exit")
		taskStoreDir     = flag.String("task-store-dir", "", "durable task store directory (empty: SDK in-memory store)")
		fileStoreDir     = flag.String("file-store-dir", "", "artifact file store directory (empty: no /files/ route)")
		fileStoreSignKey = flag.String("file-store-signing-key", "", "signing key for artifact URLs (empty: ephemeral random key)")
		// -file-store-signing-key-file reads the key from a file instead of argv
		// so the value never shows up in `ps`. Whitespace/newlines are trimmed.
		// Mutually exclusive with -file-store-signing-key.
		fileStoreSignKeyFile = flag.String("file-store-signing-key-file", "", "read the artifact URL signing key from this file (alternative to -file-store-signing-key)")
		sessionStoreDir      = flag.String("session-store-dir", "", "durable contextId↔ACP session index directory (empty: in-memory only)")
		bearerToken          = flag.String("bearer-token", "", "bearer token for all A2A routes (prefer -bearer-token-file)")
		bearerTokenFile      = flag.String("bearer-token-file", "", "file with one or more bearer tokens, one per line (0600)")
		acpCommand           = flag.String("acp-command", "", "ACP adapter executable that serves real agent turns (required unless -print-card)")
		acpArgs              stringList
		acpEnv               stringList
		acpEnvFile           = flag.String("acp-env-file", "", "0600 KEY=VALUE file forwarded to the ACP adapter (secrets stay out of argv)")
		acpModelOption       = flag.String("acp-model-option", "", "optional session/set_config_option value for configId=model")
		acpAuthMethod        = flag.String("acp-auth-method", "", "optional ACP authenticate methodId")
		acpTimeout           = flag.Duration("acp-timeout", 5*time.Minute, "timeout for each ACP adapter call")
	)
	flag.Var(&acpArgs, "acp-arg", "extra argument for the ACP adapter (repeatable)")
	flag.Var(&acpEnv, "acp-env", "KEY=VALUE override for the ACP adapter (repeatable; prefer -acp-env-file for secrets)")
	flag.Parse()

	kind, err := parseRuntimeKind(*runtimeKind)
	if err != nil {
		fatal(err)
	}
	base := *publicURL
	if base == "" {
		host := *addr
		if strings.HasPrefix(host, ":") {
			host = "127.0.0.1" + host
		}
		base = "http://" + host
	}
	cardURL := *runtimeURL
	if cardURL == "" {
		cardURL = base
	}

	bindings := a2aserver.Bindings{
		GRPCAddr: *grpcAddr,
		RESTPath: *restPath,
		BaseURL:  base,
	}
	if err := bindings.Validate(); err != nil {
		fatal(err)
	}

	cardCfg := a2aserver.CardConfig{
		Backend:        a2aserver.Backend(*backend),
		BackendVersion: *backendVersion,
		Runtime: a2aserver.RuntimeInfo{
			ID:        *runtimeID,
			Kind:      kind,
			URL:       cardURL,
			Ephemeral: kind == a2aserver.RuntimeColab,
		},
		ProviderOrg: "bridge",
		ProviderURL: "https://github.com/stickland1101/bridge",
		Bindings:    bindings,
	}

	if *printCard {
		card, err := a2aserver.BuildCard(context.Background(), cardCfg)
		if err != nil {
			fatal(err)
		}
		raw, err := json.MarshalIndent(card, "", "  ")
		if err != nil {
			fatal(err)
		}
		fmt.Println(string(raw))
		return
	}

	tokens, err := resolveBearerTokens(*bearerToken, *bearerTokenFile)
	if err != nil {
		fatal(err)
	}
	if *acpCommand == "" {
		fatal(errors.New("a2a-server: -acp-command is required to serve real ACP turns"))
	}
	runner, err := a2aacp.New(a2aacp.Config{
		Command:          *acpCommand,
		Args:             append([]string(nil), acpArgs...),
		Env:              append([]string(nil), acpEnv...),
		EnvFile:          *acpEnvFile,
		Cwd:              *cwd,
		ModelOption:      *acpModelOption,
		AuthMethod:       *acpAuthMethod,
		PermissionPolicy: "approve-first",
		Timeout:          *acpTimeout,
		Stderr:           os.Stderr,
	})
	if err != nil {
		fatal(err)
	}
	defer func() { _ = runner.Close() }()

	signKey, err := resolveSigningKey(*fileStoreSignKey, *fileStoreSignKeyFile)
	if err != nil {
		fatal(err)
	}
	taskStore, fileStore, err := openStores(*taskStoreDir, *fileStoreDir, signKey, strings.TrimRight(base, "/")+"/files")
	if err != nil {
		fatal(err)
	}

	// Snapshots need both a FileStore (artifact bytes) and a workspace. The
	// session store is shared with the executor so the resolver can read the
	// binding the executor writes; without a FileStore snapshots stay disabled.
	var sessions a2aserver.SessionStore = a2aserver.NewInMemorySessionStore()
	sessionStoreKind := "memory"
	if *sessionStoreDir != "" {
		durable, err := a2aserver.NewFileSessionStore(filepath.Join(*sessionStoreDir, "sessions.json"))
		if err != nil {
			fatal(err)
		}
		sessions = durable
		sessionStoreKind = "file"
	}
	var snapshotter a2aserver.Snapshotter
	if fileStore != nil && *cwd != "" {
		snap, err := bridgea2a.NewWorkspaceSnapshotter(bridgea2a.WorkspaceSnapshotterConfig{
			FileStore: fileStore,
			Resolve:   workspaceResolver(taskStore, sessions, *cwd),
		})
		if err != nil {
			fatal(err)
		}
		snapshotter = a2aserver.AdaptSnapshotter(snap)
	} else if fileStore != nil {
		slog.Warn("a2a-server: -file-store-dir is set but -cwd is empty; workspace snapshots are disabled")
	}

	executor, err := a2aserver.NewExecutor(a2aserver.ExecutorConfig{
		Backend:     string(cardCfg.Backend),
		Runtime:     *runtimeID,
		Cwd:         *cwd,
		Runner:      runner,
		Sessions:    sessions,
		Snapshotter: snapshotter,
	})
	if err != nil {
		fatal(err)
	}
	srv, err := a2aserver.NewServer(a2aserver.Config{
		Card:      cardCfg,
		Executor:  executor,
		TaskStore: taskStore,
		FileStore: fileStore,
		RPCPath:   *rpcPath,
		Bindings:  bindings,
		PublicURL: base,
	})
	if err != nil {
		fatal(err)
	}

	if bindings.GRPCEnabled() {
		lis, err := net.Listen("tcp", bindings.GRPCAddr)
		if err != nil {
			fatal(fmt.Errorf("listen grpc %q: %w", bindings.GRPCAddr, err))
		}
		grpcSrv := grpc.NewServer(
			grpc.ChainUnaryInterceptor(unaryBearerInterceptor(tokens)),
			grpc.ChainStreamInterceptor(streamBearerInterceptor(tokens)),
		)
		a2agrpc.NewHandler(srv.RequestHandler()).RegisterWith(grpcSrv)
		go func() {
			if err := grpcSrv.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				slog.Error("a2a-server grpc serve", "error", err)
			}
		}()
	}

	mux := http.NewServeMux()
	mux.Handle("/healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}))
	mux.Handle("/", srv.Handler())
	guard, err := newBearerGuard(tokens, mux)
	if err != nil {
		fatal(err)
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           guard,
		ReadHeaderTimeout: 10 * time.Second,
	}
	slog.Info("a2a-server listening",
		"addr", *addr,
		"bindings", bindings.Enabled(),
		"grpc_addr", bindings.GRPCAddr,
		"rest_path", bindings.RESTPath,
		"endpoint", srv.EndpointURL(),
		"backend", string(cardCfg.Backend),
		"runtime", *runtimeID,
		"kind", string(kind),
		"acp_runner", *acpCommand,
		"session_store", sessionStoreKind,
		"bearer_required", true,
		"snapshots", snapshotter != nil,
	)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal(fmt.Errorf("listen: %w", err))
	}
}

func parseRuntimeKind(v string) (a2aserver.RuntimeKind, error) {
	switch kind := a2aserver.RuntimeKind(v); kind {
	case a2aserver.RuntimeControl, a2aserver.RuntimeExec, a2aserver.RuntimeColab:
		return kind, nil
	default:
		return "", fmt.Errorf("a2a-server: unknown runtime kind %q (want control, exec or colab)", v)
	}
}

func fatal(err error) {
	slog.Error("a2a-server", "error", err)
	os.Exit(1)
}
