package browserctl

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"yagent/internal/config"
	"yagent/internal/supervise"
)

const (
	// launchTimeout is the outer wait limit for launching the browser (including a cold Chrome start).
	launchTimeout = 30 * time.Second
	// policyTimeout is the wait limit for installing the browser-side blocking policy.
	policyTimeout = 15 * time.Second
	// readyTimeout / readyPoll: the upstream launch returns right after spawning, while Chrome's
	// debug port binds a bit later, so the first command always races and fails (seen in real E2E runs).
	readyTimeout = 20 * time.Second
	readyPoll    = 300 * time.Millisecond
	// portScanRange is the number of ports tried from cdp_port_base.
	portScanRange = 100
)

// chromeProc records a browser instance we started ourselves. Shared at process level:
// several delegated workspaces reuse one Chrome, but each has its own .browser-control/ directory.
type chromeProc struct {
	cdpURL   string
	port     int
	ownerDir string
	attached bool // attach mode: not started by us, so we are not responsible for closing it
	ready    bool // the CDP endpoint has been confirmed alive (avoids re-probing on every Acquire)
}

type Manager struct {
	cfg    Config
	spawn  Spawner
	policy *Policy

	// readyTimeout is the limit for waiting on the CDP endpoint; an Option overrides it for unit tests.
	readyTimeout time.Duration

	mu             sync.Mutex
	probed         bool
	bin            string
	avail          bool
	reason         string
	chrome         *chromeProc
	lastUse        time.Time
	sweeperStarted bool
	stopCh         chan struct{}
	stopOnce       sync.Once
	// grp owns the reaper goroutine. Close used to only close stopCh and never join - so nothing knew the reaper
	// was still running at exit, and nobody could tell whether it had already done the last stopChrome.
	grp *supervise.Group
}

// Option overrides the process executor (tests inject a fake Spawner).
type Option func(*Manager)

func WithSpawner(s Spawner) Option { return func(m *Manager) { m.spawn = s } }

// WithReadyTimeout shortens the wait for the CDP endpoint (tests only).
func WithReadyTimeout(d time.Duration) Option {
	return func(m *Manager) {
		if d > 0 {
			m.readyTimeout = d
		}
	}
}

func NewManager(cfg Config, opts ...Option) *Manager {
	grp, _ := supervise.New(context.Background(), "browserctl")
	m := &Manager{
		cfg:          cfg,
		spawn:        NewSpawner(),
		policy:       NewPolicy(cfg.AllowedDomains, cfg.DeniedDomains),
		stopCh:       make(chan struct{}),
		readyTimeout: readyTimeout,
		grp:          grp,
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

func (m *Manager) Config() Config  { return m.cfg }
func (m *Manager) Policy() *Policy { return m.policy }

// Probe resolves the binary and checks the version without launching the browser. The result is cached and repeatable.
func (m *Manager) Probe() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.probeLocked()
}

func (m *Manager) probeLocked() (bool, string) {
	if m.probed {
		return m.avail, m.reason
	}
	m.probed = true

	if !m.cfg.Enabled {
		m.avail, m.reason = false, "配置中 [browser] enabled = false"
		return m.avail, m.reason
	}

	path, err := ResolveBinaryPath(m.cfg.BinaryPath)
	if err != nil {
		m.avail, m.reason = false, err.Error()
		return m.avail, m.reason
	}
	m.bin = path
	m.avail, m.reason = true, ""
	slog.Info("browser-control 就绪", "path", path)
	return m.avail, m.reason
}

// Acquire takes a workspace session for one delegation, launching the browser if needed.
func (m *Manager) Acquire(ctx context.Context, delegationID string) (Runner, error) {
	if ok, reason := m.Probe(); !ok {
		return nil, fmt.Errorf("浏览器能力不可用：%s", reason)
	}

	dir := m.WorkspaceDir(delegationID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建浏览器工作区失败: %w", err)
	}

	cdpURL, err := m.ensureChrome(ctx, dir)
	if err != nil {
		return nil, err
	}
	m.touch()

	return &Session{mgr: m, dir: dir, env: m.sessionEnv(cdpURL)}, nil
}

// WorkspaceDir returns a delegation's workspace directory (.browser-control lives under it).
func (m *Manager) WorkspaceDir(delegationID string) string {
	return filepath.Join(m.workspaceRoot(), SanitizeDelegationID(delegationID))
}

func (m *Manager) workspaceRoot() string {
	if m.cfg.WorkspaceRoot != "" {
		return m.cfg.WorkspaceRoot
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "yagent-browser")
	}
	return filepath.Join(home, ".yagent", "data", "browser")
}

