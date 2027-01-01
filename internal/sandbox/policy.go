// Package sandbox compiles a mechanism-independent permission intent (Policy) into an OS-level sandbox prefix
// for both platforms: on macOS it generates SBPL for /usr/bin/sandbox-exec (seatbelt.go); on Linux it re-execs
// via __sandbox_exec (currently a mock, see linux_mock.go). Design doc: docs/sandbox-implementation-design.md.
//
// Three invariants (read before changing code):
//   - fail-closed: a failing probe or a failed policy compile always returns an error, never a silent downgrade; the only
//     downgrade gate is [tools.sandbox] min_tier = "none", and config-side SetGlobalSandbox already logs a slog.Warn;
//   - Wrap rewrites only cmd.Path / cmd.Args / cmd.Env: process group (Setpgid), cancel (Cancel),
//     WaitDelay, Dir, Stdout/Stderr are not touched at all — those behaviours are pinned by existing regression gates;
//   - env scrubbing is independent of enabled: disabling the sandbox does not mean handing API keys to bash -c (§7.2).
//
// This file (policy.go) carries no build tag: Policy and the path tables are the single source of truth shared by
// both platforms; only the platform implementations (seatbelt.go / linux_mock.go) are platform-specific.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"yagent/internal/config"
)

const (
	// HelperArg is the hidden subcommand name for the Linux-side re-exec (the main.go seam recognizes it).
	// The constant lives in an untagged file so main.go can reference it on every platform.
	HelperArg = "__sandbox_exec"

	// SpecEnv is the env var name by which the parent hands the serialized policy to the helper.
	SpecEnv = "YAGENT_SANDBOX_SPEC"

	// ProfileWorkspaceWrite is the default profile: workspace and tmp are writable, everything else read-only.
	ProfileWorkspaceWrite = "workspace-write"
	// ProfileReadOnly leaves the write whitelist empty (the workspace is not writable either).
	ProfileReadOnly = "read-only"
)

// Tier is the isolation tier: TierOS means the kernel / OS enforced policy is actually active.
type Tier string

const (
	// TierOS is the only tier that has a boundary.
	TierOS Tier = "os"
	// TierNone means there is no OS boundary — accepted only with min_tier = "none".
	TierNone Tier = "none"
)

// Policy is a mechanism-independent permission intent (§3).
//
// The same struct is compiled into two very different things: SBPL (last-match-wins, with real deny) and
// Landlock (pure allow-list, no deny) — the semantic gap is closed by Normalize's hard intersection check.
type Policy struct {
	Profile   string // workspace-write | read-only
	Workspace string
	FSRead    []string
	FSWrite   []string
	Deny      []string
	Network   bool
}

// Default path tables (the single source of truth for DefaultPolicy). Kept as package-level variables because both
// platforms, both profiles and the tests share the same table; scattering copies would mean five copies drifting apart.
var (
	// System read-only set: any shell tool needs to read these. Paths missing on Linux (/System, /Library)
	// are filtered out by pathExists without error — one table serves both platforms.
	defaultSystemReadPaths = []string{
		"/usr", "/bin", "/sbin", "/etc", "/lib", "/lib64", "/opt",
		"/System", "/Library", "/private/etc",
	}
	// Runtime prefixes: python3 / git on darwin often live in /opt/homebrew, /usr/local is the other spot.
	defaultRuntimePrefixes = []string{"/usr/local", "/opt/homebrew"}
	// Toolchain caches ($HOME relative, added to both FSRead and FSWrite): go build / pip install --user /
	// npm need to write here. Must be exact subpaths — $HOME would allow ~/.ssh through too.
	defaultToolchainCaches = []string{
		"go", ".cache", ".cargo", ".rustup", ".npm", ".local", ".pyenv", ".nvm",
	}
	// Single read-only files: git commit needs ~/.gitconfig (deliberately not ~/.git-credentials).
	defaultReadOnlyFiles = []string{".gitconfig"}
	// Default sensitive set ($HOME relative, goes into Deny): Seatbelt denies them explicitly; on Linux the only
	// way to express it is "not in the whitelist". ~/.yagent holds both the PTC runner and the config with API keys.
	defaultSensitivePaths = []string{
		".ssh", ".aws", ".gnupg", ".yagent", ".netrc", ".npmrc", ".pypirc",
		".kube", ".docker/config.json", ".config/gh",
	}
	// Writable temp dirs: two more conventional locations besides os.TempDir() (added only if they exist).
	defaultTempWritePaths = []string{"/tmp", "/var/tmp"}
)

