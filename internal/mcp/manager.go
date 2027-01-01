package mcp

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"yagent/internal/supervise"
)

// Package-level variable is a test seam: reconnect tests must not sleep real backoff (root AGENTS.md §8.3).
var reconnectBackoffBase = 5 * time.Second

const (
	// maxReconnectBackoff is the backoff cap: waiting longer is giving up while still looking like retrying.
	maxReconnectBackoff = 5 * time.Minute
	// Exists in both the assembly layer (config) and here: the config template promise and this fallback must match.
	defaultStartupTimeout = 30 * time.Second
	defaultMaxReconnects  = 3
	defaultMaxTools       = 40
)

// The Manager reads no config and no env vars: they are computed by the assembly layer and passed in (same decision as internal/blueprint).
type ServerConfig struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
	// WorkingDir is the child process working directory ("" = inherit the current process).
	WorkingDir string
	// RequestTimeout is the deadline for a single JSON-RPC request; <=0 lets NewMCPClient fall back to 30s.
	RequestTimeout time.Duration
	// ReadyTimeout is the deadline of a single initialize handshake; <=0 uses ManagerOptions.ReadyTimeout
	// (default = NewMCPClient's 120s). The discovery phase waits up to the client's HandshakeBudget.
	ReadyTimeout time.Duration
	// A server with Enabled=false enters no surface at all; the status line says disabled by config.
	Enabled bool

	// AllowWrite decides whether write tools are registered (default false: writes enter no profile).
	AllowWrite bool
	// ReadOnly is the explicit list of tools that are read-only even without annotations.
	ReadOnly []string
	// Tools is a whitelist when non-empty; Exclude is a blacklist; MaxTools is the per-server tool cap.
	Tools    []string
	Exclude  []string
	MaxTools int
	// Curated is the server tool names already hand-bridged in Go and excluded from dynamic registration.
	Curated map[string]bool
}

type ServerState int

const (
	// StateDisabled: enabled=false in config, not started.
	StateDisabled ServerState = iota
	// StateStarting: process started, initialize / tools/list not finished yet.
	StateStarting
	// StateReady: process alive and the tool list is fetched.
	StateReady
	// StateDegraded: process alive but tools/list returned 0 tools; kept separate from ready so the status line can tell (otherwise it looks like "this server has no tools").
	StateDegraded
	// StateOffline: process gone, reconnecting (or reconnect attempts exhausted).
	StateOffline
)

func (s ServerState) String() string {
	switch s {
	case StateDisabled:
		return "disabled"
	case StateStarting:
		return "starting"
	case StateReady:
		return "ready"
	case StateDegraded:
		return "degraded"
	default:
		return "offline"
	}
}

// starting does not count: reporting something that has not happened as "ready — 0 tools" makes the status line lie, and the status line is the only explanation the user sees.
func (s ServerState) CountsTools() bool { return s == StateReady || s == StateDegraded }

// StatusLines, the panel and events all render from it; no second format may be built elsewhere (one string, three exits, root AGENTS.md §6.4).
type ServerHealth struct {
	Name         string
	State        ServerState
	Error        string
	Attempt      int
	MaxAttempts  int
	Tools        int
	Curated      int
	Instructions string
}

// Ownership wraps it here rather than inside DiscoveredTool: the latter is the wire shape of tools/list, and adding fields would be lying.
type ServerTool struct {
	Server string
	Tool   DiscoveredTool
}

type ManagerOptions struct {
	// StartupTimeout is the bound for discovery (tools/list), not a blocking startup time: Start only spawns, discovery runs in the background.
	StartupTimeout time.Duration
	// ReadyTimeout is the budget of a single initialize handshake (default 120s, see defaultMCPReadyTimeout):
	// it is passed to every server without its own setting, and the discovery bound is the client's HandshakeBudget
	// (attempts x this value + backoff), so the two cannot mismatch.
	ReadyTimeout     time.Duration
	ReconnectBackoff time.Duration
	MaxReconnects    int
	// StatusMaxLines is how many lines the status ledger allows; the rest merge into "+N more servers"; 0 = unlimited.
	StatusMaxLines int
	// The callback is invoked outside the lock and must not block — it runs on the goroutine doing the state transition.
	OnStatusChange func(ServerHealth)
	// Called only when the tool set really changed (including rediscovery after reconnect); the assembly layer uses it to invalidate the BuildExternalSpecs cache.
	OnToolsChanged func()
}