// profileDir returns the absolute path of the shared Chrome profile: an explicit [browser] profile_dir wins,
// otherwise the default shared directory - login state is reused across tasks because of it, or every delegation would log in again.
//
// The default path must be outside workspaceRoot: CleanupExpiredWorkspaces / ReapStale delete subdirectories
// under workspaceRoot by TTL, so a profile inside it would be swept away with the login state.
func (m *Manager) profileDir() (string, error) {
	if m.cfg.ProfileDir != "" {
		if !filepath.IsAbs(m.cfg.ProfileDir) {
			return "", fmt.Errorf("[browser] profile_dir 必须是绝对路径，当前为 %q", m.cfg.ProfileDir)
		}
		return m.cfg.ProfileDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "yagent-browser-profile"), nil
	}
	return filepath.Join(home, ".yagent", "data", "browser-profile"), nil
}

// ensureChrome returns a usable CDP endpoint: an attach config wins, else an already started instance is reused, and only then a new one is started.
// The lock is held throughout: the browser must be launched only once, and concurrent delegations queue to reuse the same instance.
func (m *Manager) ensureChrome(ctx context.Context, workspaceDir string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.chrome != nil {
		if err := m.makeReadyLocked(ctx, m.chrome, workspaceDir); err != nil {
			return "", err
		}
		return m.chrome.cdpURL, nil
	}

	if m.cfg.CDPURL != "" || strings.EqualFold(m.cfg.Mode, ModeAttach) {
		if m.cfg.CDPURL == "" {
			return "", fmt.Errorf("[browser] mode = \"attach\" 需要同时配置 cdp_url")
		}
		proc := &chromeProc{cdpURL: m.cfg.CDPURL, ownerDir: workspaceDir, attached: true}
		if err := m.makeReadyLocked(ctx, proc, workspaceDir); err != nil {
			return "", fmt.Errorf("连接既有浏览器失败：%w", err)
		}
		m.chrome = proc
		return proc.cdpURL, nil
	}

	port, err := findFreePort(m.cfg.CDPPortBase)
	if err != nil {
		return "", err
	}

	// Upstream hardcodes --user-data-dir to `.browser-control/profile` (no override flag), so reusing the login
	// state across tasks is only possible by symlinking that directory to the shared profile ([browser] profile_dir,
	// or the default shared directory when empty). Attach mode has already returned above and never reaches here.
	if err := m.linkProfileLocked(workspaceDir); err != nil {
		return "", err
	}

	args := []string{"launch", "about:blank", "--port", strconv.Itoa(port)}
	if !strings.EqualFold(m.cfg.Mode, ModeHeadful) {
		args = append(args, "--headless")
	}

	out, err := m.spawn.Spawn(ctx, SpawnOpts{
		Name:    m.bin,
		Args:    args,
		Dir:     workspaceDir,
		Env:     m.sessionEnv(""), // at launch time there is no endpoint yet; --port names it
		Timeout: launchTimeout,
	})
	if err != nil {
		return "", fmt.Errorf("启动浏览器失败: %w", err)
	}
	if out.ExitCode != 0 {
		return "", fmt.Errorf("启动浏览器失败（exit %d）：%s", out.ExitCode,
			Clip(strings.TrimSpace(out.Stderr+out.Stdout), 400))
	}

	cdpURL := parseCDPURL(out.Stdout)
	if cdpURL == "" {
		return "", fmt.Errorf("launch 未返回 BROWSER_CONTROL_CDP_URL，输出：%s", Clip(out.Stdout, 200))
	}

	proc := &chromeProc{cdpURL: cdpURL, port: port, ownerDir: workspaceDir}
	if err := m.makeReadyLocked(ctx, proc, workspaceDir); err != nil {
		return "", err
	}
	m.chrome = proc
	m.startSweeperLocked()
	slog.Info("已启动浏览器", "cdp", cdpURL, "port", port, "workspace", workspaceDir)
	return cdpURL, nil
}

// makeReadyLocked installs the browser-side policy once, after confirming the endpoint is alive. Idempotent via the ready flag.
// Must be called while holding m.mu.
func (m *Manager) makeReadyLocked(ctx context.Context, proc *chromeProc, workspaceDir string) error {
	if proc.ready {
		return nil
	}
	env := m.sessionEnv(proc.cdpURL)
	if err := m.waitEndpointLocked(ctx, workspaceDir, env); err != nil {
		return err
	}
	proc.ready = true
	m.installPolicyLocked(ctx, workspaceDir, env)
	return nil
}