// DefaultPolicy builds a workspace-write policy from the default path tables.
//
// The default sets are filtered with os.Stat (so one table works on both platforms), but Workspace is not —
// the caller said so; a missing Workdir should be reported by Normalize, not silently dropped.
func DefaultPolicy(workspace string) Policy {
	home := os.Getenv("HOME")

	read := make([]string, 0, len(defaultSystemReadPaths)+len(defaultRuntimePrefixes)+len(defaultToolchainCaches)+4)
	for _, p := range defaultSystemReadPaths {
		if pathExists(p) {
			read = append(read, p)
		}
	}
	for _, p := range defaultRuntimePrefixes {
		if pathExists(p) {
			read = append(read, p)
		}
	}
	caches := existingHomePaths(home, defaultToolchainCaches)
	read = append(read, caches...)
	for _, rel := range defaultReadOnlyFiles {
		if p := homeJoin(home, rel); pathExists(p) {
			read = append(read, p)
		}
	}
	if workspace != "" {
		read = append(read, workspace)
	}

	write := make([]string, 0, len(caches)+4)
	if workspace != "" {
		write = append(write, workspace)
	}
	// os.TempDir() is not filtered: the process is using it, so it must be writable.
	write = append(write, os.TempDir())
	for _, p := range defaultTempWritePaths {
		if pathExists(p) {
			write = append(write, p)
		}
	}
	write = append(write, caches...)

	return Policy{
		Profile:   ProfileWorkspaceWrite,
		Workspace: workspace,
		FSRead:    read,
		FSWrite:   write,
		Deny:      existingHomePaths(home, defaultSensitivePaths),
		Network:   false,
	}
}

// Normalize turns Policy into a directly compilable form: expand ~ and relative paths, dedupe and sort,
// normalize empty slices to nil, and hard-check FSRead/FSWrite against Deny.
//
// Order is fixed here rather than left to each compiler: the compiled artifact (SBPL) must be byte-stable,
// which is what the golden tests pin.
func (p *Policy) Normalize() error {
	if strings.TrimSpace(p.Workspace) == "" {
		return errors.New("sandbox: Policy.Workspace 为空 —— 不知道该把哪个目录放行为工作区，不猜")
	}
	p.Workspace = filepath.Clean(p.Workspace)

	var err error
	if p.FSRead, err = normalizePolicyPaths("FSRead", p.Workspace, p.FSRead); err != nil {
		return err
	}
	if p.FSWrite, err = normalizePolicyPaths("FSWrite", p.Workspace, p.FSWrite); err != nil {
		return err
	}
	if p.Deny, err = normalizePolicyPaths("Deny", p.Workspace, p.Deny); err != nil {
		return err
	}
	return checkDenyIntersection(*p)
}

// PolicyForWorkspace builds the run_bash policy from the default tables + [tools.sandbox].
// Explicitly configured paths get an existence check here (a typo must error, not be silently ignored).
func PolicyForWorkspace(workspace string) (Policy, error) {
	return applySandboxConfig(DefaultPolicy(workspace), workspace)
}

// PolicyForPTC builds the PTC runner policy from the default tables + [tools.sandbox].
//
// runnerPath is the runner itself (ptc.RunnerPath()): python must read it, so its directory must be in
// FSRead — ~/.yagent/bin in production, the repo's dist/bin under go test. Pass empty to fall back to the default,
// because only the caller knows where the runner is; policy cannot guess it.
//
// Two essential differences from PolicyForWorkspace:
//   - FSWrite is reset to workDir + os.TempDir(): the runner must not write the workspace or toolchain caches;
//     it only needs its own /tmp/ptc/u<euid>/<projectID> directory (§7.3);
//   - FSRead adds the python prefix, workDir and rootDir two levels up (the runner reads scripts and state files;
//     tests redirect rootDir to TempDir, so /tmp/ptc cannot be hardcoded), plus the runner's directory.
//     Deliberately excludes ~/.yagent/config — API keys live there, and Deny's ~/.yagent only denies writes;
//     reads are protected by "not in the FSRead whitelist".
func PolicyForPTC(workspace, pythonPath, workDir, runnerPath string) (Policy, error) {
	if strings.TrimSpace(pythonPath) == "" || strings.TrimSpace(workDir) == "" {
		return Policy{}, fmt.Errorf("sandbox: PolicyForPTC 需要 pythonPath 与 workDir（当前 pythonPath=%q workDir=%q）", pythonPath, workDir)
	}
	pol := DefaultPolicy(workspace)

	pol.FSWrite = []string{workDir, os.TempDir()}

	pol.FSRead = append(pol.FSRead, filepath.Dir(pythonPath))
	if rp := strings.TrimSpace(runnerPath); rp != "" {
		pol.FSRead = append(pol.FSRead, filepath.Dir(rp))
	} else if home := os.Getenv("HOME"); home != "" {
		if binDir := filepath.Join(home, ".yagent", "bin"); pathExists(binDir) {
			pol.FSRead = append(pol.FSRead, binDir)
		}
	}
	pol.FSRead = append(pol.FSRead, workDir)
	// workDir = <rootDir>/u<euid>/<projectID>, so two levels up is rootDir.
	if rootDir := filepath.Dir(filepath.Dir(filepath.Clean(workDir))); pathExists(rootDir) {
		pol.FSRead = append(pol.FSRead, rootDir)
	}

	return applySandboxConfig(pol, workspace)
}

