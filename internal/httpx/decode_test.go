package httpx

import (
	"errors"
	"strings"
	"testing"
)

func TestDecodeBounded(t *testing.T) {
	var v struct {
		Name string `json:"name"`
		N    int    `json:"n"`
	}
	if err := DecodeBounded(strings.NewReader(`{"name":"a","n":2}`), 64, &v); err != nil || v.Name != "a" || v.N != 2 {
		t.Fatalf("valid: err=%v v=%+v", err, v)
	}
	// exactly max bytes succeeds
	body := `{"name":"ab","n":1}`
	if err := DecodeBounded(strings.NewReader(body), int64(len(body)), &v); err != nil {
		t.Fatalf("exact max: %v", err)
	}
	// max-1 fails with ErrTooLarge
	if err := DecodeBounded(strings.NewReader(body), int64(len(body)-1), &v); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over max: err=%v want ErrTooLarge", err)
	}
	if err := DecodeBounded(strings.NewReader(`{bad`), 64, &v); err == nil || errors.Is(err, ErrTooLarge) {
		t.Fatalf("invalid json: err=%v", err)
	}
	if err := DecodeBounded(strings.NewReader(``), 64, &v); err == nil {
		t.Fatal("empty: want error")
	}
	if err := DecodeBounded(strings.NewReader(`{"name":"a"} trailing`), 64, &v); err == nil {
		t.Fatal("trailing data: want error")
	}
	if err := DecodeBounded(strings.NewReader(`{"name":"a"}`), 0, &v); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("zero max: err=%v want ErrTooLarge", err)
	}
}
