package a2aserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
)

// ArtifactFileStore is the narrow slice of the artifact-sync FileStore that the
// signed-URL HTTP handler needs. artifact-sync's *a2a.FileStore satisfies it
// directly (VerifyURL + Open), so wiring it needs no adapter. The handler the
// artifact-sync report left unmounted lives here.
type ArtifactFileStore interface {
	VerifyURL(raw string) (hash string, err error)
	Open(hash string) (*os.File, error)
}

// Config assembles one runtime's A2A server.
type Config struct {
	// Card describes the (backend, runtime) this server represents. Its
	// Runtime.URL is overwritten with the server's endpoint URL.
	Card CardConfig
	// Executor bridges A2A tasks to ACP turns.
	Executor *Executor
	// TaskStore is the pluggable a2a-go store. Pass artifact-sync's
	// FileTaskStore here for durability; nil uses the SDK in-memory store.
	TaskStore taskstore.Store
	// FileStore, when set, serves signed artifact bytes at FileBasePath.
	FileStore ArtifactFileStore
	// RPCPath is where the JSON-RPC binding is mounted. Empty means "/".
	RPCPath string
	// Bindings selects the opt-in transports mounted by this server. The
	// JSON-RPC binding is always mounted at RPCPath; gRPC is served by the
	// caller on GRPCAddr using RequestHandler, and HTTP+JSON is mounted under
	// RESTPath. The card advertises exactly what is mounted here.
	Bindings Bindings
	// FileBasePath is where the FileStore handler is mounted. Defaults to
	// "/files/" when FileStore is set.
	FileBasePath string
	// PublicURL is the externally reachable base URL of this runtime. It can be
	// updated after construction with SetPublicURL (e.g. under httptest).
	PublicURL string
	// ExtendedCard, when set, is returned by GetExtendedAgentCard verbatim. If
	// nil it is derived from Card via BuildExtendedCard.
	ExtendedCard *a2a.AgentCard
	// HandlerOptions are appended to the SDK request handler options.
	HandlerOptions []a2asrv.RequestHandlerOption
}

// Server is an assembled A2A runtime HTTP stack.
type Server struct {
	cfg       Config
	handler   a2asrv.RequestHandler
	mux       *http.ServeMux
	publicURL atomic.Value // string
}

// NewServer assembles the JSON-RPC binding, the public card handler, the
// optional FileStore handler, and the SDK request handler.
//
// A2A-Version is enforced by the SDK: a missing header is read as 0.3 and
// rejected with JSON-RPC -32009 (VERSION_NOT_SUPPORTED), never served as 0.3.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Executor == nil {
		return nil, errors.New("a2aserver: server requires an executor")
	}
	if err := cfg.Bindings.Validate(); err != nil {
		return nil, err
	}
	restPath, err := normalizeRESTPath(cfg.Bindings.RESTPath)
	if err != nil {
		return nil, err
	}
	cfg.Bindings.RESTPath = restPath
	cfg.RPCPath = normalizeRPCPath(cfg.RPCPath)
	if cfg.FileStore != nil && cfg.FileBasePath == "" {
		cfg.FileBasePath = "/files/"
	}
	if restPath != "" {
		for _, reserved := range []string{cfg.RPCPath, a2asrv.WellKnownAgentCardPath, cfg.FileBasePath} {
			if reserved != "" && restPath == strings.TrimRight(reserved, "/") {
				return nil, fmt.Errorf("a2aserver: rest path %q conflicts with an existing route", restPath)
			}
		}
	}

	s := &Server{cfg: cfg}
	s.publicURL.Store(cfg.PublicURL)

	opts := make([]a2asrv.RequestHandlerOption, 0, len(cfg.HandlerOptions)+2)
	if cfg.TaskStore != nil {
		opts = append(opts, a2asrv.WithTaskStore(cfg.TaskStore))
	}
	opts = append(opts, a2asrv.WithExtendedAgentCardProducer(
		a2asrv.ExtendedAgentCardProducerFn(func(ctx context.Context, _ *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
			if s.cfg.ExtendedCard != nil {
				return s.cfg.ExtendedCard, nil
			}
			return BuildExtendedCard(ctx, s.cardConfig())
		}),
	))
	opts = append(opts, cfg.HandlerOptions...)
	s.handler = a2asrv.NewHandler(cfg.Executor, opts...)

	mux := http.NewServeMux()
	cardProducer := a2asrv.AgentCardProducerFn(func(ctx context.Context) (*a2a.AgentCard, error) {
		return BuildCard(ctx, s.cardConfig())
	})
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewAgentCardHandler(cardProducer))
	mux.Handle(cfg.RPCPath, a2asrv.NewJSONRPCHandler(s.handler))
	if restPath != "" {
		// The SDK's REST handler is rooted at /; StripPrefix makes every A2A
		// REST route (e.g. /message:send, /tasks/{id}) live under the prefix.
		mux.Handle(restPath+"/", http.StripPrefix(restPath, a2asrv.NewRESTHandler(s.handler)))
	}
	if cfg.FileStore != nil && cfg.FileBasePath != "" {
		mux.Handle(cfg.FileBasePath, s.fileHandler())
	}
	s.mux = mux

	return s, nil
}

// Handler returns the mounted http.Handler.
func (s *Server) Handler() http.Handler { return s.mux }

// RequestHandler returns the transport-agnostic SDK handler. It backs every
// binding: JSON-RPC and HTTP+JSON are mounted here, and the gRPC server is
// wired with a2agrpc.NewHandler(s.RequestHandler()).RegisterWith(grpcServer).
func (s *Server) RequestHandler() a2asrv.RequestHandler { return s.handler }

// SetPublicURL updates the base URL used to build card interfaces. Safe to call
// after NewServer, before serving requests.
func (s *Server) SetPublicURL(u string) { s.publicURL.Store(u) }

// EndpointURL returns the absolute URL of the JSON-RPC binding.
func (s *Server) EndpointURL() string { return s.endpointURL() }

func (s *Server) cardConfig() CardConfig {
	c := s.cfg.Card
	c.Runtime.URL = s.endpointURL()
	c.Bindings = s.cfg.Bindings
	if c.Bindings.BaseURL == "" {
		c.Bindings.BaseURL = s.publicURL.Load().(string)
	}
	return c
}

func (s *Server) endpointURL() string {
	base := strings.TrimRight(s.publicURL.Load().(string), "/")
	p := s.cfg.RPCPath
	if p == "/" {
		p = ""
	}
	return base + p
}

func normalizeRPCPath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func (s *Server) fileHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
			scheme = p
		}
		raw := scheme + "://" + r.Host + r.URL.RequestURI()
		hash, err := s.cfg.FileStore.VerifyURL(raw)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		f, err := s.cfg.FileStore.Open(hash)
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", hash))
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
			return
		}
		http.ServeContent(w, r, hash, info.ModTime(), f)
	})
}
