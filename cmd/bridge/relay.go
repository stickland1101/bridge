package main

// 本文件只负责解析参数、开端口、处理信号；转发逻辑在 internal/relay。
//
// relay 是反向连接模式下的“汇聚点/中继”：
//
//   执行端 serve -connect ws://relay:PORT   主动外连并注册
//   控制面 shim 仍按原方式 HTTP/WSS 访问某个“虚拟后端地址”
//
// relay 为每个已注册后端在本机开一个监听端口（通过 -backend name=:port 指定），
// shim 的 backends.json 里把该后端的 url 指向这个本地端口。relay 把进来的每条
// TCP 连接映射成反向隧道上的一条逻辑流，转发给执行端；执行端把流接到自己的
// serve.Handler。字节原样透传，HMAC 签名首尾一致——relay 不解析业务字节。
//
// 空载语义：没有任何执行端挂载时，本后端“不存在”——后端端口上的请求立即
// 收到 503（空响应），shim 的健康探测因此判其不可用，会话回落到 local agent。
// 不做任何唤醒/启停。这是“空载即不生效”的核心。

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relay"
)

// backendSpec: name=listenAddr，可重复指定。
type backendSpec struct {
	Name string
	Addr string
}

type backendList []backendSpec

func (b *backendList) String() string {
	parts := make([]string, 0, len(*b))
	for _, s := range *b {
		parts = append(parts, s.Name+"="+s.Addr)
	}
	return strings.Join(parts, ",")
}

func (b *backendList) Set(v string) error {
	if v == "" {
		// systemd 模板用 `-backend=${RELAY_BACKEND}`；托管模式的 env 把
		// RELAY_BACKEND 留空，表示“后端全部来自 -policy-dir”，不是配置错误。
		return nil
	}
	name, addr, ok := strings.Cut(v, "=")
	if !ok || name == "" || addr == "" {
		return fmt.Errorf("格式应为 name=:port，收到 %q", v)
	}
	*b = append(*b, backendSpec{Name: name, Addr: addr})
	return nil
}

