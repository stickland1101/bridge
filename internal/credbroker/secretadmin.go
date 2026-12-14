package credbroker

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// secretAdminRequest is the admin-socket import/update body. The private_key
// field is read once, never echoed, and never written to a log. The size cap
// keeps a runaway browser paste from buffering unbounded memory.
type secretAdminRequest struct {
	Actor          string `json:"actor,omitempty"`
	Replace        bool   `json:"replace,omitempty"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	Upstream       string `json:"upstream,omitempty"`
	AppID          int64  `json:"app_id,omitempty"`
	InstallationID int64  `json:"installation_id,omitempty"`
	PrivateKey     string `json:"private_key,omitempty"`
	Username       string `json:"username,omitempty"`
	Token          string `json:"token,omitempty"`
}

type secretAdminResponse struct {
	OK      bool         `json:"ok"`
	Entry   *SecretInfo  `json:"entry,omitempty"`
	Entries []SecretInfo `json:"entries,omitempty"`
	Error   string       `json:"error,omitempty"`
}

const maxSecretAdminBody = 1 << 20

func (s *Server) handleSecretList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		secretAdminError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeSecretJSON(w, http.StatusOK, secretAdminResponse{OK: true, Entries: s.Secrets.List()})
}

func (s *Server) handleSecretPut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		secretAdminError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSecretAdminBody)
	defer r.Body.Close()
	var req secretAdminRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		// Do not echo decoder details: they can contain a slice of the body.
		secretAdminError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := ensureEOF(dec); err != nil {
		secretAdminError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	replace := req.Replace || strings.HasSuffix(r.URL.Path, "/update")
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "dash"
	}
	in := SecretInput{
		Name: req.Name, Type: req.Type, Upstream: req.Upstream,
		AppID: req.AppID, InstallationID: req.InstallationID,
		PrivateKeyPEM: req.PrivateKey, Username: req.Username, Token: req.Token,
	}
	info, err := s.Secrets.Put(actor, in, replace)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, ErrSecretExists) || errors.Is(err, ErrSecretNotFound) {
			code = http.StatusConflict
		}
		secretAdminError(w, code, publicSecretError(err))
		return
	}
	writeSecretJSON(w, http.StatusOK, secretAdminResponse{OK: true, Entry: info})
}

func (s *Server) handleSecretDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		secretAdminError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	defer r.Body.Close()
	var req secretAdminRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		secretAdminError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := ensureEOF(dec); err != nil {
		secretAdminError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "dash"
	}
	if err := s.Secrets.Delete(actor, req.Name); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, ErrSecretNotFound) {
			code = http.StatusNotFound
		}
		secretAdminError(w, code, publicSecretError(err))
		return
	}
	writeSecretJSON(w, http.StatusOK, secretAdminResponse{OK: true})
}

// publicSecretError maps store errors to stable strings that never contain a
// payload, a path or a driver diagnostic.
func publicSecretError(err error) string {
	switch {
	case errors.Is(err, ErrSecretExists):
		return "entry already exists; use update"
	case errors.Is(err, ErrSecretNotFound):
		return "entry not found"
	default:
		msg := err.Error()
		switch {
		case strings.Contains(msg, "invalid") || strings.Contains(msg, "required"),
			strings.Contains(msg, "must be"), strings.Contains(msg, "unsupported"):
			return msg
		default:
			return "secret operation failed"
		}
	}
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return errors.New("extra json value")
	}
	return err
}

func secretAdminError(w http.ResponseWriter, code int, msg string) {
	writeSecretJSON(w, code, secretAdminResponse{Error: msg})
}

func writeSecretJSON(w http.ResponseWriter, code int, v secretAdminResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
