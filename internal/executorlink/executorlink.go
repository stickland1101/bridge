// Package executorlink 是"执行端链路"的配置驱动通用实现。
//
// 背景：旧执行端链路把三件事写死进了脚本与 compose：
//
//   - 反向隧道：offload-keepalive.sh 里 `ssh -N -R 18991/18996 root@8.219.203.228`；
//   - 路径镜像：entrypoint-path-mirror.sh 里 keyscan/ssh 目标写死 8.219.203.228；
//   - 轮询入口：compose 的 path-mirror 服务每 60s 跑一次上面的镜像脚本。
//
// 换一台执行端就要改脚本、重建镜像，且宿主 cron 每分钟可能把写死的隧道复活。
// 本包把"目标清单 / 转发规则 / 路径镜像"全部收敛到一份配置文件，运行期只认
// 配置，不认任何硬编码主机。语义对齐旧链路，但目标可增删、失败可隔离：
//
//   - 空目标：服务空转且健康（不报错、不退出、Status 全 idle）；
//   - 逐目标隔离：每个目标一条独立 goroutine + 独立退避，单目标失败只拖慢
//     它自己的重连，不影响其他目标，也不拖垮服务本身；
//   - 退避：full-jitter 指数退避（与 internal/session.Backoff 同口径），
//     一次跑够 StableFor 后清零，避免长期抖动。
//
// 生产实现（sshExecutor）把每个目标落成一条 `ssh -N -R ...` 长连接，并在
// 每轮重连前跑一遍路径镜像（幂等）。测试注入 ExecutorFactory，不碰真实 SSH。
package executorlink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// 默认值。零值字段在 normalize / 运行期回落到这里。
const (
	// SupportedVersion 是当前配置格式版本。
	SupportedVersion = 1
	// DefaultSSHPort / DefaultSSHUser 是目标未写 port/user 时的默认。
	DefaultSSHPort = 22
	DefaultSSHUser = "root"
	// 退避默认：base 1s、cap 1m、跑够 30s 视为稳定后清零。
	DefaultBaseBackoff = time.Second
	DefaultMaxBackoff  = time.Minute
	DefaultStableFor   = 30 * time.Second
	// 隧道 keepalive：远低于常见 LB 的 60s 空闲切断。
	sshServerAliveInterval = 15
	sshServerAliveCountMax = 3
)

// Config 是一份执行端链路配置：目标清单 + 每目标的转发/镜像规则。
type Config struct {
	Version int      `yaml:"version" json:"version"`
	Targets []Target `yaml:"targets" json:"targets"`
}

// Target 是一台执行端。Forwards 是该目标的反向端口转发（-R），PathMirrors
// 是该目标的绝对路径镜像。二者都为空时，这个目标只保持一条空 `ssh -N`。
type Target struct {
	Name        string       `yaml:"name" json:"name"`
	Host        string       `yaml:"host" json:"host"`
	Port        int          `yaml:"port,omitempty" json:"port,omitempty"`
	User        string       `yaml:"user,omitempty" json:"user,omitempty"`
	Forwards    []Forward    `yaml:"forwards,omitempty" json:"forwards,omitempty"`
	PathMirrors []PathMirror `yaml:"path_mirrors,omitempty" json:"path_mirrors,omitempty"`
}

// Forward 是一条反向端口转发：把执行端上的 RemoteBind:RemotePort 转到本侧
// LocalBind:LocalPort。Bind 为空默认 127.0.0.1。
type Forward struct {
	RemoteBind string `yaml:"remote_bind,omitempty" json:"remote_bind,omitempty"`
	RemotePort int    `yaml:"remote_port" json:"remote_port"`
	LocalBind  string `yaml:"local_bind,omitempty" json:"local_bind,omitempty"`
	LocalPort  int    `yaml:"local_port" json:"local_port"`
}

// PathMirror 是一条绝对路径镜像：在执行端的 bridge serve mount namespace 里
// 把 Src bind 到 Dst。Command 可选：非空时作为远端脚本正文（stdin 喂给
// `bash -s -- <src> <dst>`），为空时用内置的 nsenter bind 脚本。
type PathMirror struct {
	Src     string `yaml:"src" json:"src"`
	Dst     string `yaml:"dst" json:"dst"`
	Command string `yaml:"command,omitempty" json:"command,omitempty"`
}

