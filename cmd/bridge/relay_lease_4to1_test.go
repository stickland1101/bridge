package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/tunnel"
)

const relay4to1Token = "0123456789abcdefghijklmnopqrstuv"

// writeNamedLeaseDoc 写一份指定文件名的租约文件，便于复刻生产文件布局。
// 租约放策略目录的子目录：executor.LoadDir 会把策略目录里的每个 *.json
// 都当策略解析，租约文档混进去会被判成“缺少 token_file”的坏策略。
func writeNamedLeaseDoc(t *testing.T, dir, name, doc string) string {
	t.Helper()
	leaseDir := filepath.Join(dir, "leases")
	if err := os.MkdirAll(leaseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(leaseDir, name)
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// leasedGroupFixture 用生产接线 newRelayGroup 起一组 leased 后端。
// relay 端口 0 让系统分配，避免测试间抢占固定端口。
func leasedGroupFixture(t *testing.T, pols []executor.Policy) (*relayGroup, string) {
	t.Helper()
	t.Setenv("BRIDGE_RELAY_LEASE_GRACE", "0")
	// 用策略真实所在目录：relay 组按注册名从目录里的策略取各自 token；
	// 随便给个空目录会让所有注册都验签失败。
	dir := t.TempDir()
	if len(pols) > 0 && pols[0].TokenFile != "" {
		dir = filepath.Dir(pols[0].TokenFile)
	}
	g, err := newRelayGroup(pols, dir, 0, 0, relayctl.NewControl())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.close)
	reg := httptest.NewServer(g.rs.Handler())
	t.Cleanup(reg.Close)
	return g, "ws" + filepath.ToSlash(reg.URL)[4:] + relay.RegisterPath
}

// write4to1Token 写一份 group 内所有策略共用的 HMAC 密钥。
func write4to1Token(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "group.token")
	if err := os.WriteFile(p, []byte(relay4to1Token), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// write4to1Policy 写一份真实 executor.Policy 形状的策略并 Load；
// 端口在 Load 后归零，让 newRelayGroup 绑系统分配的端口。
func write4to1Policy(t *testing.T, dir, tokenFile, name, kind, leaseFile string) executor.Policy {
	t.Helper()
	raw, err := json.Marshal(executor.Policy{
		Version: 1, Name: name, Kind: kind, TokenFile: tokenFile, LeaseFile: leaseFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name+".json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := executor.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	pol.Listen.Relay, pol.Listen.Backend = 0, 0
	return pol
}

// register4to1 返回注册错误与 relay 记下的拒绝原因（成功时原因为空）。
func register4to1(t *testing.T, g *relayGroup, regURL, name, lease string) (error, string) {
	t.Helper()
	m, err := relay.DialWithLease(context.Background(), regURL, name, relay4to1Token, lease,
		fastPingOptions())
	if err == nil {
		m.Close()
		return nil, ""
	}
	reason := ""
	if r, ok := g.rs.LastReject(); ok {
		reason = r.Reason
	}
	return err, reason
}

// fastPingOptions 缩短心跳让注册/断开测试跑得快；pong 超时放宽避免 CI 抖动误杀。
func fastPingOptions() tunnel.Options {
	return tunnel.Options{PingInterval: 50 * time.Millisecond, PongTimeout: 2 * time.Second}
}

// 4:1 前提 FAIL：生产形状下隧道名 kaggle-probe 与租约槽位名
// kaggle-balsercamps 不同；同名的 lease ID 活跃且未过期，必须允许注册。
// 旧语义要求 Backend==name，会把这条注册判为「无活跃租约」。
func TestRelayGroupLease4to1AcceptsSlotBackend(t *testing.T) {
	dir := t.TempDir()
	leasePath := writeNamedLeaseDoc(t, dir, "kaggle-lease.json", fmt.Sprintf(
		`{"version":1,"updated":%d,"leases":[`+
			`{"backend":"kaggle-balsercamps","id":"K1","status":"active","expires_at":%d}]}`,
		time.Now().Unix(), time.Now().Add(time.Hour).Unix()))
	tokenFile := write4to1Token(t, dir)
	pol := write4to1Policy(t, dir, tokenFile, "kaggle-probe", "kaggle", leasePath)
	g, regURL := leasedGroupFixture(t, []executor.Policy{pol})

	if err, reason := register4to1(t, g, regURL, "kaggle-probe", "K1"); err != nil {
		t.Fatalf("4:1 活跃租约应放行，实际拒绝 reason=%q: %v", reason, err)
	}
}

// 覆盖矩阵：错误 ID / 过期 / 跨文件 ID / 空 lease 全部拒绝，
// 同组内 MS 1:1 正例不受 Kaggle 4:1 影响。
func TestRelayGroupLeaseValidationMatrix(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	kg := fmt.Sprintf(`{"version":1,"leases":[{"backend":"kaggle-balsercamps","id":"K1","status":"active","expires_at":%d}]}`, future)
	ms := fmt.Sprintf(`{"version":1,"leases":[{"backend":"modelscope-cn-stickland","id":"M1","status":"active","expires_at":%d}]}`, future)
	// 魔搭 serve 在平台 deploying 窗口启动：控制器已签发租约但 tick 尚未观测到
	// platform=running，status 仍为 starting；注册仍需 HMAC token + 精确 ID。
	msStarting := fmt.Sprintf(`{"version":1,"leases":[{"backend":"modelscope-cn-stickland","id":"stickland/bridge-ms-stickland#g12","status":"starting","expires_at":%d}]}`, future)
	expired := fmt.Sprintf(`{"version":1,"leases":[{"backend":"kaggle-balsercamps","id":"K1","status":"active","expires_at":%d}]}`, 1)

	cases := []struct {
		name, registerAs, lease, kgDoc, msDoc, wantReason string
		wantOK                                            bool
	}{
		{name: "4to1-正例", registerAs: "kaggle-probe", lease: "K1", kgDoc: kg, wantOK: true},
		{name: "MS-starting-正例", registerAs: "modelscope-cn-stickland", lease: "stickland/bridge-ms-stickland#g12", msDoc: msStarting, wantOK: true},
		{name: "错误ID", registerAs: "kaggle-probe", lease: "K-WRONG", kgDoc: kg, wantReason: "无活跃租约"},
		{name: "过期条目", registerAs: "kaggle-probe", lease: "K1", kgDoc: expired, wantReason: "lease 标识与活跃租约不符"},
		{name: "跨文件ID", registerAs: "kaggle-probe", lease: "M1", kgDoc: kg, wantReason: "无活跃租约"},
		{name: "空lease", registerAs: "kaggle-probe", lease: "", kgDoc: kg, wantReason: "缺少 lease 标识"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			kgDoc := tc.kgDoc
			if kgDoc == "" {
				kgDoc = kg
			}
			kgPath := writeNamedLeaseDoc(t, dir, "kaggle-lease.json", kgDoc)
			msDoc := tc.msDoc
			if msDoc == "" {
				msDoc = ms
			}
			msPath := writeNamedLeaseDoc(t, dir, "modelscope-lease.json", msDoc)
			tokenFile := write4to1Token(t, dir)
			pols := []executor.Policy{
				write4to1Policy(t, dir, tokenFile, "kaggle-probe", "kaggle", kgPath),
				write4to1Policy(t, dir, tokenFile, "modelscope-cn-stickland", "modelscope", msPath),
			}
			g, regURL := leasedGroupFixture(t, pols)

			err, reason := register4to1(t, g, regURL, tc.registerAs, tc.lease)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("应放行，实际拒绝 reason=%q: %v", reason, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("应拒绝（%s），实际放行", tc.wantReason)
			}
			if reason != tc.wantReason {
				t.Fatalf("拒绝原因应为 %q，实际 %q: %v", tc.wantReason, reason, err)
			}
		})
	}

	// MS 1:1：同组、同名文件 + ID 活跃仍通过，证明 4:1 未放宽/收紧 1:1。
	t.Run("MS-1to1-正例", func(t *testing.T) {
		dir := t.TempDir()
		msPath := writeNamedLeaseDoc(t, dir, "modelscope-lease.json", ms)
		tokenFile := write4to1Token(t, dir)
		pol := write4to1Policy(t, dir, tokenFile, "modelscope-cn-stickland", "modelscope", msPath)
		g, regURL := leasedGroupFixture(t, []executor.Policy{pol})
		if err, reason := register4to1(t, g, regURL, "modelscope-cn-stickland", "M1"); err != nil {
			t.Fatalf("MS 1:1 活跃租约应放行，实际拒绝 reason=%q: %v", reason, err)
		}
	})

	// Colab 1:1：Colab 既有语义回归不变。
	t.Run("Colab-1to1-正例", func(t *testing.T) {
		dir := t.TempDir()
		colab := fmt.Sprintf(`{"version":1,"leases":[{"backend":"colab-a","id":"C1","status":"active","expires_at":%d}]}`, future)
		colabPath := writeNamedLeaseDoc(t, dir, "colab-lease.json", colab)
		tokenFile := write4to1Token(t, dir)
		pol := write4to1Policy(t, dir, tokenFile, "colab-a", "colab", colabPath)
		g, regURL := leasedGroupFixture(t, []executor.Policy{pol})
		if err, reason := register4to1(t, g, regURL, "colab-a", "C1"); err != nil {
			t.Fatalf("Colab 1:1 活跃租约应放行，实际拒绝 reason=%q: %v", reason, err)
		}
	})
}