// waitEndpointLocked polls `status` until the CDP endpoint answers.
// The upstream launch only spawns and does not wait; a cold Chrome start and the first profile creation take
// time, and without waiting the first command reports "DevToolsActivePort not found".
func (m *Manager) waitEndpointLocked(ctx context.Context, dir string, env []string) error {
	deadline := time.Now().Add(m.readyTimeout)
	var last SpawnOutput
	var lastErr error
	for {
		out, err := m.spawn.Spawn(ctx, SpawnOpts{
			Name:    m.bin,
			Args:    []string{"status"},
			Dir:     dir,
			Env:     env,
			Timeout: 5 * time.Second,
		})
		if err == nil && out.ExitCode == 0 {
			return nil
		}
		last, lastErr = out, err
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(readyPoll):
		}
	}

	reason := strings.TrimSpace(last.Stderr + " " + last.Stdout)
	if lastErr != nil {
		reason = lastErr.Error()
	}
	return fmt.Errorf("浏览器 CDP 端点在 %s 内未就绪：%s", m.readyTimeout, Clip(reason, 300))
}

// linkProfileLocked points upstream's hardcoded `.browser-control/profile` at the shared profile directory,
// so the login state is reused across tasks. It applies to the default too (empty profile_dir) - a fresh profile per
// workspace would mean logging in again on every delegation.
//
// Precondition: a shared profile allows only one Chrome to use it at a time. This Manager starts at most one
// Chrome (ensureChrome reuses m.chrome under the lock), and attach mode returns in an earlier branch, so it never gets here.
// Must be called while holding m.mu.
func (m *Manager) linkProfileLocked(workspaceDir string) error {
	shared, err := m.profileDir()
	if err != nil {
		return err
	}
	explicit := m.cfg.ProfileDir != ""
	if err := os.MkdirAll(shared, 0o700); err != nil {
		return fmt.Errorf("创建 profile 目录失败: %w", err)
	}

	stateDir := filepath.Join(workspaceDir, ".browser-control")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("创建浏览器状态目录失败: %w", err)
	}
	link := filepath.Join(stateDir, "profile")

	if dest, err := os.Readlink(link); err == nil {
		if dest == shared {
			return nil
		}
		if err := os.Remove(link); err != nil {
			return fmt.Errorf("替换 profile symlink 失败: %w", err)
		}
	} else if info, err := os.Lstat(link); err == nil {
		// Older versions kept a real profile directory per workspace, which may hold the user's cookies from
		// last time: migrate it into the shared directory rather than deleting it. If the migration fails (or the
		// thing is not a directory) keep the local copy working - never delete user data, and never block browser startup.
		if !info.IsDir() || !takeOverWorkspaceProfile(link, shared) {
			slog.Warn("共享 profile 无法接管该工作区的独立 profile，继续使用工作区本地副本",
				"path", link, "profile_dir", shared)
			return nil
		}
	}

	if err := os.Symlink(shared, link); err != nil {
		if explicit {
			return fmt.Errorf("链接 profile_dir 失败: %w", err)
		}
		// Default path: when symlink permission is unavailable (common on Windows) it degrades to a per-workspace
		// profile rather than making the browser unusable.
		slog.Warn("共享 profile symlink 创建失败，本次委派使用工作区独立 profile",
			"path", link, "profile_dir", shared, "error", err)
		return nil
	}
	slog.Info("浏览器登录态 profile 已共享", "profile_dir", shared)
	return nil
}

// takeOverWorkspaceProfile migrates the old version's real profile directory in the workspace into the shared path.
// It only takes over an empty shared directory: a non-empty one means another delegation is using it.
//
// It does os.Remove then os.Rename instead of a plain rename: on macOS rename of a directory over any
// existing directory fails (EEXIST, even for an empty one) while Linux allows it - the two-step form works on both.
// It returns true when the link path is free and a symlink can be created.
func takeOverWorkspaceProfile(link, shared string) bool {
	if entries, err := os.ReadDir(shared); err != nil || len(entries) > 0 {
		return false
	}
	if err := os.Remove(shared); err != nil {
		return false
	}
	if err := os.Rename(link, shared); err != nil {
		// The shared directory must be recreated even when the migration fails: it was just emptied, and leaving it
		// absent would make the next Acquire's check ("the shared directory is empty") depend on a mkdir.
		if err := os.MkdirAll(shared, 0o700); err != nil {
			slog.Warn("恢复共享 profile 目录失败", "profile_dir", shared, "error", err)
		}
		return false
	}
	return true
}