// normalize 补默认值（version / port / user / bind）。幂等。
func (c *Config) normalize() {
	if c.Version == 0 {
		c.Version = SupportedVersion
	}
	for i := range c.Targets {
		t := &c.Targets[i]
		if t.Port == 0 {
			t.Port = DefaultSSHPort
		}
		if t.User == "" {
			t.User = DefaultSSHUser
		}
		for j := range t.Forwards {
			f := &t.Forwards[j]
			if f.RemoteBind == "" {
				f.RemoteBind = "127.0.0.1"
			}
			if f.LocalBind == "" {
				f.LocalBind = "127.0.0.1"
			}
		}
	}
}

// Validate 校验配置；空目标合法（服务空转）。fail-closed：非法即报错，
// 调用方据此拒绝启动，而不是带着半截配置继续跑。
func (c Config) Validate() error {
	if c.Version != SupportedVersion {
		return fmt.Errorf("executorlink: 不支持的配置版本 %d（当前 %d）", c.Version, SupportedVersion)
	}
	seen := make(map[string]bool, len(c.Targets))
	for i, t := range c.Targets {
		where := fmt.Sprintf("targets[%d]", i)
		if t.Name == "" {
			return fmt.Errorf("executorlink: %s 缺少 name", where)
		}
		if seen[t.Name] {
			return fmt.Errorf("executorlink: 目标 name 重复 %q", t.Name)
		}
		seen[t.Name] = true
		if strings.TrimSpace(t.Host) == "" {
			return fmt.Errorf("executorlink: 目标 %q 缺少 host", t.Name)
		}
		if err := checkPort(t.Port, where+".port"); err != nil {
			return err
		}
		for j, f := range t.Forwards {
			fw := fmt.Sprintf("%s.forwards[%d]", where, j)
			if err := checkPort(f.RemotePort, fw+".remote_port"); err != nil {
				return err
			}
			if err := checkPort(f.LocalPort, fw+".local_port"); err != nil {
				return err
			}
		}
		for j, m := range t.PathMirrors {
			mw := fmt.Sprintf("%s.path_mirrors[%d]", where, j)
			if !strings.HasPrefix(m.Src, "/") {
				return fmt.Errorf("executorlink: %s.src 必须绝对路径，得到 %q", mw, m.Src)
			}
			if !strings.HasPrefix(m.Dst, "/") {
				return fmt.Errorf("executorlink: %s.dst 必须绝对路径，得到 %q", mw, m.Dst)
			}
		}
	}
	return nil
}

func checkPort(p int, where string) error {
	if p < 1 || p > 65535 {
		return fmt.Errorf("executorlink: %s 端口越界 %d（1..65535）", where, p)
	}
	return nil
}

// Load 从 r 解析并校验配置。空输入视为空目标配置（合法，服务空转）。
func Load(r io.Reader) (Config, error) {
	var c Config
	dec := yaml.NewDecoder(r)
	// 严格模式：未知字段必须报错（fail-closed），不得静默忽略。
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			c = Config{Version: SupportedVersion}
			return c, nil
		}
		return Config{}, fmt.Errorf("executorlink: 解析配置: %w", err)
	}
	c.normalize()
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// LoadFile 读取并解析配置文件。
func LoadFile(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	return Load(f)
}

// State 是单个目标的运行期状态。
type State string

const (
	StateIdle     State = "idle"     // 空目标或未开始
	StateStarting State = "starting" // 正在起一条链路
	StateRunning  State = "running"  // 链路上
	StateBackoff  State = "backoff"  // 链路断了，退避中
)

// TargetStatus 是单个目标的运行期快照（供状态文件/日志消费）。
type TargetStatus struct {
	Name      string    `json:"name"`
	State     State     `json:"state"`
	Attempts  uint64    `json:"attempts"`
	NextRetry time.Time `json:"next_retry,omitempty"`
	LastErr   string    `json:"last_err,omitempty"`
}

