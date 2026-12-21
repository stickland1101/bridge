package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// writePolicy 在 dir/executors/<name>.json 写一份最小策略文件。
func writePolicy(t *testing.T, dir, name string, port int) {
	t.Helper()
	d := filepath.Join(dir, "executors")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "{\n \"name\": \"" + name + "\",\n \"listen\": { \"backend\": " +
		strconv.Itoa(port) + ", \"relay\": 18881 }\n}\n"
	if err := os.WriteFile(filepath.Join(d, name+".json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLeaseDirectURLDedicatedPort(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backends.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, dir, "colab-d", 19005)
	writePolicy(t, dir, "colab-b", 19003)
	got, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), "colab-d")
	if !ok || got != "http://127.0.0.1:19005" {
		t.Fatalf("leaseDirectURL(colab-d) = %q, %v，想得到 %q, true", got, ok, "http://127.0.0.1:19005")
	}
	got, ok = leaseDirectURL(filepath.Join(dir, "backends.json"), "colab-b")
	if !ok || got != "http://127.0.0.1:19003" {
		t.Fatalf("leaseDirectURL(colab-b) = %q, %v，想得到 %q, true", got, ok, "http://127.0.0.1:19003")
	}
}

func TestLeaseDirectURLMissingPolicy(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backends.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, dir, "colab-d", 19005)
	if _, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), "colab-x"); ok {
		t.Fatal("不存在的租约策略应返回 false（退回代理行为）")
	}
}

func TestLeaseDirectURLSharedPortRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backends.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 19002 由 colab 与 colab-a 共用：直连无法保证亲和性，必须拒绝。
	writePolicy(t, dir, "colab", 19002)
	writePolicy(t, dir, "colab-a", 19002)
	writePolicy(t, dir, "colab-d", 19005)
	if _, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), "colab-a"); ok {
		t.Fatal("共用端口的租约应返回 false（退回代理行为）")
	}
	if _, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), "colab"); ok {
		t.Fatal("共用端口的通用后端应返回 false")
	}
	// 独占端口不受影响。
	if got, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), "colab-d"); !ok || got != "http://127.0.0.1:19005" {
		t.Fatalf("leaseDirectURL(colab-d) = %q, %v，想得到直连地址", got, ok)
	}
}

func TestLeaseDirectURLInvalidInput(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backends.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, dir, "colab-d", 19005)
	for _, bad := range []string{"", "colab d", "../colab-d", "colab-d/x", "colab-d.json", ".", ".."} {
		if _, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), bad); ok {
			t.Fatalf("非法租约名 %q 应返回 false", bad)
		}
	}
	// 非法端口与非法 JSON 同样拒绝。
	d := filepath.Join(dir, "executors")
	if err := os.WriteFile(filepath.Join(d, "bad-port.json"), []byte("{\"listen\": {\"backend\": 70000}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), "bad-port"); ok {
		t.Fatal("非法端口应返回 false")
	}
	if err := os.WriteFile(filepath.Join(d, "bad-json.json"), []byte("{不是 json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := leaseDirectURL(filepath.Join(dir, "backends.json"), "bad-json"); ok {
		t.Fatal("非法 JSON 应返回 false")
	}
}

func TestLeaseDirectURLMissingExecutorsDir(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "backends.json")
	if err := os.WriteFile(cfg, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 没有 executors/ 目录：退回代理行为，不报错。
	if _, ok := leaseDirectURL(cfg, "colab-d"); ok {
		t.Fatal("无策略目录时应返回 false")
	}
}
