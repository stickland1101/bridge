package relay

import (
	"fmt"
	"net"
	"strings"
	"testing"
)

// 19021 类事故的进程内复现：两个 group 的策略都声明同一个 listen.backend。
// 修复前两个 Server 各有一张 addrs 表，第二个会走到 net.Listen 并拿到
// "bind: address already in use"（监听者其实是同进程第一个 Server）。
// 修复后共享 AddrLocks，第二个只记冲突状态、不二次 bind；持有者释放后
// 下一轮热加载即可接管。
func TestSyncBackendsCrossGroupSharedAddrNotRebound(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	locks := NewAddrLocks()
	lb1, lb2 := &logBuf{}, &logBuf{}

	s1 := New(Config{
		Token: testToken, AddrLocks: locks, AddrOwner: "18883", AddrLabel: "18883", Logf: lb1.logf,
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{{Name: "prized", Addr: addr}}
		},
	})
	defer s1.CloseBackends()
	s2 := New(Config{
		Token: testToken, AddrLocks: locks, AddrOwner: "18880", AddrLabel: "18880", Logf: lb2.logf,
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{{Name: "prized-dup", Addr: addr}}
		},
	})
	defer s2.CloseBackends()

	if added, removed := s1.SyncBackends(); len(added) != 1 || added[0] != "prized" || len(removed) != 0 {
		t.Fatalf("首个 group 应正常绑定: +%v -%v", added, removed)
	}
	if !dialOK(addr) {
		t.Fatal("首个 group 的后端端口应在监听")
	}

	// 第二个 group 连续热加载三轮：不能二次 bind、不能刷 listen 失败日志。
	for i := 0; i < 3; i++ {
		if added, removed := s2.SyncBackends(); len(added) != 0 || len(removed) != 0 {
			t.Fatalf("第 %d 轮重复声明不应产生变更: +%v -%v", i+1, added, removed)
		}
	}
	if s2.allowedName("prized-dup") {
		t.Fatal("没有可用监听的重复后端不应放行注册")
	}
	if n := lb2.count("address already in use"); n != 0 {
		t.Fatalf("跨 group 同址不应再触发 net.Listen 失败，实际 %d 行\n%s", n, lb2.dump())
	}
	if n := lb2.count("跨 group 重复声明"); n != 1 {
		t.Fatalf("冲突只应在状态变化时记一次，实际 %d 行\n%s", n, lb2.dump())
	}
	st := statusOf(s2.BackendStatuses(), "prized-dup")
	if st.Listen || st.Error == "" || !contains(st.Error, "relay[18883]") {
		t.Fatalf("重复后端应在状态里透出冲突来源：%+v", st)
	}

	// 持有者停用/删除后端后释放端口锁，第二个 group 下一轮直接接管，
	// 不被 30s listen 退避卡住。
	s1.CloseBackends()
	if added, removed := s2.SyncBackends(); len(added) != 1 || added[0] != "prized-dup" || len(removed) != 0 {
		t.Fatalf("冲突释放后第二个 group 应接管: +%v -%v", added, removed)
	}
	if !dialOK(addr) || !s2.allowedName("prized-dup") {
		t.Fatal("接管后端口应可连且注册白名单应放开")
	}
	if added, removed := s2.SyncBackends(); len(added) != 0 || len(removed) != 0 {
		t.Fatalf("接管后再同步应幂等: +%v -%v", added, removed)
	}
}

// group 注册端口由本进程 net.Listen 持有并 ReserveAddr；另一个 group 的策略
// 若误把同一端口写成 listen.backend，跨 group 也要静默跳过。
func TestReserveAddrCrossGroupSkipsBackend(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()
	locks := NewAddrLocks()
	lb := &logBuf{}

	holder := New(Config{Token: testToken, AddrLocks: locks, AddrOwner: "18883", Logf: func(string, ...any) {}})
	holder.ReserveAddr(addr)

	other := New(Config{
		Token: testToken, AddrLocks: locks, AddrOwner: "18880", Logf: lb.logf,
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{{Name: "dup", Addr: addr}}
		},
	})
	defer other.CloseBackends()
	for i := 0; i < 3; i++ {
		if added, removed := other.SyncBackends(); len(added) != 0 || len(removed) != 0 {
			t.Fatalf("第 %d 轮不应有变更: +%v -%v", i+1, added, removed)
		}
	}
	if n := lb.count("address already in use"); n != 0 {
		t.Fatalf("保留端口不应触发二次 bind，实际 %d 行\n%s", n, lb.dump())
	}
	if other.allowedName("dup") {
		t.Fatal("落在别的 group 注册端口上的后端不应放行注册")
	}
}

func statusOf(sts []BackendStatus, name string) BackendStatus {
	for _, st := range sts {
		if st.Name == name {
			return st
		}
	}
	return BackendStatus{}
}

func contains(s, sub string) bool {
	return strings.Contains(s, sub)
}