func cmdRelay(args []string) {
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	listen := fs.String("listen", ":8780", "注册端点监听地址（WS，执行端主动连这里）")
	tokenEnv := fs.String("token-env", "RELAY_TOKEN", "共享密钥环境变量名（与执行端 BRIDGE_TOKEN 一致）")
	tokenFile := fs.String("token-file", "", "共享密钥文件（优先于 -token-env）：每轮验签前重读，跟住 token 轮换")
	maxConns := fs.Int("max-conns", int(envInt64("BRIDGE_RELAY_MAX_CONNS", relay.DefaultMaxConns)), "每个后端端口的并发连接上限，超出回 503；0=不设上限（env BRIDGE_RELAY_MAX_CONNS）")
	copyBuf := fs.Int("relay-copy-buffer", int(envInt64("BRIDGE_RELAY_COPY_BUFFER", int64(relay.DefaultCopyBufferSize))), "每条逻辑流每方向转发缓冲字节（默认 16KiB，env BRIDGE_RELAY_COPY_BUFFER；第二部署内存优化）")
	wsBuf := fs.Int("relay-ws-buffer", int(envInt64("BRIDGE_RELAY_WS_BUFFER", int64(relay.DefaultWSBufferSize))), "注册 WS 读写缓冲字节（默认 16KiB，env BRIDGE_RELAY_WS_BUFFER；第二部署内存优化）")
	detachDrain := fs.Bool("relay-detach-drain", envBool("BRIDGE_RELAY_DETACH_DRAIN", true), "后端热加载移除时先 drain 在途流再关旧隧道；false=逃生开关立即关（env BRIDGE_RELAY_DETACH_DRAIN）")
	policyDir := fs.String("policy-dir", "", "执行端策略目录（热加载）：每份策略自动成为一条后端，加账号不用重启 relay")
	backendsFile := fs.String("backends-file", os.Getenv("BRIDGE_CONFIG"), "backends.json 文件（热加载，与 -policy-dir 二选一）：文件变更防抖后同步后端表，加/删后端不用重启 relay；缺省取 BRIDGE_CONFIG")
	policyRelayPort := fs.Int("policy-relay-port", 0, "只加载 listen.relay 等于该端口的策略：一条隧道一个 relay 进程")
	policyRefresh := fs.Duration("policy-refresh", 2*time.Second, "策略目录重扫间隔；0 只在启动与注册时扫")
	registerPaths := fs.String("register-paths", "", "额外注册路径（逗号分隔，如 /v1/tunnel/register-prized；默认路径始终注册）")
	tokenPolicy := fs.Bool("token-policy", false, "按注册名从 -policy-dir 各自的 token_file 取密钥（设备 enrollment；与 -token-file 互斥）")
	tunnelFlags := addTunnelTuningFlags(fs)
	var specs backendList
	fs.Var(&specs, "backend", "后端 name=:port，可重复；shim 把对应 url 指向该端口")
	fs.Parse(normalizeBoolFlags(args))

	if len(specs) == 0 && *policyDir == "" && *backendsFile == "" {
		log.Fatalf("至少需要一个 -backend name=:port、-policy-dir 或 -backends-file（否则无后端可挂载）")
	}
	if *policyDir != "" && *backendsFile != "" {
		log.Fatalf("-policy-dir 与 -backends-file 二选一：两者都是动态后端真相源，合并语义不明确，拒绝带病启动")
	}
	if *tokenPolicy && *policyDir == "" {
		log.Fatalf("-token-policy 需要同时给 -policy-dir")
	}
	if *tokenPolicy && *tokenFile != "" {
		log.Fatalf("-token-policy 与 -token-file 互斥：按名密钥来自策略各自的 token_file")
	}
	// 启动时先验证策略目录可读；运行期热加载失败仍保留现有后端，但启动阶段
	// 不可读（如宿主 0700 目录被 uid 10001 挂载）必须立即失败退出，不能带着
	// 空后端/单后端静默启动（2026-12-16 事故）。
	if *policyDir != "" {
		dir := normalizePolicyDir(*policyDir)
		if err := validatePolicyDirStartup(dir); err != nil {
			log.Fatalf("policy-dir=%q：%v（拒绝静默降级启动）", *policyDir, err)
		}
	}
	var src func() string
	var srcFor func(string) string
	if *tokenPolicy {
		srcFor = policyTokenSource(normalizePolicyDir(*policyDir), *policyRelayPort)
	} else if *tokenFile != "" {
		src = relay.TokenSourceFromFile(*tokenFile)
	} else {
		v := os.Getenv(*tokenEnv)
		if v == "" {
			log.Fatalf("环境变量 %s 为空：拒绝在无密钥状态下启动", *tokenEnv)
		}
		src = func() string { return v }
	}
	if src != nil {
		token := src()
		if token == "" {
			log.Fatalf("密钥为空（token-file=%q token-env=%s）：拒绝在无密钥状态下启动", *tokenFile, *tokenEnv)
		}
		if len(token) < 24 {
			log.Fatalf("密钥长度 %d 过短，至少 24 字符", len(token))
		}
	}

	names := make([]string, 0, len(specs))
	for _, s := range specs {
		names = append(names, s.Name)
	}
	var policySource func() []relay.BackendSpec
	var fileSource *relay.BackendsFileSource
	var fileStats func() relay.BackendsFileStats
	if *policyDir != "" {
		dir := normalizePolicyDir(*policyDir)
		port := *policyRelayPort
		policySource = func() []relay.BackendSpec { return policyBackends(dir, port) }
	} else if *backendsFile != "" {
		// backends.json 直配模式：文件是真相源，防抖+坏文件保旧表全在源里。
		fileSource = relay.NewBackendsFileSource(*backendsFile, relay.BackendsFileOptions{Logf: log.Printf})
		policySource = fileSource.Specs
		fileStats = fileSource.Stats
	}
	rs := relay.New(relay.Config{
		TokenSource: src, TokenSourceFor: srcFor, Backends: names, MaxConns: *maxConns,
		CopyBufferSize: *copyBuf, WSBufferSize: *wsBuf, DetachDrain: detachDrain,
		BackendsSource: policySource, BackendsFileStatsSource: fileStats,
		RegisterPaths: splitComma(*registerPaths),
		Tunnel:        tunnelFlags.options(),
		// 单 relay 生产接线同样走纯 JSON 生命周期通道（flags=0，无时间戳
		// 前缀）：与多 group 接线一致保证行首即 {。Provider 此路径无策略组
		// 语义、留空（dash 侧按 backend 已知映射补齐），不冒充组厂商。
		LifecycleLogf: pureJSONLifecycleLogf(os.Stderr),
	})

	// 先把所有端口占住再对外服务：任何一个起不来都应该整体失败，而不是带病运行。
	regLn, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("register listen: %v", err)
	}
	// 注册端口是本进程自己占着的：若某份策略把 listen.backend 也写成这个
	// 端口，SyncBackends 会静默跳过而不是每轮 net.Listen 失败刷日志。
	rs.ReserveAddr(*listen)
	rs.ReserveAddr(regLn.Addr().String())
	var backendLns []net.Listener
	for _, s := range specs {
		ln, err := net.Listen("tcp", s.Addr)
		if err != nil {
			log.Fatalf("backend %s listen %s: %v", s.Name, s.Addr, err)
		}
		rs.ReserveAddr(s.Addr)
		rs.ReserveAddr(ln.Addr().String())
		backendLns = append(backendLns, ln)
		log.Printf("relay backend %s -> %s", s.Name, ln.Addr())
		go rs.ServeBackend(ln, s.Name)
	}

	if policySource != nil {
		if *backendsFile != "" {
			fileSource.Prime() // 跳过防抖先读一版，启动瞬间不留空窗
		}
		// 先同步一次：策略/文件里已有的后端在对外服务前就位，避免启动瞬间的空窗。
		if added, removed := rs.SyncBackends(); len(added) > 0 || len(removed) > 0 {
			log.Printf("relay 动态后端初始同步(policy-dir=%q backends-file=%q): +%v -%v", *policyDir, *backendsFile, added, removed)
		}
		if *policyRefresh > 0 {
			go func() {
				t := time.NewTicker(*policyRefresh)
				defer t.Stop()
				for range t.C {
					if added, removed := rs.SyncBackends(); len(added) > 0 || len(removed) > 0 {
						log.Printf("relay 热加载: +%v -%v", added, removed)
					}
				}
			}()
		}
	}

	regSrv := &http.Server{Handler: rs.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Printf("relay register listening on %s", regLn.Addr())
		if err := regSrv.Serve(regLn); err != nil && err != http.ErrServerClosed {
			log.Fatalf("register serve: %v", err)
		}
	}()

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	for {
		s := <-sig
		if s == syscall.SIGHUP {
			// systemctl reload 走这里：除了 2s 轮询，再给一个立即重扫入口。
			// 策略文件写坏时 SyncBackends 会保留现有后端，不会误踢在线执行端。
			if policySource != nil {
				if added, removed := rs.SyncBackends(); len(added) > 0 || len(removed) > 0 {
					log.Printf("relay SIGHUP 热加载: +%v -%v", added, removed)
				} else {
					log.Printf("relay SIGHUP: 策略无变化")
				}
			} else {
				log.Printf("relay SIGHUP: 未配置动态后端源（-policy-dir/-backends-file），静态后端保持不变")
			}
			continue
		}
		log.Printf("relay shutting down...")
		break
	}
	rs.CloseBackends()
	for _, ln := range backendLns {
		ln.Close()
	}
	rs.Close() // 断开所有隧道：挂起的请求立即失败，执行端随即进入重连
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = regSrv.Shutdown(ctx)
}

