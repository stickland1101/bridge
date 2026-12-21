package sched

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWarmCheckoutRequiredToEnterPool 覆盖“暖池租约必须携带 /work checkout”：
// 没有 checkout、相对路径、越出根目录、根目录本身都必须被拒绝；声明合法但
// 尚未就绪时只能停在 preheat，不能完成预热。
func TestWarmCheckoutRequiredToEnterPool(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_010_000, 0)

	if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{}, t0); !errors.Is(err, ErrWarmCheckoutRequired) {
		t.Fatalf("缺 checkout 应返回 ErrWarmCheckoutRequired，得到 %v", err)
	}
	if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: "relative/dir"}, t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("相对路径应返回 ErrWarmCheckoutNotReady，得到 %v", err)
	}
	outside := t.TempDir()
	if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: outside}, t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("根目录外 checkout 应返回 ErrWarmCheckoutNotReady，得到 %v", err)
	}
	if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: root}, t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("checkout 不能是根目录本身，得到 %v", err)
	}
	if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: filepath.Join(root, "..", "escape")}, t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf(".. 逃逸应返回 ErrWarmCheckoutNotReady，得到 %v", err)
	}

	slot, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: filepath.Join(root, "missing")}, t0)
	if err != nil {
		t.Fatalf("携带 checkout 的 preheat 应允许登记: %v", err)
	}
	if slot.State != WarmPoolPreheat || slot.Checkout.Path == "" {
		t.Fatalf("AddPreheat=%+v", slot)
	}
	if _, err := p.CompletePreheat("slot-a", t0.Add(time.Second)); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("checkout 不存在时 CompletePreheat 应被拒绝，得到 %v", err)
	}
	if s, _ := p.Slot("slot-a"); s.State != WarmPoolPreheat || s.CheckoutHead != "" {
		t.Fatalf("被拒绝后槽位不应变化: %+v", s)
	}

	if err := os.MkdirAll(filepath.Join(root, "missing"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompletePreheat("slot-a", t0.Add(2*time.Second)); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("只有目录没有 git 元数据也应被拒绝，得到 %v", err)
	}
}

// TestWarmCheckoutProbeReadiness 覆盖 HEAD 解析与声明核对：缺 HEAD、悬空 ref、
// branch/head 与声明不符都不得进入 ready。
func TestWarmCheckoutProbeReadiness(t *testing.T) {
	t0 := time.Unix(1_800_011_000, 0)
	digest := strings.Repeat("b", 40)

	t.Run("missing HEAD", func(t *testing.T) {
		p, root := newWarmTestPool(t)
		dir := filepath.Join(root, "no-head")
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: dir}, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := p.CompletePreheat("slot-a", t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
			t.Fatalf("缺 HEAD 应被拒绝，得到 %v", err)
		}
	})

	t.Run("dangling ref", func(t *testing.T) {
		p, root := newWarmTestPool(t)
		dir := filepath.Join(root, "dangling")
		gitDir := filepath.Join(dir, ".git")
		if err := os.MkdirAll(gitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/nope\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: dir}, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := p.CompletePreheat("slot-a", t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
			t.Fatalf("悬空 ref 应被拒绝，得到 %v", err)
		}
	})

	t.Run("declared branch mismatch", func(t *testing.T) {
		p, root := newWarmTestPool(t)
		co := warmTestCheckout(t, root, "branch-mismatch")
		co.Branch = "other"
		if _, err := p.AddPreheat("slot-a", "b", "l", co, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := p.CompletePreheat("slot-a", t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
			t.Fatalf("branch 不符应被拒绝，得到 %v", err)
		}
	})

	t.Run("declared head mismatch", func(t *testing.T) {
		p, root := newWarmTestPool(t)
		co := warmTestCheckout(t, root, "head-mismatch")
		co.Head = digest
		if _, err := p.AddPreheat("slot-a", "b", "l", co, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := p.CompletePreheat("slot-a", t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
			t.Fatalf("head 不符应被拒绝，得到 %v", err)
		}
	})

	t.Run("ready records head and branch", func(t *testing.T) {
		p, root := newWarmTestPool(t)
		co := warmTestCheckout(t, root, "good")
		co.Head = co.Head[:8] // 缩写声明也应匹配
		if _, err := p.AddPreheat("slot-a", "b", "l", co, t0); err != nil {
			t.Fatal(err)
		}
		slot, err := p.CompletePreheat("slot-a", t0)
		if err != nil {
			t.Fatal(err)
		}
		if slot.State != WarmPoolReady || slot.CheckoutHead != strings.Repeat("a", 40) ||
			slot.CheckoutBranch != "beta" || slot.CheckoutReadyAt != t0.Unix() {
			t.Fatalf("CompletePreheat=%+v", slot)
		}
	})
}

// TestWarmCheckoutLossBlocksDispatch 证明进入 ready 不是一劳永逸：checkout
// 消失后 CanDispatch/Acquire 都必须拒绝，且池会跳过坏槽位选择好槽位。
func TestWarmCheckoutLossBlocksDispatch(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_012_000, 0)
	task := warmTask("task-a")

	bad := warmTestCheckout(t, root, "slot-a")
	if _, err := p.AddPreheat("slot-a", "b", "l", bad, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompletePreheat("slot-a", t0); err != nil {
		t.Fatal(err)
	}
	if err := p.CanDispatch(task); err != nil {
		t.Fatalf("checkout 就绪时应可派发: %v", err)
	}
	if err := os.RemoveAll(bad.Path); err != nil {
		t.Fatal(err)
	}
	if err := p.CanDispatch(task); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("checkout 丢失后 CanDispatch 应拒绝，得到 %v", err)
	}
	if _, err := p.Acquire(task, t0.Add(time.Second)); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("checkout 丢失后 Acquire 应拒绝，得到 %v", err)
	}
	if s, _ := p.Slot("slot-a"); s.State != WarmPoolReady {
		t.Fatalf("门禁拒绝不应偷偷派发或改状态: %+v", s)
	}

	good := warmTestCheckout(t, root, "slot-b")
	if _, err := p.AddPreheat("slot-b", "b", "l", good, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompletePreheat("slot-b", t0); err != nil {
		t.Fatal(err)
	}
	slot, err := p.Acquire(task, t0.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if slot.ID != "slot-b" {
		t.Fatalf("应跳过 checkout 失效的 slot-a，得到 %s", slot.ID)
	}
}

// TestWarmCheckoutSymlinkEscapeRejected 证明词法上在 /work 下、但符号链接
// 指向根外的 checkout 不能通过探测。
func TestWarmCheckoutSymlinkEscapeRejected(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_013_000, 0)
	outsideRoot := t.TempDir()
	co := warmTestCheckout(t, outsideRoot, "real")
	link := filepath.Join(root, "link")
	if err := os.Symlink(co.Path, link); err != nil {
		t.Skipf("symlink 不可用: %v", err)
	}
	if _, err := p.AddPreheat("slot-a", "b", "l", WarmCheckout{Path: link}, t0); err != nil {
		t.Fatalf("词法路径在根下，AddPreheat 应通过: %v", err)
	}
	if _, err := p.CompletePreheat("slot-a", t0); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("符号链接逃逸应被拒绝，得到 %v", err)
	}
}