func (o ManagerOptions) withDefaults() ManagerOptions {
	if o.StartupTimeout <= 0 {
		o.StartupTimeout = defaultStartupTimeout
	}
	if o.ReadyTimeout <= 0 {
		// The single-handshake budget belongs to the client (same constant); the Manager only passes it to
		// each server without its own value and waits the client's full HandshakeBudget (including retries).
		o.ReadyTimeout = defaultMCPReadyTimeout
	}
	if o.ReconnectBackoff <= 0 {
		o.ReconnectBackoff = reconnectBackoffBase
	}
	if o.MaxReconnects <= 0 {
		o.MaxReconnects = defaultMaxReconnects
	}
	return o
}

// serverEntry is one server's mutable state. All fields are protected by Manager.mu.
type serverEntry struct {
	cfg   ServerConfig
	state ServerState
	err   string

	client       *MCPClient
	tools        []DiscoveredTool
	instructions string

	attempt      int
	reconnecting bool
	// stopped means the Manager is closed and the reconnect loop must exit.
	stopped bool
}

// No toolspec/tools import: only pure data like DiscoveredTool is emitted; the assembly layer decides what to do with it.
type Manager struct {
	mu      sync.RWMutex
	servers map[string]*serverEntry
	opts    ManagerOptions
	logger  *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	grp    *supervise.Group

	// Closed and replaced on every snapshot change; WaitForReady waits on it instead of polling with sleep.
	changed   chan struct{}
	startOnce sync.Once
	closeOnce sync.Once
}

func NewManager(cfgs []ServerConfig, opts ManagerOptions) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	grp, _ := supervise.New(ctx, "mcp-manager")
	m := &Manager{
		servers: make(map[string]*serverEntry, len(cfgs)),
		opts:    opts.withDefaults(),
		logger:  slog.Default().With("component", "mcp-manager"),
		ctx:     ctx,
		cancel:  cancel,
		grp:     grp,
		changed: make(chan struct{}),
	}
	for _, cfg := range cfgs {
		state := StateStarting
		if !cfg.Enabled {
			state = StateDisabled
		}
		// Duplicate names are rejected by config.validate; not re-checked here (a same-name map write would silently overwrite one config).
		m.servers[cfg.Name] = &serverEntry{cfg: cfg, state: state, attempt: 0}
	}
	return m
}

// Synchronous spawn only and discovery in the background is a hard requirement: app.Init calls Client("codeseek") right after Start returns (the hand-written bridge captures that pointer, one step late is permanently nil), while initialize may take minutes.
func (m *Manager) Start(ctx context.Context) error {
	m.startOnce.Do(func() {
		m.mu.RLock()
		names := make([]string, 0, len(m.servers))
		for name, entry := range m.servers {
			if entry.state != StateDisabled {
				names = append(names, name)
			}
		}
		m.mu.RUnlock()
		sort.Strings(names)

		for _, name := range names {
			m.spawn(name)
		}
		m.logger.Info("mcp manager started", "servers", len(names))
	})
	return nil
}

func (m *Manager) spawn(name string) bool {
	m.mu.RLock()
	entry, ok := m.servers[name]
	m.mu.RUnlock()
	if !ok {
		return false
	}

	client := m.newClient(name)
	if err := client.Start(m.ctx); err != nil {
		m.markOffline(name, err.Error())
		m.scheduleReconnect(name)
		return false
	}

	m.mu.Lock()
	entry.client = client
	if entry.state != StateReady && entry.state != StateDegraded {
		entry.state = StateStarting
	}
	m.mu.Unlock()

	m.grp.Go("mcp/discover-"+name, func(context.Context) {
		m.discover(name, client)
	})
	return true
}

