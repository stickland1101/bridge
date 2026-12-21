package a2aserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var errLiveUnwired = errors.New("no ACP host wired into this scaffold")

// liveUnwiredRunner mirrors the binary's placeholder runner: it never opens an
// ACP session. Every turn therefore fails at the application layer, which is
// exactly what proves a transport reached the shared RequestHandler.
type liveUnwiredRunner struct{}

func (liveUnwiredRunner) EnsureSession(context.Context, SessionRequest) (string, error) {
	return "", errLiveUnwired
}

func (liveUnwiredRunner) RunTurn(context.Context, TurnRequest) iter.Seq2[TurnUpdate, error] {
	return func(yield func(TurnUpdate, error) bool) {
		yield(TurnUpdate{}, errLiveUnwired)
	}
}

func (liveUnwiredRunner) CancelTurn(context.Context, string) error { return nil }

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe listener: %v", err)
	}
	addr := lis.Addr().String()
	if err := lis.Close(); err != nil {
		t.Fatalf("close probe listener: %v", err)
	}
	return addr
}

// TestBindingsLiveTransports exercises all three bindings against real
// localhost listeners. The unwired runner makes each SendMessage fail with an
// application error: that is the expected signal that the transport worked.
func TestBindingsLiveTransports(t *testing.T) {
	grpcAddr := freeLoopbackAddr(t)
	const restPath = "/rest"

	exec, err := NewExecutor(ExecutorConfig{
		Backend: string(BackendClaude),
		Runtime: "live-bindings-test",
		Cwd:     "/work/repo",
		Runner:  liveUnwiredRunner{},
	})
	if err != nil {
		t.Fatalf("NewExecutor: %v", err)
	}
	srv, err := NewServer(Config{
		Card: CardConfig{
			Backend:     BackendClaude,
			Runtime:     RuntimeInfo{ID: "live-bindings", Kind: RuntimeExec},
			ProviderOrg: "bridge",
		},
		Executor: exec,
		Bindings: Bindings{GRPCAddr: grpcAddr, RESTPath: restPath},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.SetPublicURL(ts.URL)

	// Card advertised over HTTP matches the listeners actually mounted.
	card := fetchCard(t, ts.URL)
	wantInterfaces := map[a2a.TransportProtocol]string{
		a2a.TransportProtocolJSONRPC:  ts.URL,
		a2a.TransportProtocolGRPC:     "http://" + grpcAddr,
		a2a.TransportProtocolHTTPJSON: ts.URL + restPath,
	}
	if len(card.SupportedInterfaces) != len(wantInterfaces) {
		t.Fatalf("card interfaces = %d, want %d", len(card.SupportedInterfaces), len(wantInterfaces))
	}
	for _, iface := range card.SupportedInterfaces {
		if want, ok := wantInterfaces[iface.ProtocolBinding]; !ok || want != iface.URL {
			t.Errorf("card interface %q = %q, want %q", iface.ProtocolBinding, iface.URL, wantInterfaces[iface.ProtocolBinding])
		}
		delete(wantInterfaces, iface.ProtocolBinding)
	}
	if len(wantInterfaces) != 0 {
		t.Errorf("card is missing interfaces: %v", wantInterfaces)
	}

	// JSON-RPC: still mounted at the runtime endpoint, client reaches the
	// handler and gets the unwired-runner application error.
	client, err := a2aclient.NewFromCard(context.Background(), card)
	if err != nil {
		t.Fatalf("NewFromCard: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = client.SendMessage(ctx, &a2a.SendMessageRequest{Message: userMsg("hello", "jsonrpc-live", "")})
	if err == nil || !strings.Contains(err.Error(), errLiveUnwired.Error()) {
		t.Errorf("JSON-RPC SendMessage error = %v, want unwired-runner failure", err)
	}

	// gRPC: separate listener, SDK handler registered with grpc.Server.
	lis, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		t.Fatalf("listen grpc %q: %v", grpcAddr, err)
	}
	grpcSrv := grpc.NewServer()
	a2agrpc.NewHandler(srv.RequestHandler()).RegisterWith(grpcSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	t.Cleanup(grpcSrv.Stop)

	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	pbReq, err := pbconv.ToProtoSendMessageRequest(&a2a.SendMessageRequest{
		Message: userMsg("hello", "grpc-live", ""),
	})
	if err != nil {
		t.Fatalf("ToProtoSendMessageRequest: %v", err)
	}
	pbClient := a2apb.NewA2AServiceClient(conn)
	grpcCtx := metadata.AppendToOutgoingContext(ctx, a2a.SvcParamVersion, string(a2a.Version))
	_, err = pbClient.SendMessage(grpcCtx, pbReq)
	if status.Code(err) != codes.Internal || !strings.Contains(err.Error(), errLiveUnwired.Error()) {
		t.Errorf("gRPC SendMessage error = %v (code %s), want Internal with unwired-runner failure", err, status.Code(err))
	}
	// A second method proves the service is really registered, not just a
	// dialled port: unknown task must be an A2A NotFound, not Unimplemented.
	_, err = pbClient.GetTask(grpcCtx, &a2apb.GetTaskRequest{Id: "does-not-exist"})
	if status.Code(err) != codes.NotFound {
		t.Errorf("gRPC GetTask error = %v (code %s), want NotFound (not Unimplemented)", err, status.Code(err))
	}

	// HTTP+JSON: both /message:send and /tasks/{id} are mounted under the
	// configured prefix and return google.rpc.Status-shaped A2A errors.
	body, err := json.Marshal(&a2a.SendMessageRequest{Message: userMsg("hello", "rest-live", "")})
	if err != nil {
		t.Fatalf("marshal REST request: %v", err)
	}
	code, raw := postREST(t, http.MethodPost, ts.URL+restPath+"/message:send", bytes.NewReader(body))
	env := decodeRESTError(t, raw)
	if code != http.StatusInternalServerError || env.Code != code || env.Status != "INTERNAL" {
		t.Errorf("REST send: HTTP %d body %s, want %d with INTERNAL status", code, raw, http.StatusInternalServerError)
	}
	if !strings.Contains(env.Message, errLiveUnwired.Error()) {
		t.Errorf("REST send message = %q, want unwired-runner failure", env.Message)
	}
	if len(env.Details) == 0 {
		t.Errorf("REST send error has no A2A ErrorInfo detail: %s", raw)
	}

	code, raw = postREST(t, http.MethodGet, ts.URL+restPath+"/tasks/does-not-exist", nil)
	env = decodeRESTError(t, raw)
	if code != http.StatusNotFound || env.Code != code {
		t.Errorf("REST task path: HTTP %d body %s, want structured 404 (not a plain 404)", code, raw)
	}
	if len(env.Details) == 0 {
		t.Errorf("REST task error has no A2A ErrorInfo detail: %s", raw)
	}
}

func fetchCard(t *testing.T, baseURL string) *a2a.AgentCard {
	t.Helper()
	resp, err := http.Get(baseURL + a2asrv.WellKnownAgentCardPath)
	if err != nil {
		t.Fatalf("fetch card: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch card: HTTP %d", resp.StatusCode)
	}
	var card a2a.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		t.Fatalf("decode card: %v", err)
	}
	return &card
}

func postREST(t *testing.T, method, url string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatalf("new REST request: %v", err)
	}
	req.Header.Set("Content-Type", "application/a2a+json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("REST request %s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read REST response: %v", err)
	}
	return resp.StatusCode, raw
}

type restErrorBody struct {
	Code    int               `json:"code"`
	Status  string            `json:"status"`
	Message string            `json:"message"`
	Details []json.RawMessage `json:"details"`
}

func decodeRESTError(t *testing.T, raw []byte) restErrorBody {
	t.Helper()
	var env struct {
		Error restErrorBody `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode REST error %q: %v", raw, err)
	}
	if env.Error.Code == 0 || env.Error.Status == "" || env.Error.Message == "" {
		t.Fatalf("REST error is not a google.rpc.Status A2A error: %s", raw)
	}
	return env.Error
}
