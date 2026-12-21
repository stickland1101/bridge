package a2aserver

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// Bindings declares which A2A transports one runtime serves. JSON-RPC is
// always enabled; gRPC and HTTP+JSON are opt-in and are advertised on the
// AgentCard only when actually mounted.
type Bindings struct {
	// GRPCAddr is the gRPC listen address ("host:port" or ":port"). Empty means
	// the gRPC binding is disabled. A wildcard host is advertised as 127.0.0.1.
	GRPCAddr string
	// RESTPath is the URL path prefix of the HTTP+JSON binding (e.g. "/rest").
	// It must start with a slash and cannot be "/". Empty disables the binding.
	RESTPath string
	// BaseURL is the externally reachable base URL used to build the HTTP+JSON
	// interface URL. Empty falls back to the JSON-RPC Runtime.URL.
	BaseURL string
}

// GRPCEnabled reports whether the gRPC binding is configured.
func (b Bindings) GRPCEnabled() bool { return strings.TrimSpace(b.GRPCAddr) != "" }

// RESTEnabled reports whether the HTTP+JSON binding is configured.
func (b Bindings) RESTEnabled() bool { return strings.TrimSpace(b.RESTPath) != "" }

// Enabled lists the transport names in a stable order for startup logs.
func (b Bindings) Enabled() []string {
	out := []string{"jsonrpc"}
	if b.GRPCEnabled() {
		out = append(out, "grpc")
	}
	if b.RESTEnabled() {
		out = append(out, "http+json")
	}
	return out
}

// Validate rejects malformed opt-in bindings. Empty values mean "disabled"
// and are always valid.
func (b Bindings) Validate() error {
	if b.GRPCEnabled() {
		if _, err := grpcInterfaceURL(b.GRPCAddr); err != nil {
			return err
		}
	}
	if b.RESTEnabled() {
		if _, err := normalizeRESTPath(b.RESTPath); err != nil {
			return err
		}
	}
	return nil
}

// normalizeRESTPath canonicalises a configured REST prefix.
func normalizeRESTPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("a2aserver: rest path %q must start with '/'", p)
	}
	if strings.ContainsAny(p, "?#") {
		return "", fmt.Errorf("a2aserver: rest path %q must not contain a query or fragment", p)
	}
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "", fmt.Errorf("a2aserver: rest path must be a prefix such as /rest, not /")
	}
	return p, nil
}

// grpcInterfaceURL turns a listen address into the URL advertised on the card.
// a2a-go's gRPC transport dials this URL directly.
func grpcInterfaceURL(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("a2aserver: invalid grpc address %q: %w", addr, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("a2aserver: invalid grpc address %q: port must be 1-65535", addr)
	}
	if host == "" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// interfaces builds the card's SupportedInterfaces from the enabled
// bindings. runtimeURL is the JSON-RPC endpoint; the HTTP+JSON interface is
// rooted at BaseURL (or runtimeURL when no separate base was configured).
func (b Bindings) interfaces(runtimeURL string) ([]*a2a.AgentInterface, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	out := []*a2a.AgentInterface{
		a2a.NewAgentInterface(runtimeURL, a2a.TransportProtocolJSONRPC),
	}
	if b.GRPCEnabled() {
		u, err := grpcInterfaceURL(b.GRPCAddr)
		if err != nil {
			return nil, err
		}
		out = append(out, a2a.NewAgentInterface(u, a2a.TransportProtocolGRPC))
	}
	if b.RESTEnabled() {
		p, err := normalizeRESTPath(b.RESTPath)
		if err != nil {
			return nil, err
		}
		base := strings.TrimSpace(b.BaseURL)
		if base == "" {
			base = runtimeURL
		}
		out = append(out, a2a.NewAgentInterface(strings.TrimRight(base, "/")+p, a2a.TransportProtocolHTTPJSON))
	}
	return out, nil
}
