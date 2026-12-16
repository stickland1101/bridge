package preflight

// ROOTFIX-L3FIX5 验收项 3：批量派发必须打散到多条租约。
//
// 现场（L5R3 conv 1892，1916–1921 五条探针）全部落在同一条 colab-e
// （DIST {"colab-e":5}），验收要求 ≥3 条健康租约下 6 条会话至少落在 3 条上。
//
// 根因有两层，这里同时锁死：
//  1. 准入是「读计数 → 打分 → 写预留」三步非原子，N 个并发的一次性
//     acp-remote 进程都读到 0 在途，都挑中同一条最优租约（羊群）；
//  2. poolScore 在租约没有容量信号（MaxSessions/FreeSessions 都是 0，正是
//     colab-e/f/g 的形态）时完全忽略在途数，即使预留写进去了也不影响排序。
//
// 因此这一组用真实 Choose（走 colabPoolTarget → ColabAdmissionForPoolClaim）
// 并发跑 6 次，断言落点分布；控制组再用非原子的 ...Reserved 复现羊群。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// sweepBurstFixture 造 len(names) 条健康租约（无容量信号，和线上
// colab-e/f/g 同形），返回后端行、executors 目录与租约文件路径。
func sweepBurstFixture(t *testing.T, names ...string) (rows []map[string]any, dir, execDir, leasePath string) {
	t.Helper()
	dir = t.TempDir()
	execDir = filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath = filepath.Join(dir, "colab-lease.json")
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	leases := make([]any, 0, len(names))
	rows = make([]map[string]any, 0, len(names))
	for i, n := range names {
		// 关键：MaxSessions/Sessions/FreeSessions 全 0 —— 没有槽位信号。
		live := healthServer(t, client.Health{OK: true, Name: n, Session: true,
			MemTotalMB: 12000, MemAvailMB: 11000, Load1: 0.1 + float64(i)*0.05,
			CPU: 2, RuntimeKind: "colab", RuntimeID: "lease-" + n,
			LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(3 * time.Hour).Unix()})
		leases = append(leases, map[string]any{"backend": n, "id": "lease-" + n,
			"status": "active", "role": "active",
			"expires_at": time.Now().Add(3 * time.Hour).Unix()})
		// 健康服务器端口写进 executor（直连端口），池内拨号用它。
		writePoolExecutor(t, execDir, n, live.URL, token, leasePath)
		// 后端行的 url 必须指向自己的健康端点，否则各租约看到同一份视图。
		rows = append(rows, map[string]any{
			"name": n, "url": live.URL, "kind": "colab",
			"priority": 50, "session": true, "exec": true,
			"agents": []string{"pi", "claude"},
		})
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": leases})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return rows, dir, execDir, leasePath
}

// 6 次并发 Choose（等价 6 条并发派发）必须落在 ≥3 条租约上。
func TestChooseBurstSpreadsAcrossLeases(t *testing.T) {
	names := []string{"colab-e", "colab-f", "colab-g"}
	rows, dir, execDir, leasePath := sweepBurstFixture(t, names...)
	rt := loadRouter(t, backends(t, rows))
	mgr := testManager(t, nil, leasePath, filepath.Join(dir, "colab-control.json"))

	// 第一次 Choose 先把健康视图预热（否则首批全是 unknow 序号，和线上
	// 派发节奏不符：acp-remote 每次派发都带 jobs 目录，有缓存）。
	opts := Options{NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir}

	const sessions = 6
	type pick struct {
		lease    string
		inflight string
	}
	var (
		mu    sync.Mutex
		picks []pick
		wg    sync.WaitGroup
		errs  []error
	)
	start := make(chan struct{})
	for i := 0; i < sessions; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			plan, err := Choose(context.Background(), rt, mgr, opts)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if !plan.OK() {
				errs = append(errs, errRejected{plan.RejectedText()})
				return
			}
			// 落点是 Target.Lease（真实租约），不是 Target.Backend（那只是
			// backends.json 里池入口那一行，直连地址由调用方按 Lease 改写）。
			picks = append(picks, pick{lease: plan.Target.Lease.Backend, inflight: plan.Target.Inflight})
			if !strings.HasPrefix(plan.Target.Inflight, plan.Target.Lease.Backend+"/") {
				errs = append(errs, errRejected{"预留句柄与落点租约不一致: " +
					plan.Target.Inflight + " vs " + plan.Target.Lease.Backend})
			}
			// 注意：这里**不**当场交还。真实派发在绑定成功前一直持有预留
			// （acp-remote 还有续期协程），正是这段时间的在途数把后续准入
			// 挤到别的租约上；交还放到全部并发准入完成之后。
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("并发准入失败 %d 次，首个错误: %v", len(errs), errs[0])
	}

	// 全部落点已经确定：此刻在途预留应等于派发数（每条会话一笔）。
	if got := mgr.Colab.InflightCounts(time.Now()); len(got) < 2 {
		t.Fatalf("并发准入后应在 ≥2 条租约上各有预留，实际 %v", got)
	}
	// 然后是「派发结束」：全部交还，不留垃圾。
	for _, p := range picks {
		if p.inflight != "" {
			mgr.ReleaseColabInflight(p.inflight)
		}
	}

	dist := map[string]int{}
	for _, p := range picks {
		dist[p.lease]++
	}
	var leases []string
	for n := range dist {
		leases = append(leases, n)
	}
	sort.Strings(leases)
	if len(leases) < 3 {
		t.Fatalf("%d 条会话应落在 ≥3 条租约上，实际 %d 条: DIST %v", sessions, len(leases), dist)
	}
	if got := mgr.Colab.InflightCounts(time.Now()); len(got) != 0 {
		t.Fatalf("收尾后不应遗留预留: %v", got)
	}
	t.Logf("DIST %v", dist)
}

type errRejected struct{ text string }

func (e errRejected) Error() string { return "rejected: " + e.text }
