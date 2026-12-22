package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTempKeyPoolWriterReaderAndDelete(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 18, 55, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(ctx, Options{Path: path, NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	in := TempKeyPoolEntry{
		Name: "k1", Entry: "ai/k1", Provider: "temp-key-k1",
		BaseURL: "http://127.0.0.1:1234/v1", Model: "m1",
		CredRef: "cred://ai/k1", ProbeChatHTTP: 200, ProbeToolHTTP: 200,
		ProbeRequests: 2,
	}
	got, err := st.UpsertTempKeyPool(ctx, in)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got.CreatedAtMS == 0 || got.UpdatedAtMS != now.UnixMilli() || got.API == "" {
		t.Fatalf("upsert result = %+v", got)
	}
	read, err := st.GetTempKeyPool(ctx, "k1")
	if err != nil || read.Entry != "ai/k1" || read.CredRef != "cred://ai/k1" ||
		read.ProbeChatHTTP != 200 || read.ProbeToolHTTP != 200 {
		t.Fatalf("get = %+v err=%v", read, err)
	}
	list, err := st.ListTempKeyPool(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "k1" {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	now = now.Add(time.Minute)
	if _, err := st.UpsertTempKeyPool(ctx, in); err != nil {
		t.Fatalf("upsert update: %v", err)
	}
	read, _ = st.GetTempKeyPool(ctx, "k1")
	if read.CreatedAtMS != now.Add(-time.Minute).UnixMilli() || read.UpdatedAtMS != now.UnixMilli() {
		t.Fatalf("timestamps after update = %+v", read)
	}
	ok, err := st.DeleteTempKeyPool(ctx, "k1")
	if err != nil || !ok {
		t.Fatalf("delete ok=%v err=%v", ok, err)
	}
	if _, err := st.GetTempKeyPool(ctx, "k1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete err=%v, want ErrNotFound", err)
	}
	ok, err = st.DeleteTempKeyPool(ctx, "k1")
	if err != nil || ok {
		t.Fatalf("second delete ok=%v err=%v", ok, err)
	}
}

func TestTempKeyPoolRejectsUnsafeEntry(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "b.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, err = st.UpsertTempKeyPool(ctx, TempKeyPoolEntry{
		Name: "x", Entry: "git/x", Provider: "temp-key-x",
		BaseURL: "http://x", Model: "m", CredRef: "cred://ai/x",
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err=%v, want ErrInvalid", err)
	}
}