// Executor 跑一个目标的真实链路。Run 应在链路断开或 ctx 取消时返回；返回后
// Runner 负责退避重连。实现须可重复调用。
type Executor interface {
	Run(ctx context.Context, t Target) error
}

// ExecutorFactory 按目标造一个 Executor。测试注入假实现，不碰真实 SSH。
type ExecutorFactory func(t Target) Executor

// Options 调整 Runner 行为；零值字段取默认。
type Options struct {
	BaseBackoff    time.Duration        // 退避起点（默认 1s）
	MaxBackoff     time.Duration        // 退避上限（默认 1m）
	StableFor      time.Duration        // 跑够这么久视为稳定、清零退避（默认 30s）
	KnownHostsFile string               // ssh UserKnownHostsFile（生产用）
	Logf           func(string, ...any)  // 日志钩子（默认丢弃）
	NewExecutor    ExecutorFactory      // 覆盖 Executor 工厂（测试用）
	Rand           *rand.Rand           // 退避随机源（可复现测试；默认全局）
}

func (o Options) withDefaults() Options {
	if o.BaseBackoff <= 0 {
		o.BaseBackoff = DefaultBaseBackoff
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = DefaultMaxBackoff
	}
	if o.StableFor <= 0 {
		o.StableFor = DefaultStableFor
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.NewExecutor == nil {
		kh := o.KnownHostsFile
		o.NewExecutor = func(t Target) Executor { return &sshExecutor{knownHosts: kh} }
	}
	return o
}

// Runner 按配置把每个目标跑成一条独立、可自愈的链路。
type Runner struct {
	cfg     Config
	opt     Options
	mu      sync.Mutex
	status  map[string]*TargetStatus
	attempt map[string]uint64
}

// New 构造 Runner。cfg 应已 normalize+Validate（Load 已保证）。
func New(cfg Config, opt Options) *Runner {
	return &Runner{
		cfg:     cfg,
		opt:     opt.withDefaults(),
		status:  make(map[string]*TargetStatus, len(cfg.Targets)),
		attempt: make(map[string]uint64, len(cfg.Targets)),
	}
}

// Run 阻塞运行直到 ctx 取消。空目标时空转（健康），不退出。
func (r *Runner) Run(ctx context.Context) error {
	if len(r.cfg.Targets) == 0 {
		r.opt.Logf("executor-link: 无目标，空转（健康）")
		<-ctx.Done()
		return nil
	}
	var wg sync.WaitGroup
	for _, t := range r.cfg.Targets {
		wg.Add(1)
		go func(t Target) {
			defer wg.Done()
			r.runTarget(ctx, t)
		}(t)
	}
	wg.Wait()
	return nil
}

// runTarget 是单目标的自愈循环：起链路→断了→退避→再来，直到 ctx 取消。
// 每个目标独立计数、独立退避，互不影响。
func (r *Runner) runTarget(ctx context.Context, t Target) {
	name := t.Name
	for {
		if ctx.Err() != nil {
			r.setState(name, StateIdle, time.Time{}, "")
			return
		}
		r.setState(name, StateStarting, time.Time{}, "")
		ex := r.opt.NewExecutor(t)
		// 链路进程已拉起：进入 running（Run 阻塞至链路断开）。
		r.setState(name, StateRunning, time.Time{}, "")
		start := time.Now()
		err := ex.Run(ctx, t)
		if ctx.Err() != nil {
			// 我们主动取消的：不算失败，安静收场。
			r.setState(name, StateIdle, time.Time{}, "")
			return
		}
		// 跑够 StableFor 视为一次稳定连接，清零退避计数。
		if time.Since(start) >= r.opt.StableFor {
			r.resetAttempt(name)
		}
		r.bumpAttempt(name)
		if err != nil {
			r.setErr(name, err)
		}
		delay, attempt := r.nextBackoff(name)
		r.opt.Logf("executor-link: 目标 %s 链路断开（第 %d 次重连，%.1fs 后）：%v",
			name, attempt, delay.Seconds(), err)
		r.setState(name, StateBackoff, time.Now().Add(delay), r.lastErr(name))
		if !sleepCtx(ctx, delay) {
			r.setState(name, StateIdle, time.Time{}, "")
			return
		}
	}
}

func (r *Runner) nextBackoff(name string) (time.Duration, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	attempt := r.attempt[name]
	bound := float64(r.opt.BaseBackoff) * math.Pow(2, float64(attempt))
	if bound > float64(r.opt.MaxBackoff) || math.IsInf(bound, 1) {
		bound = float64(r.opt.MaxBackoff)
	}
	var d time.Duration
	if bound > 0 {
		d = time.Duration(r.randInt63n(int64(bound)))
	}
	return d, attempt
}

func (r *Runner) randInt63n(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if r.opt.Rand != nil {
		return r.opt.Rand.Int63n(n)
	}
	return rand.Int63n(n)
}

func (r *Runner) bumpAttempt(name string) {
	r.mu.Lock()
	r.attempt[name]++
	r.mu.Unlock()
}

func (r *Runner) resetAttempt(name string) {
	r.mu.Lock()
	r.attempt[name] = 0
	r.mu.Unlock()
}

func (r *Runner) setErr(name string, err error) {
	r.mu.Lock()
	if st := r.status[name]; st != nil {
		st.LastErr = err.Error()
	}
	r.mu.Unlock()
}

func (r *Runner) lastErr(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.status[name]; st != nil {
		return st.LastErr
	}
	return ""
}

func (r *Runner) setState(name string, s State, next time.Time, lastErr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.status[name]
	if st == nil {
		st = &TargetStatus{Name: name, State: StateIdle}
		r.status[name] = st
	}
	st.State = s
	st.NextRetry = next
	st.Attempts = r.attempt[name]
	if s == StateRunning || s == StateStarting {
		st.LastErr = ""
	} else if lastErr != "" {
		st.LastErr = lastErr
	}
}

// Status 返回按 name 排序的运行期快照（空目标返回空切片）。
func (r *Runner) Status() []TargetStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]TargetStatus, 0, len(r.cfg.Targets))
	for _, t := range r.cfg.Targets {
		if st := r.status[t.Name]; st != nil {
			out = append(out, *st)
		} else {
			out = append(out, TargetStatus{Name: t.Name, State: StateIdle})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// sleepCtx 睡 d，ctx 取消则提前返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ---- 生产：ssh 参数拼装（纯函数，可单测，不碰真实 SSH） ----

// sshConnArgs 是 ssh 的连接类选项（不含 -N / -R / 目标）。
func (t Target) sshConnArgs(knownHosts string) []string {
	args := []string{
		"-o", "StrictHostKeyChecking=yes",
		"-o", "ExitOnForwardFailure=yes",
		"-o", fmt.Sprintf("ServerAliveInterval=%d", sshServerAliveInterval),
		"-o", fmt.Sprintf("ServerAliveCountMax=%d", sshServerAliveCountMax),
	}
	if knownHosts != "" {
		args = append(args, "-o", "UserKnownHostsFile="+knownHosts)
	}
	port := t.Port
	if port <= 0 {
		port = DefaultSSHPort
	}
	args = append(args, "-p", strconv.Itoa(port))
	return args
}

// sshDest 是 user@host（user 空回落 root）。
func (t Target) sshDest() string {
	user := t.User
	if user == "" {
		user = DefaultSSHUser
	}
	return user + "@" + t.Host
}

// remoteArg 是一条 -R 参数：bind:remoteport:bind:localport。
func (f Forward) remoteArg() string {
	rb := f.RemoteBind
	if rb == "" {
		rb = "127.0.0.1"
	}
	lb := f.LocalBind
	if lb == "" {
		lb = "127.0.0.1"
	}
	return fmt.Sprintf("-R%s:%d:%s:%d", rb, f.RemotePort, lb, f.LocalPort)
}

// TunnelArgs 返回目标反向隧道的完整 ssh argv：`ssh -N <opts> -R ... user@host`。
func TunnelArgs(t Target, knownHosts string) []string {
	args := []string{"-N"}
	args = append(args, t.sshConnArgs(knownHosts)...)
	for _, f := range t.Forwards {
		args = append(args, f.remoteArg())
	}
	args = append(args, t.sshDest())
	return args
}

// MirrorArgs 返回一条路径镜像的 ssh argv：`ssh <opts> user@host bash -s -- src dst`。
// 脚本正文经 stdin 喂入（见 MirrorScript）。
func MirrorArgs(t Target, knownHosts string, m PathMirror) []string {
	args := []string{}
	args = append(args, t.sshConnArgs(knownHosts)...)
	args = append(args, "-o", "BatchMode=yes", "-o", "ConnectTimeout=8")
	args = append(args, t.sshDest(), "bash", "-s", "--", m.Src, m.Dst)
	return args
}

// MirrorScript 返回喂给远端 `bash -s` 的脚本正文：优先用配置里的 Command，
// 否则用内置 nsenter bind 脚本（$1=src $2=dst）。
func MirrorScript(m PathMirror) string {
	if strings.TrimSpace(m.Command) != "" {
		return m.Command
	}
	return defaultMirrorScript
}

// defaultMirrorScript 与旧 deploy/exec-path-mirror.sh 语义一致：在 bridge serve
// 的 mount namespace 里把 src bind 到 dst，幂等、恢复 /home 原有 ro 加固。
// 参数化（$1=src $2=dst）后不再写死任何主机或路径。
const defaultMirrorScript = `set -u
src=$1
dst=$2
sp=$(pgrep -f 'bridge[[:space:]]serve' | head -1)
if [ -z "$sp" ]; then
  echo "executor-link mirror: bridge serve not running yet"
  exit 0
fi
exec nsenter -t "$sp" -m /bin/bash -s -- "$src" "$dst" <<'EOS'
set -u
src=$1
dst=$2
a=$(stat -c '%d:%i' "$src" 2>/dev/null) || { echo "executor-link mirror: source $src missing"; exit 1; }
b=$(stat -c '%d:%i' "$dst" 2>/dev/null) || b=
if [ -n "$b" ] && [ "$a" = "$b" ]; then
  exit 0
fi
if awk -v m="$dst" '$5==m {found=1} END {exit !found}' /proc/self/mountinfo; then
  umount "$dst" 2>/dev/null || true
fi
home_opts=$(awk '$5=="/home" {print $6; exit}' /proc/self/mountinfo)
was_ro=0
case ",$home_opts," in *,ro,*) was_ro=1 ;; esac
if ! mount -o remount,rw /home 2>/dev/null; then
  echo "executor-link mirror: remount rw /home failed"
  exit 1
fi
mkdir -p "$dst" || { echo "executor-link mirror: mkdir $dst failed"; exit 1; }
chmod 711 /home 2>/dev/null || true
if ! mount --bind "$src" "$dst"; then
  echo "executor-link mirror: bind $src -> $dst failed"
  [ "$was_ro" = 1 ] && mount -o remount,ro /home 2>/dev/null || true
  exit 1
fi
if [ "$was_ro" = 1 ]; then
  mount -o remount,ro /home 2>/dev/null || true
fi
echo "executor-link mirror: $src -> $dst ok (pid=$PPID)"
EOS
`

// sshExecutor 是生产 Executor：先跑一遍路径镜像（幂等），再起 `ssh -N -R` 长
// 连接；连接断开即返回，交由 Runner 退避重连（下一轮会重跑镜像）。
type sshExecutor struct {
	knownHosts string
}

// Run 起一条目标链路，阻塞到链路断开或 ctx 取消。
func (e *sshExecutor) Run(ctx context.Context, t Target) error {
	// 路径镜像：每轮重连前跑一遍，幂等，失败不致命（best-effort）。
	for _, m := range t.PathMirrors {
		if err := runMirror(ctx, t, e.knownHosts, m); err != nil {
			// 镜像失败只记不让整目标失败：隧道仍可建立。
			continue
		}
	}
	args := TunnelArgs(t, e.knownHosts)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func runMirror(ctx context.Context, t Target, knownHosts string, m PathMirror) error {
	cmd := exec.CommandContext(ctx, "ssh", MirrorArgs(t, knownHosts, m)...)
	cmd.Stdin = strings.NewReader(MirrorScript(m))
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
