package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 写一份基础 spec 备份到临时 HOME 下的约定路径。
func writeBaseSpec(t *testing.T, registryID string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "state", "bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sp := Spec{
		RegistryID: registryID, Name: "PI Remote", Version: "0.1.0",
		DistributionKind: "binary", Source: "registry",
		Spec: SpecBody{Binary: map[string]BinaryTarget{
			"linux-x86_64": {Archive: "http://x/acp-remote.tar.gz", Cmd: "./acp-remote",
				Args: []string{"-backend", "colab"}, SHA256: "abc",
				Env: map[string]string{"GOMEMLIMIT": "1GiB"}},
		}},
	}
	raw, _ := json.MarshalIndent(sp, "", " ")
	if err := os.WriteFile(SpecStatePath(registryID), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// 变体生成：env 块追加 pin 键、registryId 唯一、注册成功且有状态文件。
func TestEnsurePinVariant(t *testing.T) {
	writeBaseSpec(t, "pi-remote")
	t.Setenv("BRIDGE_PIN_VARIANT_DIR", t.TempDir())
	reg := newFakeRegistrar()
	v, err := EnsurePinVariant(context.Background(), reg, "pi-remote", "colab-d:lease-d:5", "strict", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(v.RegistryID, "pin-") || v.RegistryID == "pi-remote" {
		t.Fatalf("变体 id 应为临时 pin- 前缀: %s", v.RegistryID)
	}
	sp := reg.saved[v.RegistryID]
	env := sp.Spec.Binary["linux-x86_64"].Env
	if env[PinEnvLease] != "colab-d:lease-d:5" || env[PinEnvMode] != "strict" {
		t.Fatalf("变体 env 应带 pin 键: %+v", env)
	}
	if env["GOMEMLIMIT"] != "1GiB" {
		t.Fatal("基础 env 应保留")
	}
	if _, err := os.Stat(v.RecordPath); err != nil {
		t.Fatalf("状态文件应存在: %v", err)
	}
	// 并发安全：多次 Ensure 生成不同 id。
	v2, err := EnsurePinVariant(context.Background(), reg, "pi-remote", "colab-d:lease-d:5", "strict", 5)
	if err != nil || v2.RegistryID == v.RegistryID {
		t.Fatalf("并发/重复 Ensure 应产生不同 registryId: %s vs %s err=%v", v.RegistryID, v2.RegistryID, err)
	}
}

// 回收：正常回收删注册+删状态文件；删除失败时兜底标 stale，由 Sweep 清掉。
func TestRecycleAndSweepPinVariant(t *testing.T) {
	writeBaseSpec(t, "pi-remote")
	dir := t.TempDir()
	t.Setenv("BRIDGE_PIN_VARIANT_DIR", dir)
	reg := newFakeRegistrar()
	v, err := EnsurePinVariant(context.Background(), reg, "pi-remote", "colab-d:lease-d:5", "prefer", 5)
	if err != nil {
		t.Fatal(err)
	}
	// 正常回收。
	if err := RecyclePinVariant(context.Background(), reg, v); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.saved[v.RegistryID]; ok {
		t.Fatal("回收后注册应删除")
	}
	if _, err := os.Stat(v.RecordPath); !os.IsNotExist(err) {
		t.Fatal("回收后状态文件应删除")
	}
	// 回收失败兜底：failDel 时 Recycle 返回错误，但状态文件标 stale，Sweep 兜底。
	reg.failOn = "delete"
	v2, err := EnsurePinVariant(context.Background(), reg, "pi-remote", "colab-e:lease-e:2", "probe", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := RecyclePinVariant(context.Background(), reg, v2); err == nil {
		t.Fatal("删除失败时 Recycle 应返回错误")
	}
	// 把年龄改老，让 Sweep 立刻清掉。
	raw, _ := os.ReadFile(v2.RecordPath)
	var rec pinVariantRecord
	_ = json.Unmarshal(raw, &rec)
	rec.CreatedAt = time.Now().Add(-3 * time.Hour)
	recBytes, _ := json.MarshalIndent(rec, "", " ")
	_ = os.WriteFile(v2.RecordPath, recBytes, 0o600)
	reg.failOn = ""
	recycled, err := SweepStale(context.Background(), reg, PinVariantMaxAge)
	if err != nil {
		t.Fatal(err)
	}
	if len(recycled) != 1 || recycled[0] != v2.RegistryID {
		t.Fatalf("Sweep 应兜底回收 stale 变体: %v", recycled)
	}
	if _, err := os.Stat(v2.RecordPath); !os.IsNotExist(err) {
		t.Fatal("Sweep 后状态文件应删除")
	}
}