func (m *Manager) newClient(name string) *MCPClient {
	cfg := m.configOf(name)
	// A single server may have its own handshake budget ([codeseek].ready_timeout); otherwise the Manager default is used.
	readyTimeout := cfg.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = m.opts.ReadyTimeout
	}
	client := NewMCPClient(MCPClientConfig{
		BinaryPath:     cfg.Command,
		Args:           cfg.Args,
		WorkingDir:     cfg.WorkingDir,
		Env:            cfg.Env,
		RequestTimeout: cfg.RequestTimeout,
		ReadyTimeout:   readyTimeout,
	})
	client.SetOnListChanged(func() { m.refreshTools(name, client) })
	return client
}

func (m *Manager) configOf(name string) ServerConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e, ok := m.servers[name]; ok {
		return e.cfg
	}
	return ServerConfig{}
}

// Three exits: process dead -> offline + reconnect; process alive but tools/list failed -> degraded (no restart: a server that can tools/call without tools/list is worth keeping); success -> ready.
func (m *Manager) discover(name string, client *MCPClient) {
	// The bound must be the client's own handshake budget (including in-place retries and backoff), not a single ReadyTimeout:
	// waiting shorter would give up while a retry is in progress — the handshake would eventually succeed but nobody would call tools/list,
	// and the status line would stay at starting forever.
	readyCtx, cancelReady := context.WithTimeout(m.ctx, client.HandshakeBudget())
	defer cancelReady()
	if err := client.WaitForReady(readyCtx); err != nil {
		if client.IsAlive() {
			// Stay at starting rather than declare it dead: restarting turns one slow index into N slow indexes.
			m.logger.Warn("mcp server still initializing", "server", name, "error", err)
			return
		}
		m.markOffline(name, err.Error())
		m.scheduleReconnect(name)
		return
	}

	listCtx, cancelList := context.WithTimeout(m.ctx, m.opts.StartupTimeout)
	defer cancelList()
	tools, instructions, err := client.ListTools(listCtx)
	if err != nil {
		if !client.IsAlive() {
			m.markOffline(name, err.Error())
			m.scheduleReconnect(name)
			return
		}
		m.markDegraded(name, client, err.Error())
		return
	}
	m.markConnected(name, client, tools, instructions)
}

// No internal timeout; the bound is the caller's ctx (the assembly path does not wait, see Start): failing to connect is not a Manager error — the status line and Skipped ledger are its exit.
func (m *Manager) WaitForReady(ctx context.Context) error {
	timeoutCtx := ctx

	for {
		m.mu.RLock()
		starting := false
		for _, e := range m.servers {
			if e.state == StateStarting {
				starting = true
				break
			}
		}
		changed := m.changed
		m.mu.RUnlock()
		if !starting {
			return nil
		}

		select {
		case <-changed:
		case <-timeoutCtx.Done():
			m.mu.RLock()
			pending := make([]string, 0, 2)
			for name, e := range m.servers {
				if e.state == StateStarting {
					pending = append(pending, name)
				}
			}
			m.mu.RUnlock()
			sort.Strings(pending)
			return fmt.Errorf("mcp wait timed out, still starting: %s (%w)",
				strings.Join(pending, ", "), ctx.Err())
		}
	}
}

// nil = no such server, or it has no live client right now (reused by the codeseek hand-written bridge).
func (m *Manager) Client(name string) *MCPClient {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e, ok := m.servers[name]; ok {
		return e.client
	}
	return nil
}

