package server

import (
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/agentenv"
)

func TestBuildEnvExtraOverridesBase(t *testing.T) {
	env := buildEnv(map[string]string{
		"PATH": "/custom/bin:/usr/bin",
		"FOO":  "bar",
	})
	joined := strings.Join(env, "\n")
	// PATH 应被 extra 覆盖：只保留自定义值，不再有默认的最小 PATH。
	if !strings.Contains(joined, "PATH=/custom/bin:/usr/bin") {
		t.Fatalf("extra PATH 未生效: %s", joined)
	}
	if strings.Contains(joined, "PATH=/usr/local/bin:/usr/bin:/bin:") {
		t.Fatalf("base PATH 未被覆盖: %s", joined)
	}
	if !strings.Contains(joined, "FOO=bar") {
		t.Fatalf("extra 变量缺失: %s", joined)
	}
	// base 的其他项仍应保留。
	if !strings.Contains(joined, "HOME=/tmp") {
		t.Fatalf("base HOME 丢失: %s", joined)
	}
}

func TestBuildEnvEmptyExtra(t *testing.T) {
	env := buildEnv(nil)
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "PATH=/usr/local/bin:/usr/bin:/bin") {
		t.Fatalf("默认 PATH 丢失: %s", joined)
	}
}

// Node 系 agent 必须拿到系统 CA；显式配置不得被覆盖。
func TestBuildEnvInjectsSystemCA(t *testing.T) {
	ca := agentenv.LocalCABundle()
	if ca == "" {
		t.Skip("no system CA bundle on this host")
	}
	joined := strings.Join(buildEnvHome("/tmp", nil), "\n")
	if !strings.Contains(joined, "NODE_EXTRA_CA_CERTS="+ca) {
		t.Fatalf("NODE_EXTRA_CA_CERTS 未注入: %s", joined)
	}
	if !strings.Contains(joined, "SSL_CERT_FILE="+ca) {
		t.Fatalf("SSL_CERT_FILE 未注入: %s", joined)
	}
	custom := strings.Join(buildEnvHome("/tmp", map[string]string{
		"NODE_EXTRA_CA_CERTS": "/custom/ca.pem",
		"SSL_CERT_FILE":       "/custom/ca.pem",
	}), "\n")
	if strings.Contains(custom, "NODE_EXTRA_CA_CERTS="+ca) {
		t.Fatalf("显式 NODE_EXTRA_CA_CERTS 被系统 CA 覆盖: %s", custom)
	}
	if !strings.Contains(custom, "NODE_EXTRA_CA_CERTS=/custom/ca.pem") {
		t.Fatalf("显式 NODE_EXTRA_CA_CERTS 丢失: %s", custom)
	}
}

// pi 的配置目录跟随子进程 HOME，并与 health 上报的值一致；-child-home
// 改到 /work/.home 时，shim 必须把 auth/models 推到同一处
// （2026-11-22 的 auth_required 事故）。
func TestBuildEnvHomePinsPiConfigDir(t *testing.T) {
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	joined := strings.Join(buildEnvHome("/work/.home", nil), "\n")
	if !strings.Contains(joined, "HOME=/work/.home") {
		t.Fatalf("HOME 未生效: %s", joined)
	}
	if !strings.Contains(joined, "PI_CODING_AGENT_DIR=/work/.home/.pi/agent") {
		t.Fatalf("pi 配置目录未跟随 child-home: %s", joined)
	}
	if !strings.Contains(joined, "PI_CODING_AGENT_SESSION_DIR=/work/.home/.pi/agent/sessions") {
		t.Fatalf("pi sessions 目录未跟随 child-home: %s", joined)
	}
}

func TestBuildEnvPiDirOverride(t *testing.T) {
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "/data/pi/agent")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	joined := strings.Join(buildEnvHome("/work/.home", nil), "\n")
	if !strings.Contains(joined, "PI_CODING_AGENT_DIR=/data/pi/agent") {
		t.Fatalf("BRIDGE_REMOTE_AGENT_DIR 未生效: %s", joined)
	}
	if !strings.Contains(joined, "PI_CODING_AGENT_SESSION_DIR=/data/pi/agent/sessions") {
		t.Fatalf("sessions 目录未跟随覆盖值: %s", joined)
	}
}

func TestBuildEnvExtraOverridesPiDir(t *testing.T) {
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	joined := strings.Join(buildEnvHome("/tmp", map[string]string{"PI_CODING_AGENT_DIR": "/custom/pi"}), "\n")
	if !strings.Contains(joined, "PI_CODING_AGENT_DIR=/custom/pi") {
		t.Fatalf("extra 未覆盖 pi 配置目录: %s", joined)
	}
	if !strings.Contains(joined, "PI_CODING_AGENT_SESSION_DIR=/custom/pi/sessions") {
		t.Fatalf("sessions 目录未跟随 extra: %s", joined)
	}
	if strings.Contains(joined, "PI_CODING_AGENT_DIR=/tmp/.pi/agent") {
		t.Fatalf("默认值不应与覆盖值同时存在: %s", joined)
	}
}
