package credbroker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Stage6 admin-plane handlers. They exist only when Server.EnableLeaseBootstrap
// was called (config.lease_bootstrap); registering them is the opt-in, so a
// broker that was not explicitly enabled simply has no /v1/lease/* routes.
//
// Every handler is equally happy with the JSON request the CLI sends and with a
// hand-written one; the shapes live in leasebootstrap_client.go so the two
// sides cannot drift.

func (s *Server) handleLeaseBootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req leaseBootstrapRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	spec := LeaseSpec{
		Trace: req.Trace, Session: req.Session, Lane: req.Lane, Backend: req.Backend,
		Lease: req.Lease, Repo: req.Repo, Kind: req.Kind,
		TTL:           time.Duration(req.TTLSec) * time.Second,
		MaxTTL:        time.Duration(req.MaxTTLSec) * time.Second,
		RenewInterval: time.Duration(req.RenewIntervalSec) * time.Second,
		MaxRenews:     req.MaxRenews,
		Grants:        req.Grants,
	}
	token, cap, err := s.Lease.Bootstrap(spec)
	if err != nil {
		s.writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, leaseBootstrapResponse{
		Token: token, ID: cap.ID, ExpiresAt: cap.ExpiresAt, MaxExpiresAt: cap.MaxExpiresAt,
		capabilityBinding: cap.binding(),
		RenewIntervalSec:  cap.RenewIntervalS, MaxRenews: cap.MaxRenews,
	})
}

func (s *Server) handleLeaseRenew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req leaseRenewRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	cap, err := s.Lease.RenewWithEpoch(req.Token, req.Lease, req.Lane, req.WatchEpoch, time.Duration(req.TTLSec)*time.Second)
	if err != nil {
		s.writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, leaseRenewResponse{
		ID: cap.ID, ExpiresAt: cap.ExpiresAt, MaxExpiresAt: cap.MaxExpiresAt,
		RenewCount: cap.RenewCount, MaxRenews: cap.MaxRenews,
	})
}

func (s *Server) handleLeaseWatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req leaseWatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	ttl := time.Duration(req.TTLSec) * time.Second
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "claim":
		epoch, expires, err := s.Lease.ClaimWatcher(req.Token, req.Lease, req.Lane, req.Owner, ttl)
		if err != nil {
			s.writeLeaseError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, leaseWatchResponse{Epoch: epoch, ExpiresAt: expires})
	case "refresh":
		epoch, expires, err := s.Lease.RefreshWatcher(req.Token, req.Lease, req.Lane, req.Owner, req.Epoch, ttl)
		if err != nil {
			s.writeLeaseError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, leaseWatchResponse{Epoch: epoch, ExpiresAt: expires})
	case "release":
		if err := s.Lease.ReleaseWatcher(req.Token, req.Lease, req.Lane, req.Owner, req.Epoch); err != nil {
			s.writeLeaseError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, leaseWatchResponse{Released: true})
	default:
		s.writeLeaseError(w, &Denial{Code: CodeBadRequest, Hint: "unknown watcher action"})
	}
}

func (s *Server) handleLeaseEnd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req leaseEndRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Lease == "" {
		writeDenial(w, http.StatusBadRequest, &Denial{Code: CodeBadRequest, Hint: "lease required"})
		return
	}
	n, err := s.Lease.End(req.Lease, req.Lane, req.Reason)
	if err != nil {
		s.writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, leaseEndResponse{Revoked: n})
}

// handleLeaseDerive is the Stage7 wiring point: the dispatch/bootstrap path
// asks for the capability of one more lane of an existing lease instead of
// minting an unrelated per-dispatch token. It is only registered when the lease
// plane is enabled, and it answers with shared=true when the lane is the
// lease's own.
func (s *Server) handleLeaseDerive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req leaseDeriveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Token == "" {
		writeDenial(w, http.StatusBadRequest, &Denial{Code: CodeBadRequest, Hint: "parent lease token required"})
		return
	}
	token, cap, shared, err := s.Lease.Derive(req.Token, DeriveSpec{
		Trace: req.Trace, Session: req.Session, Lane: req.Lane,
		Lease: req.Lease, Backend: req.Backend, Kind: req.Kind,
		TTL: time.Duration(req.TTLSec) * time.Second, Repo: req.Repo, Grants: req.Grants,
	})
	if err != nil {
		s.writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, leaseDeriveResponse{
		Token: token, ID: cap.ID, ExpiresAt: cap.ExpiresAt, MaxExpiresAt: cap.MaxExpiresAt,
		capabilityBinding: cap.binding(), RenewIntervalSec: cap.RenewIntervalS,
		MaxRenews: cap.MaxRenews, DerivedFrom: cap.DerivedFrom, Shared: shared,
	})
}

// writeLeaseError maps an issuer error to a status + JSON body. Denials carry
// their code; validation errors are 400 with the message (it names the failing
// field, never a secret).
func (s *Server) writeLeaseError(w http.ResponseWriter, err error) {
	var d *Denial
	if errors.As(err, &d) {
		writeDenial(w, statusFor(d.Code), d)
		return
	}
	if errors.Is(err, ErrNotFound) {
		writeDenial(w, http.StatusUnauthorized, &Denial{Code: CodeTokenInvalid, Hint: "capability is unknown"})
		return
	}
	writeDenial(w, http.StatusBadRequest, &Denial{Code: CodeBadRequest, Hint: fmt.Sprintf("%v", err)})
}
