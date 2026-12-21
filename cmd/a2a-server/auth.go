package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// bearerGuard enforces the bearer scheme advertised in the AgentCard. Only
// /healthz is exempt so liveness probes work without a credential; A2A RPC,
// the card, REST and /files/ all require a valid bearer token.
type bearerGuard struct {
	tokens [][]byte
	next   http.Handler
}

func newBearerGuard(tokens [][]byte, next http.Handler) (*bearerGuard, error) {
	if len(tokens) == 0 {
		return nil, errors.New("a2a-server: no bearer token configured (set -bearer-token-file)")
	}
	for _, t := range tokens {
		if len(t) == 0 {
			return nil, errors.New("a2a-server: bearer token must not be empty")
		}
	}
	return &bearerGuard{tokens: tokens, next: next}, nil
}

func (g *bearerGuard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		g.next.ServeHTTP(w, r)
		return
	}
	presented, ok := bearerFromHeader(r.Header.Get("Authorization"))
	if !ok {
		g.reject(w, r)
		return
	}
	for _, token := range g.tokens {
		if subtle.ConstantTimeCompare(presented, token) == 1 {
			g.next.ServeHTTP(w, r)
			return
		}
	}
	g.reject(w, r)
}

func bearerFromHeader(header string) ([]byte, bool) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return nil, false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, false
	}
	return []byte(token), true
}

func (g *bearerGuard) reject(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="bridge-a2a"`)
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		// The id is null because the request was rejected before JSON-RPC
		// parsing; this keeps the response a valid JSON-RPC envelope.
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32001,"message":"unauthorized"}}`))
		return
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

func tokenAuthorized(header string, tokens [][]byte) bool {
	presented, ok := bearerFromHeader(header)
	if !ok {
		return false
	}
	for _, token := range tokens {
		if subtle.ConstantTimeCompare(presented, token) == 1 {
			return true
		}
	}
	return false
}

func unaryBearerInterceptor(tokens [][]byte) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		values := md.Get("authorization")
		if len(values) == 0 || !tokenAuthorized(values[0], tokens) {
			return nil, status.Error(codes.Unauthenticated, "bearer token required")
		}
		return handler(ctx, req)
	}
}

func streamBearerInterceptor(tokens [][]byte) grpc.StreamServerInterceptor {
	return func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		md, _ := metadata.FromIncomingContext(stream.Context())
		values := md.Get("authorization")
		if len(values) == 0 || !tokenAuthorized(values[0], tokens) {
			return status.Error(codes.Unauthenticated, "bearer token required")
		}
		return handler(srv, stream)
	}
}

func resolveBearerTokens(inline, filePath string) ([][]byte, error) {
	var values []string
	if filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("a2a-server: read -bearer-token-file: %w", err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				values = append(values, line)
			}
		}
		if inline != "" {
			return nil, errors.New("a2a-server: set only one of -bearer-token or -bearer-token-file")
		}
	} else if inline != "" {
		values = append(values, inline)
	}
	if len(values) == 0 {
		return nil, errors.New("a2a-server: no bearer token found")
	}
	tokens := make([][]byte, 0, len(values))
	for _, v := range values {
		tokens = append(tokens, []byte(v))
	}
	return tokens, nil
}