// Sorted by server name, then tool name: determinism is a precondition for caches and goldens.
func (m *Manager) DiscoveredTools() []ServerTool {
	m.refreshStates()

	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []ServerTool
	names := make([]string, 0, len(m.servers))
	for name, e := range m.servers {
		if e.state == StateReady || e.state == StateDegraded {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		tools := append([]DiscoveredTool(nil), m.servers[name].tools...)
		sort.SliceStable(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
		for _, t := range tools {
			out = append(out, ServerTool{Server: name, Tool: t})
		}
	}
	return out
}

// A wrong server or tool name returns an error — silently landing on another server is the worst failure shape here.
func (m *Manager) Call(ctx context.Context, server, tool string, args map[string]interface{}) (*ToolCallResult, error) {
	m.mu.RLock()
	entry, ok := m.servers[server]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("unknown MCP server %q", server)
	}
	client := entry.client
	state := entry.state
	reason := entry.err
	m.mu.RUnlock()

	if state != StateReady && state != StateDegraded {
		if reason == "" {
			reason = state.String()
		}
		return nil, fmt.Errorf("MCP server %q is %s: %s", server, state, reason)
	}
	if client == nil {
		return nil, fmt.Errorf("MCP server %q has no live client", server)
	}

	result, err := client.CallTool(ctx, tool, args)
	if err != nil && !client.IsAlive() {
		// The process is gone: switch to offline and start reconnecting at once, so the next call does not hit a dead pipe again.
		m.markOffline(server, "process exited")
	}
	return result, err
}

// Status returns a status snapshot for one server (an unknown name returns StateDisabled plus a reason).
func (m *Manager) Status(name string) ServerHealth {
	m.refreshStates()
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.servers[name]
	if !ok {
		return ServerHealth{Name: name, State: StateDisabled, Error: "not configured"}
	}
	return m.healthOf(e)
}

// Health returns status snapshots for all servers, sorted by name.
func (m *Manager) Health() []ServerHealth {
	m.refreshStates()

	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ServerHealth, 0, len(m.servers))
	for _, e := range m.servers {
		out = append(out, m.healthOf(e))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// healthOf must be called with the lock held.
func (m *Manager) healthOf(e *serverEntry) ServerHealth {
	h := ServerHealth{
		Name:         e.cfg.Name,
		State:        e.state,
		Error:        e.err,
		Attempt:      e.attempt,
		MaxAttempts:  m.opts.MaxReconnects,
		Tools:        len(e.tools),
		Instructions: e.instructions,
	}
	for _, t := range e.tools {
		if e.cfg.Curated[t.Name] {
			h.Curated++
		}
	}
	return h
}

// The single renderer of the status ledger: startup log, /mcp panel and system prompt share the same text (separate renderings would drift; root AGENTS.md §6.4).
func (m *Manager) StatusLines() string {
	return RenderStatusLines(m.Health(), m.opts.StatusMaxLines)
}

// Exported separately so tests and the assembly layer can assert "byte-identical" on the same snapshot; maxLines <= 0 is unlimited, and when truncated a trailing "+N more servers" line is written (truncation must appear in the body).
func RenderStatusLines(health []ServerHealth, maxLines int) string {
	if len(health) == 0 {
		return "mcp: no servers configured"
	}
	var (
		servers, tools, external, curated, offline int
		lines                                      []string
	)
	for i, h := range health {
		servers++
		if h.State == StateOffline {
			offline++
		}
		if h.State.CountsTools() {
			tools += h.Tools
			curated += h.Curated
			external += h.Tools - h.Curated
		}
		if maxLines > 0 && i >= maxLines {
			continue
		}
		lines = append(lines, "  "+FormatServerLine(h))
	}
	header := fmt.Sprintf("mcp: %d servers, %d tools (%d external + %d curated), %d offline",
		servers, tools, external, curated, offline)
	if hidden := len(health) - maxLines; maxLines > 0 && hidden > 0 {
		lines = append(lines, fmt.Sprintf("  +%d more servers", hidden))
	}
	return strings.Join(append([]string{header}, lines...), "\n")
}

// The status ledger and TUI event lines share it — separate renderings would say the same thing two ways (root AGENTS.md §6.4).
func FormatServerLine(h ServerHealth) string {
	switch h.State {
	case StateDisabled:
		return fmt.Sprintf("%s: disabled by config", h.Name)
	case StateOffline:
		return fmt.Sprintf("%s: offline — %s (attempt %d/%d); its %d tools are unavailable this run",
			h.Name, h.Error, h.Attempt, h.MaxAttempts, h.Tools)
	case StateDegraded:
		return fmt.Sprintf("%s: degraded — process alive but tools/list returned nothing", h.Name)
	case StateStarting:
		return fmt.Sprintf("%s: starting — initializing, tools not discovered yet", h.Name)
	default:
		return fmt.Sprintf("%s: ready — %d tools (%d curated, %d external)",
			h.Name, h.Tools, h.Curated, h.Tools-h.Curated)
	}
}

// Unknown -> offline (fail-safe): treating an unknown state as ready would make the UI say "available" while the tools never arrive.
func ServerStateFromString(s string) ServerState {
	switch s {
	case "disabled":
		return StateDisabled
	case "starting":
		return StateStarting
	case "ready":
		return StateReady
	case "degraded":
		return StateDegraded
	default:
		return StateOffline
	}
}

// Close gracefully shuts down all servers and waits for reconnect/connection goroutines to really exit.
func (m *Manager) Close() {
	m.closeOnce.Do(func() {
		m.cancel()
		m.mu.Lock()
		clients := make([]*MCPClient, 0, len(m.servers))
		for _, e := range m.servers {
			e.stopped = true
			if e.client != nil {
				clients = append(clients, e.client)
				e.client = nil
			}
		}
		m.mu.Unlock()

		for _, c := range clients {
			c.Shutdown()
		}
		m.drain()
	})
}

// ForceClose hard-kills each server (--force-quit). Semantics align with MCPClient.ForceShutdown.
func (m *Manager) ForceClose() {
	m.closeOnce.Do(func() {
		m.cancel()
		m.mu.Lock()
		clients := make([]*MCPClient, 0, len(m.servers))
		for _, e := range m.servers {
			e.stopped = true
			if e.client != nil {
				clients = append(clients, e.client)
				e.client = nil
			}
		}
		m.mu.Unlock()

		for _, c := range clients {
			c.ForceShutdown()
		}
		m.drain()
	})
}

func (m *Manager) drain() {
	if leaked := m.grp.Drain(3 * time.Second); len(leaked) > 0 {
		m.logger.Warn("MCP manager 已停止，但仍有 goroutine 在跑", "leases", supervise.LeaseNames(leaked))
	}
}

// All state transitions are assembled under the lock and notify outside it.

// Notify the assembly layer to rebuild dynamic specs only when the diff is non-empty — recomputing a sha256 for an empty diff is pointless.
func (m *Manager) refreshTools(name string, client *MCPClient) {
	ctx, cancel := context.WithTimeout(m.ctx, m.opts.StartupTimeout)
	defer cancel()
	tools, instructions, err := client.ListTools(ctx)
	if err != nil {
		m.logger.Warn("mcp tools/list refresh failed", "server", name, "error", err)
		return
	}

	m.mu.Lock()
	entry, ok := m.servers[name]
	if !ok || entry.client != client {
		m.mu.Unlock()
		return
	}
	before := toolNames(entry.tools)
	entry.tools = tools
	entry.instructions = instructions
	if entry.state == StateReady && len(tools) == 0 {
		entry.state = StateDegraded
	}
	after := toolNames(tools)
	changed := entry.state == StateReady || entry.state == StateDegraded
	health := m.healthOf(entry)
	m.broadcastLocked()
	m.mu.Unlock()

	if !changed {
		return
	}
	m.emitStatus(health)
	if added, removed := diffNames(before, after); len(added) > 0 || len(removed) > 0 {
		m.logger.Info("mcp tool set changed", "server", name, "added", added, "removed", removed)
		if m.opts.OnToolsChanged != nil {
			m.opts.OnToolsChanged()
		}
	}
}

func (m *Manager) markConnected(name string, client *MCPClient, tools []DiscoveredTool, instructions string) {
	m.mu.Lock()
	entry, ok := m.servers[name]
	if !ok || entry.stopped {
		m.mu.Unlock()
		client.ForceShutdown()
		return
	}
	before := toolNames(entry.tools)
	old := entry.client
	entry.client = client
	entry.tools = tools
	entry.instructions = instructions
	entry.err = ""
	entry.attempt = 0
	entry.reconnecting = false
	if len(tools) == 0 {
		entry.state = StateDegraded
	} else {
		entry.state = StateReady
	}
	after := toolNames(tools)
	health := m.healthOf(entry)
	m.broadcastLocked()
	m.mu.Unlock()

	if old != nil && old != client {
		old.ForceShutdown()
	}
	m.emitStatus(health)

	// A list_changed arriving before the connection settles is skipped by the guard in refreshTools (entry.client was still nil); rediscover once here.
	if client.TakeListChangedPending() {
		m.grp.Go("mcp/refresh-"+name, func(context.Context) { m.refreshTools(name, client) })
	}

	if added, removed := diffNames(before, after); len(added) > 0 || len(removed) > 0 {
		m.logger.Info("mcp tool set changed", "server", name, "added", added, "removed", removed)
		if m.opts.OnToolsChanged != nil {
			m.opts.OnToolsChanged()
		}
	}
}

// No process restart (that would loop forever for a server without tools/list), but the status line must say it clearly — silently treating it as ready looks like "this server just has no tools".
func (m *Manager) markDegraded(name string, client *MCPClient, reason string) {
	m.mu.Lock()
	entry, ok := m.servers[name]
	if !ok || entry.stopped || entry.client != client {
		m.mu.Unlock()
		return
	}
	entry.state = StateDegraded
	entry.err = reason
	entry.tools = nil
	health := m.healthOf(entry)
	m.broadcastLocked()
	m.mu.Unlock()
	m.emitStatus(health)
}

// markOffline moves a server to offline (idempotent: when already offline it only updates the reason).
func (m *Manager) markOffline(name, reason string) {
	m.mu.Lock()
	entry, ok := m.servers[name]
	if !ok || entry.stopped {
		m.mu.Unlock()
		return
	}
	if entry.state == StateOffline && entry.err == reason {
		m.mu.Unlock()
		return
	}
	entry.state = StateOffline
	entry.err = reason
	client := entry.client
	entry.client = nil
	health := m.healthOf(entry)
	m.broadcastLocked()
	m.mu.Unlock()

	if client != nil {
		client.ForceShutdown()
	}
	m.emitStatus(health)
}

// No polling: readLoop's EOF already set alive to false, this just looks; when reconnecting is needed a goroutine is started outside the lock (starting it under the lock makes scheduling unpredictable).
func (m *Manager) refreshStates() {
	type dead struct {
		name   string
		client *MCPClient
	}
	var found []dead

	m.mu.RLock()
	for name, e := range m.servers {
		if (e.state == StateReady || e.state == StateDegraded) && e.client != nil && !e.client.IsAlive() {
			found = append(found, dead{name: name, client: e.client})
		}
	}
	m.mu.RUnlock()

	for _, d := range found {
		m.markOffline(d.name, "process exited")
		m.scheduleReconnect(d.name)
	}
}

// scheduleReconnect starts a named reconnect goroutine (only one per server).
func (m *Manager) scheduleReconnect(name string) {
	m.mu.Lock()
	entry, ok := m.servers[name]
	if !ok || entry.stopped || entry.reconnecting || entry.cfg.Command == "" {
		m.mu.Unlock()
		return
	}
	entry.reconnecting = true
	m.mu.Unlock()

	m.grp.Go("mcp/reconnect-"+name, func(context.Context) {
		m.reconnectLoop(name)
	})
}

func (m *Manager) reconnectLoop(name string) {
	backoff := m.opts.ReconnectBackoff
	// base is the first failure's reason: each round appends to it rather than to the previous round's result (otherwise the status line becomes "... (retry 1/3) (retry 2/3)").
	m.mu.RLock()
	entry0, ok := m.servers[name]
	base := ""
	if ok {
		base = entry0.err
	}
	m.mu.RUnlock()

	for attempt := 1; attempt <= m.opts.MaxReconnects; attempt++ {
		m.mu.Lock()
		entry, ok := m.servers[name]
		if !ok || entry.stopped {
			m.mu.Unlock()
			return
		}
		entry.attempt = attempt
		entry.err = fmt.Sprintf("%s (retry %d/%d)", base, attempt, m.opts.MaxReconnects)
		health := m.healthOf(entry)
		m.broadcastLocked()
		m.mu.Unlock()
		m.emitStatus(health)
		m.logger.Info("mcp reconnecting", "server", name, "attempt", attempt, "in", backoff)

		select {
		case <-time.After(backoff):
		case <-m.ctx.Done():
			return
		}
		backoff *= 2
		if backoff > maxReconnectBackoff {
			backoff = maxReconnectBackoff
		}

		if m.tryConnect(name) {
			return
		}
	}

	m.mu.Lock()
	entry, ok := m.servers[name]
	if !ok || entry.stopped {
		m.mu.Unlock()
		return
	}
	entry.reconnecting = false
	entry.err = fmt.Sprintf("gave up after %d attempts: %s", m.opts.MaxReconnects, entry.err)
	entry.state = StateOffline
	health := m.healthOf(entry)
	m.broadcastLocked()
	m.mu.Unlock()
	m.emitStatus(health)
	m.logger.Warn("mcp reconnect gave up", "server", name, "attempts", m.opts.MaxReconnects)
}

// Wait for discovery in place: the reconnect loop needs an answer to "did this round succeed", so discover is not moved to the background like in Start.
func (m *Manager) tryConnect(name string) bool {
	m.mu.RLock()
	entry, ok := m.servers[name]
	stopped := entry != nil && entry.stopped
	m.mu.RUnlock()
	if !ok || stopped {
		return false
	}

	client := m.newClient(name)
	if err := client.Start(m.ctx); err != nil {
		m.logger.Warn("mcp reconnect: start failed", "server", name, "error", err)
		return false
	}
	m.mu.Lock()
	entry.client = client
	m.mu.Unlock()

	if err := m.awaitDiscovery(name, client); err != nil {
		m.logger.Warn("mcp reconnect: discovery failed", "server", name, "error", err)
		client.ForceShutdown()
		return false
	}
	return true
}

// awaitDiscovery is the synchronous version of discover (used by the reconnect loop).
func (m *Manager) awaitDiscovery(name string, client *MCPClient) error {
	// Same bound source as discover: the client's handshake budget (including retries).
	readyCtx, cancelReady := context.WithTimeout(m.ctx, client.HandshakeBudget())
	defer cancelReady()
	if err := client.WaitForReady(readyCtx); err != nil {
		return err
	}
	listCtx, cancelList := context.WithTimeout(m.ctx, m.opts.StartupTimeout)
	defer cancelList()
	tools, instructions, err := client.ListTools(listCtx)
	if err != nil {
		return err
	}
	m.markConnected(name, client, tools, instructions)
	return nil
}

// Must be called with the lock held; closes the current broadcast channel and swaps in a new one.
func (m *Manager) broadcastLocked() {
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *Manager) emitStatus(h ServerHealth) {
	if m.opts.OnStatusChange != nil {
		m.opts.OnStatusChange(h)
	}
}

func toolNames(tools []DiscoveredTool) map[string]bool {
	out := make(map[string]bool, len(tools))
	for _, t := range tools {
		out[t.Name] = true
	}
	return out
}

func diffNames(before, after map[string]bool) (added, removed []string) {
	for name := range after {
		if !before[name] {
			added = append(added, name)
		}
	}
	for name := range before {
		if !after[name] {
			removed = append(removed, name)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

// DefaultMaxToolsPerServer is the default tool cap the assembly layer uses when building ServerConfig.
func DefaultMaxToolsPerServer() int { return defaultMaxTools }