// installPolicyLocked makes the browser itself block local file and intranet requests (argument validation cannot stop in-page navigation).
// Failures are only logged at Debug: whether upstream's setting persists across targets/navigation is unverified, and CheckURL is still the main line.
func (m *Manager) installPolicyLocked(ctx context.Context, dir string, env []string) {
	payload, err := m.policy.BlockedURLsPayload()
	if err != nil || payload == "" {
		return
	}
	out, err := m.spawn.Spawn(ctx, SpawnOpts{
		Name:    m.bin,
		Args:    []string{"cdp", "Network.setBlockedURLs", payload},
		Dir:     dir,
		Env:     env,
		Timeout: policyTimeout,
	})
	if err != nil || out.ExitCode != 0 {
		slog.Debug("浏览器侧 URL 阻断策略装载失败，退回参数级校验", "error", err, "exit", out.ExitCode)
		return
	}
	slog.Debug("浏览器侧 URL 阻断策略已装载", "blocked", payload)
}

// Close stops the browser it started and the idle reaper goroutine. Called by Yagent.Close().
func (m *Manager) Close(ctx context.Context) error {
	m.stopOnce.Do(func() { close(m.stopCh) })
	err := m.stopChrome(ctx, "shutdown")
	// After stopCh is closed the reaper exits within at most one ticker period; this waits for it, reporting the name if it does not.
	if leaked := m.grp.Drain(2 * time.Second); len(leaked) > 0 {
		slog.Warn("浏览器回收协程未退出", "leases", leaked)
	}
	return err
}

// stopChrome closes the browser we started. Repeatable: if the idle reaper closed it and it starts again,
// the reaper is still running and keeps watching the new instance.
func (m *Manager) stopChrome(ctx context.Context, reason string) error {
	m.mu.Lock()
	chrome := m.chrome
	m.chrome = nil
	m.mu.Unlock()

	if chrome == nil || chrome.attached {
		// attach mode is the user's own browser, which we must never close
		return nil
	}
	bin := m.binary()
	if bin == "" {
		return nil
	}
	out, err := m.spawn.Spawn(ctx, SpawnOpts{
		Name:    bin,
		Args:    []string{"stop"},
		Dir:     chrome.ownerDir,
		Env:     m.sessionEnv(chrome.cdpURL),
		Timeout: launchTimeout,
	})
	if err != nil {
		return fmt.Errorf("停止浏览器失败: %w", err)
	}
	slog.Info("已停止 browser-control 启动的 Chrome",
		"reason", reason, "exit", out.ExitCode, "owner", chrome.ownerDir)
	return nil
}

// ReapStale reaps a browser instance left over from a previous crash.
// Ownership is checked by the upstream stop (the command line must contain --remote-debugging-port and the
// user-data-dir must match), so the user's own Chrome is never killed by mistake.
func (m *Manager) ReapStale(ctx context.Context) {
	if runtime.GOOS == "windows" {
		return
	}
	bin := m.binary()
	root := m.workspaceRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		pidPath := filepath.Join(dir, ".browser-control", "chrome.pid")
		data, err := os.ReadFile(pidPath)
		if err != nil {
			continue
		}
		pid := strings.TrimSpace(string(data))
		if pid == "" {
			continue
		}
		// A record for a dead pid needs no binary to clean up; only a live instance that we started needs a stop
		if !pidAlive(pid) {
			_ = os.Remove(pidPath)
			continue
		}
		if bin == "" {
			continue
		}
		out, err := m.spawn.Spawn(ctx, SpawnOpts{
			Name:    bin,
			Args:    []string{"stop"},
			Dir:     dir,
			Timeout: launchTimeout,
		})
		if err == nil && out.ExitCode == 0 {
			slog.Info("已回收遗留的浏览器实例", "workspace", e.Name(), "pid", pid)
		}
	}
}

// CleanupExpiredWorkspaces deletes workspaces older than WorkspaceTTL (including traces and screenshot output).
func (m *Manager) CleanupExpiredWorkspaces() {
	if m.cfg.WorkspaceTTL <= 0 {
		return
	}
	root := m.workspaceRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if time.Since(info.ModTime()) < m.cfg.WorkspaceTTL {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err == nil {
			slog.Info("已清理过期浏览器工作区", "workspace", e.Name(), "mtime", info.ModTime())
		}
	}
}

