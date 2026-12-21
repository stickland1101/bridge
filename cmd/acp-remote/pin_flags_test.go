package main

import (
	"testing"
)

// env/flag 填充优先级：flag 显式给出时覆盖 env；未给 flag 时用 env；非法值报错。
func TestResolvePinOptionsFlagOverEnv(t *testing.T) {
	t.Setenv("BRIDGE_PIN_LEASE", "colab-a:lease-a:1")
	t.Setenv("BRIDGE_PIN_MODE", "prefer")
	t.Setenv("BRIDGE_PIN_AFFINITY", "3.5")

	// 只给 env：env 生效。
	f := &acpFlags{pinLease: "colab-a:lease-a:1", pinMode: "prefer", pinAffinity: "3.5"}
	lease, mode, aff, err := resolvePinOptions(f)
	if err != nil || lease.Backend != "colab-a" || mode != "prefer" || aff != 3.5 {
		t.Fatalf("env 路径: lease=%+v mode=%s aff=%v err=%v", lease, mode, aff, err)
	}

	// flag 优先：同名字段 flag 值覆盖 env。
	f = &acpFlags{pinLease: "colab-d:lease-d:7", pinMode: "strict", pinAffinity: ""}
	lease, mode, aff, err = resolvePinOptions(f)
	if err != nil || lease.Backend != "colab-d" || lease.Generation != 7 || mode != "strict" || aff != 0 {
		t.Fatalf("flag 优先路径: lease=%+v mode=%s aff=%v err=%v", lease, mode, aff, err)
	}

	// 非法 pin（代次缺失）必须报错，不静默忽略。
	f = &acpFlags{pinLease: "colab-d:lease-d", pinMode: "strict"}
	if _, _, _, err = resolvePinOptions(f); err == nil {
		t.Fatal("缺代次应报错")
	}
	// 非法 mode 报错。
	f = &acpFlags{pinLease: "colab-d:lease-d:7", pinMode: "force"}
	if _, _, _, err = resolvePinOptions(f); err == nil {
		t.Fatal("非法 mode 应报错")
	}
	// 空 pin：合法，表示不 pin。
	f = &acpFlags{}
	lease, mode, _, err = resolvePinOptions(f)
	if err != nil || lease.Valid() || mode != "" {
		t.Fatalf("空 pin 应合法返回: %+v %q %v", lease, mode, err)
	}
}

// parseAcpFlags 层面验证：-pin-lease/-pin-mode flag 可解析，且缺省值取自 env。
func TestParseAcpFlagsPinFromEnvDefault(t *testing.T) {
	t.Setenv("BRIDGE_PIN_LEASE", "colab-e:lease-e:3")
	t.Setenv("BRIDGE_PIN_MODE", "strict")
	f, err := parseAcpFlags([]string{"-adapter", "/work/pi-acpinator"})
	if err != nil {
		t.Fatal(err)
	}
	if f.pinLease != "colab-e:lease-e:3" || f.pinMode != "strict" {
		t.Fatalf("flag 缺省应取 env: lease=%q mode=%q", f.pinLease, f.pinMode)
	}
	// 显式 flag 覆盖 env。
	f, err = parseAcpFlags([]string{"-adapter", "/work/pi-acpinator",
		"-pin-lease", "colab-f:lease-f:9", "-pin-mode", "prefer"})
	if err != nil {
		t.Fatal(err)
	}
	if f.pinLease != "colab-f:lease-f:9" || f.pinMode != "prefer" {
		t.Fatalf("显式 flag 应覆盖 env: lease=%q mode=%q", f.pinLease, f.pinMode)
	}
}