// TestWarmCheckoutResetGate 证明 reset 之后也必须重新确认 checkout；失败时
// 槽位保持 resetting，可被显式 Invalidate/EvictInvalid，而不是带旧 checkout
// 回到 ready。
func TestWarmCheckoutResetGate(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_014_000, 0)
	task := warmTask("task-a")
	co := warmTestCheckout(t, root, "slot-a")
	if _, err := p.AddPreheat("slot-a", "b", "l", co, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompletePreheat("slot-a", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire(task, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Release("slot-a", task.ID, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(co.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompleteReset("slot-a", t0.Add(2*time.Second)); !errors.Is(err, ErrWarmCheckoutNotReady) {
		t.Fatalf("checkout 丢失时 CompleteReset 应拒绝，得到 %v", err)
	}
	if s, _ := p.Slot("slot-a"); s.State != WarmPoolResetting {
		t.Fatalf("失败后应保持 resetting: %+v", s)
	}
	if _, err := p.Invalidate("slot-a", "checkout lost", t0.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := p.EvictInvalid(); len(got) != 1 || got[0].ID != "slot-a" {
		t.Fatalf("EvictInvalid=%+v", got)
	}
}

// TestWarmCheckoutLinkedWorktreePackedRefs 覆盖 linked worktree 的 .git 文件、
// commondir 与 packed-refs 解析。
func TestWarmCheckoutLinkedWorktreePackedRefs(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_015_000, 0)
	head := strings.Repeat("c", 40)

	wt := filepath.Join(root, "wt")
	metaGit := filepath.Join(root, "meta", "wt")
	common := filepath.Join(root, "meta", "repo")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(metaGit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(common, "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../meta/wt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaGit, "HEAD"), []byte("ref: refs/heads/feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaGit, "commondir"), []byte("../repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	packed := "# pack-refs with: peeled fully-peeled sorted\n" + head + " refs/heads/feature\n"
	if err := os.WriteFile(filepath.Join(common, "packed-refs"), []byte(packed), 0o644); err != nil {
		t.Fatal(err)
	}

	co := WarmCheckout{Path: wt, Branch: "refs/heads/feature", Head: head[:12]}
	if _, err := p.AddPreheat("slot-a", "b", "l", co, t0); err != nil {
		t.Fatal(err)
	}
	slot, err := p.CompletePreheat("slot-a", t0)
	if err != nil {
		t.Fatal(err)
	}
	if slot.CheckoutHead != head || slot.CheckoutBranch != "feature" {
		t.Fatalf("linked worktree 解析错误: %+v", slot)
	}
}
