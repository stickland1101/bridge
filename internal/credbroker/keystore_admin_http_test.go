package credbroker

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FAIL_TO_PASS: dash must be able to list keystore metadata through the
// broker's 0600 admin socket without holding master.key. The endpoint must not
// exist on the data plane.
func TestKeystoreAdminListEndpointExists(t *testing.T) {
	f := newKeyFixture(t)
	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, f.ks.audit, nil)
	srv.SetKeyStore(f.ks)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/keystore/list", nil)
	srv.AdminHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET /v1/keystore/list status=%d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK      bool       `json:"ok"`
		Entries []KeyEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK {
		t.Fatalf("admin list response bad: %s err=%v", rec.Body.String(), err)
	}
	// Same route must not be mounted on the data plane.
	drec := httptest.NewRecorder()
	dreq := httptest.NewRequest(http.MethodGet, "/v1/keystore/list", nil)
	srv.DataHandler().ServeHTTP(drec, dreq)
	if drec.Code == http.StatusOK {
		t.Fatalf("data plane exposed /v1/keystore/list status=%d", drec.Code)
	}
}

func TestKeystoreAdminRoutesNoResolveEndpoint(t *testing.T) {
	f := newKeyFixture(t)
	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, f.ks.audit, nil)
	srv.SetKeyStore(f.ks)
	admin := srv.AdminHandler()
	data := srv.DataHandler()
	secret := "ghs_adminhttpfake_0123456789abcdef"

	post := func(h http.Handler, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := post(admin, "/v1/keystore/put", `{"actor":"admin","name":"git/http","kind":"git","username":"x-access-token","upstream":"https://github.com","ops":["fetch"],"repos":["acme/demo"],"refs":["refs/heads/fix/*"],"secret":"`+secret+`"}`)
	if rec.Code != http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte(secret)) {
		t.Fatalf("admin put status=%d body=%s", rec.Code, rec.Body.String())
	}
	crec := httptest.NewRecorder()
	admin.ServeHTTP(crec, httptest.NewRequest(http.MethodGet, "/v1/keystore/list", nil))
	if crec.Code != http.StatusOK || bytes.Contains(crec.Body.Bytes(), []byte(secret)) {
		t.Fatalf("admin list status=%d body=%s", crec.Code, crec.Body.String())
	}
	if err := f.ks.Verify("git/http"); err != nil {
		t.Fatalf("verify stored entry: %v", err)
	}
	// No decrypt/resolve route on either plane.
	for _, path := range []string{"/v1/keystore/resolve", "/v1/keystore/decrypt", "/v1/keystore/get"} {
		for _, h := range []http.Handler{admin, data} {
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
			if rr.Code == http.StatusOK {
				t.Fatalf("%s exposed on handler status=200", path)
			}
		}
	}
	// Data plane exports none of the keystore mutation routes either.
	for _, path := range []string{"/v1/keystore/list", "/v1/keystore/put", "/v1/keystore/rotate", "/v1/keystore/delete"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		data.ServeHTTP(rr, req)
		if rr.Code == http.StatusOK {
			t.Fatalf("data plane exposed %s", path)
		}
	}
	// Rotate + delete via admin.
	rec = post(admin, "/v1/keystore/rotate", `{"actor":"admin","name":"git/http","secret":"ghs_adminhttpfake2_0123456789ab"}`)
	if rec.Code != http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte("ghs_adminhttpfake2_0123456789ab")) {
		t.Fatalf("admin rotate status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = post(admin, "/v1/keystore/delete", `{"actor":"admin","name":"git/http"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin delete status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := f.ks.ResolveEntrySecret("git/http"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("resolve deleted err=%v", err)
	}
}