// policyBackends 把策略目录里每份执行端策略折算成一条 relay 后端。
//
// 名字与端口都只在策略里声明一次：name 就是 relay 上的身份（执行端 serve -name），
// listen.backend 是控制面在本机的转发口。relay 不自己分配端口，冲突由
// `bridge executor apply` 负责拦住。
func policyBackends(dir string, relayPort int) []relay.BackendSpec {
	return policyBackendsFor(dir, relayPort, "")
}

// policyBackendsFor 与 policyBackends 相同，但可以额外按 token_file 过滤。
// 生产上的 relay group 不再过滤（同一 relay 端口内每台设备可以有各自的
// token，relay 按注册名取密钥）；参数保留给旧调用与测试。
func policyBackendsFor(dir string, relayPort int, tokenFile string) []relay.BackendSpec {
	pols, err := executor.LoadDir(dir)
	if err != nil {
		log.Printf("policy-dir=%s 读取失败：%v（保留现有后端）", dir, err)
		return nil
	}
	out := make([]relay.BackendSpec, 0, len(pols))
	for _, p := range pols {
		if p.Listen.Backend <= 0 {
			continue
		}
		// 多隧道部署时，每个 relay 进程只管自己那条入口的后端；
		// 不加这层过滤会让两条 relay 抢同一个 listen.backend 端口。
		if relayPort > 0 && p.Listen.Relay != relayPort {
			continue
		}
		if tokenFile != "" && p.TokenFile != tokenFile {
			continue
		}
		out = append(out, relay.BackendSpec{
			Name: p.Name,
			Addr: fmt.Sprintf("127.0.0.1:%d", p.Listen.Backend),
		})
	}
	return out
}

// validatePolicyDirStartup 确认显式配置的策略目录确实存在、是目录且当前用户可读。
// 与热加载不同：启动阶段不允许把读取失败吞掉后继续运行。
func validatePolicyDirStartup(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("无法访问策略目录: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("策略路径不是目录: %s", dir)
	}
	if _, err := executor.LoadDir(dir); err != nil {
		return fmt.Errorf("读取策略目录失败: %w", err)
	}
	return nil
}

// normalizePolicyDir 展开 ~/ 前缀（relay 从 systemd 启动时 HOME 可能不是登录用户）。
func normalizePolicyDir(dir string) string {
	if strings.HasPrefix(dir, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return home + dir[1:]
		}
	}
	return dir
}

// policyTokenSource 返回按注册名查策略 token_file 的密钥源。
// 每次注册都重扫策略目录：enrollment 新增设备后，relay 不需要重启就能认新
// token；设备被删除后策略消失，注册自然被拒。每个 token_file 复用
// TokenSourceFromFile（mtime+size 缓存），不会每次读盘。
func policyTokenSource(dir string, relayPort int) func(string) string {
	var mu sync.Mutex
	sources := map[string]func() string{}
	get := func(path string) func() string {
		mu.Lock()
		defer mu.Unlock()
		if fn := sources[path]; fn != nil {
			return fn
		}
		fn := relay.TokenSourceFromFile(path)
		sources[path] = fn
		return fn
	}
	return func(name string) string {
		pols, err := executor.LoadDir(dir)
		if err != nil {
			return ""
		}
		for _, p := range pols {
			if p.Name != name {
				continue
			}
			if relayPort > 0 && p.Listen.Relay != relayPort {
				continue
			}
			if p.TokenFile == "" {
				return ""
			}
			return get(p.TokenFile)()
		}
		return ""
	}
}