// applySandboxConfig overlays the explicit [tools.sandbox] config onto the constructed default policy:
// zero FSWrite per profile, append the three explicit path groups (with existence checks), set Network, then Normalize.
func applySandboxConfig(pol Policy, workspace string) (Policy, error) {
	g := config.GlobalSandbox()
	pol.Profile = g.Profile
	if g.Profile == config.SandboxProfileReadOnly {
		pol.FSWrite = nil
	}
	// Explicit paths are appended even under read-only: what the user wrote is what they want.
	read, err := expandExplicitPaths("extra_read_paths", g.ExtraReadPaths, workspace)
	if err != nil {
		return Policy{}, err
	}
	pol.FSRead = append(pol.FSRead, read...)

	write, err := expandExplicitPaths("extra_write_paths", g.ExtraWritePaths, workspace)
	if err != nil {
		return Policy{}, err
	}
	pol.FSWrite = append(pol.FSWrite, write...)

	deny, err := expandExplicitPaths("deny_paths", g.DenyPaths, workspace)
	if err != nil {
		return Policy{}, err
	}
	pol.Deny = append(pol.Deny, deny...)

	pol.Network = g.Network

	if err := pol.Normalize(); err != nil {
		return Policy{}, fmt.Errorf("沙箱策略装配失败（去 [tools.sandbox] 的 extra_read_paths / extra_write_paths / deny_paths 核对冲突）: %w", err)
	}
	return pol, nil
}

// expandExplicitPaths expands and validates user-written paths. The default set may skip missing paths,
// but a typo in an explicit path must error — otherwise the user thinks something is allowed when nothing is.
func expandExplicitPaths(key string, in []string, workspace string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		p, err := expandPolicyPath(raw, workspace)
		if err != nil {
			return nil, fmt.Errorf("[tools.sandbox] %s 里的路径 %q 无法展开: %w", key, raw, err)
		}
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("[tools.sandbox] %s 里的路径 %q（展开为 %s）不存在: %w", key, raw, p, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// normalizePolicyPaths expands each item, dedupes and sorts; an empty result becomes nil.
func normalizePolicyPaths(field, workspace string, in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		p, err := expandPolicyPath(raw, workspace)
		if err != nil {
			return nil, fmt.Errorf("sandbox: Policy.%s 里的路径 %q 无法展开: %w", field, raw, err)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// expandPolicyPath expands ~ (using $HOME, not the passwd database: the policy follows the process's HOME,
// otherwise a test redirecting HOME would not work) and relative paths (resolved against Workspace), then cleans.
func expandPolicyPath(raw, workspace string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("路径为空")
	}
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		home := os.Getenv("HOME")
		if home == "" {
			return "", errors.New("无法展开 ~：HOME 环境变量为空")
		}
		p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
	case !filepath.IsAbs(p):
		p = filepath.Join(workspace, p)
	}
	return filepath.Clean(p), nil
}

// checkDenyIntersection only hard-checks exact equality: a path in Deny must not also appear in
// FSRead / FSWrite (that policy contradicts itself, and the two platforms disagree — on Seatbelt
// deny wins, on Landlock allow wins).
//
// Parent/child containment is deliberately not checked: PTC's FSRead contains ~/.yagent/bin while Deny contains ~/.yagent,
// which is valid and necessary (the runner may read but must not write all of ~/.yagent).
func checkDenyIntersection(p Policy) error {
	deny := make(map[string]bool, len(p.Deny))
	for _, d := range p.Deny {
		deny[d] = true
	}
	for _, r := range p.FSRead {
		if deny[r] {
			return fmt.Errorf("策略自相矛盾：路径 %q 同时在 FSRead 与 Deny 里；请从 [tools.sandbox] deny_paths 或 extra_read_paths 去掉它", r)
		}
	}
	for _, w := range p.FSWrite {
		if deny[w] {
			return fmt.Errorf("策略自相矛盾：路径 %q 同时在 FSWrite 与 Deny 里；请从 [tools.sandbox] deny_paths 或 extra_write_paths 去掉它", w)
		}
	}
	return nil
}

// pathExists filters the default path tables: skip what does not exist without error.
func pathExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

// homeJoin joins a $HOME-relative path; returns "" when HOME is empty (the caller's pathExists rejects it).
func homeJoin(home, rel string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, rel)
}

// existingHomePaths returns those $HOME-relative paths that really exist (absolute).
func existingHomePaths(home string, rels []string) []string {
	if home == "" {
		return nil
	}
	out := make([]string, 0, len(rels))
	for _, rel := range rels {
		if p := homeJoin(home, rel); pathExists(p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