// startSweeperLocked starts the lazy reaper: the browser is closed after IdleTTL of inactivity.
// Must be called while holding m.mu. The period is deliberately minutes-scale - the exact moment of
// reclamation hardly matters, only that orphan Chromes do not linger.
func (m *Manager) startSweeperLocked() {
	if m.sweeperStarted {
		return
	}
	m.sweeperStarted = true

	m.grp.Go("browserctl/idle-sweeper", func(context.Context) {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-m.stopCh:
				return
			case <-ticker.C:
				m.mu.Lock()
				hasChrome := m.chrome != nil
				lastUse := m.lastUse
				ttl := m.cfg.IdleTTL
				m.mu.Unlock()
				if !hasChrome || ttl <= 0 || lastUse.IsZero() {
					continue
				}
				if time.Since(lastUse) >= ttl {
					if err := m.stopChrome(context.Background(), "idle"); err != nil {
						slog.Warn("空闲回收浏览器失败", "error", err)
					} else {
						slog.Info("浏览器空闲超时，已关闭", "idle_ttl", ttl)
					}
				}
			}
		}
	})
}

func (m *Manager) touch() {
	m.mu.Lock()
	m.lastUse = time.Now()
	m.mu.Unlock()
}

func (m *Manager) binary() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bin
}

func (m *Manager) spawnOpts(command string, args []string, dir string, env []string) SpawnOpts {
	return SpawnOpts{
		Name:    m.binary(),
		Args:    append([]string{command}, args...),
		Dir:     dir,
		Env:     env,
		Timeout: m.commandTimeout(),
	}
}

// sessionEnv builds the environment injected into the CLI.
// The CDP endpoint must be given explicitly: with no CDP variable upstream scans 9222/9223,
// and would connect to the user's own debugging browser or another yagent task's page.
func (m *Manager) sessionEnv(cdpURL string) []string {
	env := append([]string{}, os.Environ()...)
	if cdpURL != "" {
		env = append(env, "BROWSER_CONTROL_CDP_URL="+cdpURL)
	}
	env = append(env, "BROWSER_CONTROL_TIMEOUT="+strconv.Itoa(int(m.cliTimeout().Seconds())))
	if m.cfg.ChromePath != "" {
		env = append(env, "BROWSER_CONTROL_CHROME="+m.cfg.ChromePath)
	}
	if os.Getenv("YAGENT_BROWSER_DEBUG") != "" {
		env = append(env, "BROWSER_CONTROL_DEBUG=1")
	}
	return env
}

// cliTimeout is the inner CDP timeout handed to upstream.
// Upstream defaults to 15s; without raising it `wait load 60` fails at 15s. The lower bound shares a constant with the config layer.
func (m *Manager) cliTimeout() time.Duration {
	if m.cfg.CDPTimeout < config.MinBrowserCDPTimeout {
		return config.MinBrowserCDPTimeout
	}
	return m.cfg.CDPTimeout
}

// commandTimeout is the outer timeout and must exceed the inner one, or the inner layer takes over the verdict
// - the model would only see "command timed out" and never the real reason from upstream.
func (m *Manager) commandTimeout() time.Duration {
	if min := m.cliTimeout() + 10*time.Second; m.cfg.CommandTimeout < min {
		return min
	}
	return m.cfg.CommandTimeout
}

// findFreePort looks for a bindable port starting at base.
// 9222/9223 are deliberately skipped: upstream scans those two when no CDP environment variable is set.
func findFreePort(base int) (int, error) {
	for p := base; p < base+portScanRange; p++ {
		if p == 9222 || p == 9223 {
			continue
		}
		if portFree(p) {
			return p, nil
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("找不到可用端口: %w", err)
	}
	defer ln.Close()
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		return addr.Port, nil
	}
	return 0, fmt.Errorf("找不到可用端口")
}

func portFree(port int) bool {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// parseCDPURL takes the endpoint from launch output (upstream always prints BROWSER_CONTROL_CDP_URL=http://...).
func parseCDPURL(stdout string) string {
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "BROWSER_CONTROL_CDP_URL="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// pidAlive reports whether a pid is alive (signal 0 probe).
func pidAlive(pid string) bool {
	n, err := strconv.Atoi(pid)
	if err != nil || n <= 0 {
		return false
	}
	proc, err := os.FindProcess(n)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}
