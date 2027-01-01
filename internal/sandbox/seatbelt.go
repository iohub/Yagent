//go:build darwin

// macOS backend: compiles a Policy into SBPL for /usr/bin/sandbox-exec.
//
// Three things only darwin has to worry about: the absolute path of sandbox-exec (against PATH injection),
// SBPL string escaping, and symlink variants like /tmp -> /private/tmp (SBPL's subpath compares the
// kernel-resolved real path, so both spellings must be given or nothing matches).
//
// Deviation from design §4 (a local adaptation the user has decided to adopt): the design compiles FSRead into
// a filtered read whitelist on top of `(deny default)`, which on this machine (macOS 26.4.1, Darwin 25.4.0 arm64)
// does not work - under deny default any filtered rule (a `(subpath ...)` / `(literal ...)` allow) makes
// sandbox-exec SIGABRT (exit 134, no stderr). The only workable structure is "allow reads everywhere first,
// narrow with a filtered deny-list, then re-allow the whitelist"; writes and network stay strict whitelists.
// Semantic consequence: read protection for the default sensitive paths (~/.ssh, ~/.yagent/config, ...) is
// provided by deniedReadRoots (they sit under roots like /Users or /private/var and are not in FSRead).
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// sandboxExecPath is hardcoded to an absolute path: a PATH lookup would hand the sandbox boundary to an environment variable.
const sandboxExecPath = "/usr/bin/sandbox-exec"

// probeTimeout is the probe timeout. The probe only forks /usr/bin/true, so 5s is plenty;
// a timeout means unavailable (fail-closed).
const probeTimeout = 5 * time.Second

// sbplHeader is the fixed section (the §4 template: order is meaning): deny default as the base, allowing only
// spawning children (process-fork must be allowed explicitly in addition to process-exec - under deny default
// fork is denied and every shell payload exits 128), signals / process info inside the sandbox, path metadata
// (stat must not be blocked, or ls / git status fill the screen with EACCES and the model thinks the tools are broken),
// a few mach / iokit / ipc entries and ioctl on /dev devices. The read / write / network sections are appended by compileSBPL.
const sbplHeader = `(version 1)
(deny default (with message "yagent-sandbox"))
(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(allow process-info* (target same-sandbox))
(allow file-read-metadata)
(allow sysctl-read)
(allow mach-lookup (global-name "com.apple.system.logger"))
(allow iokit-open (iokit-user-client-class "RootDomainUserClient"))
(allow ipc-posix-shm)
(allow ipc-posix-sem)
(allow pseudo-tty)
(allow file-ioctl (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd"))
`

// devLiterals are the four /dev literals that must be added to file-read*: process startup and terminal interaction read them.
const devLiterals = `(literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd")`

// deniedReadRoots is the deny root table for read isolation (the key to the local adaptation, see the file header).
//
// This machine's sandbox-exec rejects any filtered rule under `(deny default)`, so reads can only be
// "allow everything first, then deny the sensitive areas by root" - making this table the single source of
// truth: /Users covers the default sensitive set (~/.ssh, ~/.aws, ~/.yagent/config), /private/var and
// /private/tmp cover other people's leftovers in the temp directories. Paths that really need reading are
// re-allowed by the FSRead section that follows, using last-match-wins.
//
// /System/Volumes/Data/* are firmlink aliases: the same file appears in SBPL in two spellings, and writing
// only /Users misses /System/Volumes/Data/Users (and vice versa). A var rather than a const: golden tests
// replace this table with non-existent fake paths, because EvalSymlinks resolves /home to
// /System/Volumes/Data/home and the expected value would drift with the environment.
var deniedReadRoots = []string{
	"/Users",
	"/Volumes",
	"/Applications",
	"/cores",
	"/private/var",
	"/private/tmp",
	"/home",
	"/Network",
	"/System/Volumes/Data/Users",
	"/System/Volumes/Data/private",
	"/System/Volumes/Data/Applications",
	"/System/Volumes/Data/Volumes",
}

// escapeSBPL escapes \ and " inside an SBPL string literal and rejects control characters (including newlines).
//
// A control character is an error rather than something to escape: in a path it is not "hard to escape", it
// signals that the config or the caller is polluted - splicing it into the profile would let outside input rewrite the policy itself.
func escapeSBPL(s string) (string, error) {
	var b strings.Builder
	b.Grow(len(s) + 2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return "", fmt.Errorf("SBPL 路径含控制字符 0x%02x: %q", c, s)
		}
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}

// sbplPaths turns a set of paths into a deduplicated, sorted list of "original path + symlink-resolved variant".
//
// Why variants: on macOS /tmp -> /private/tmp and /var -> /private/var, while SBPL's subpath
// compares the kernel-resolved path; given only /tmp, `subpath "/tmp"` matches nothing.
// When resolution fails (the path does not exist) the original is kept - the default table has environment-dependent entries.
func sbplPaths(in []string) ([]string, error) {
	seen := make(map[string]bool, len(in)*2)
	for _, p := range in {
		if p == "" {
			continue
		}
		if _, err := escapeSBPL(p); err != nil {
			return nil, err
		}
		seen[p] = true
		if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" && resolved != p {
			if _, err := escapeSBPL(resolved); err != nil {
				return nil, err
			}
			seen[resolved] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// sbplSubpathList builds the fragment `(subpath "a") (subpath "b") ...`.
func sbplSubpathList(paths []string) (string, error) {
	parts := make([]string, 0, len(paths))
	for _, p := range paths {
		esc, err := escapeSBPL(p)
		if err != nil {
			return "", err
		}
		parts = append(parts, `(subpath "`+esc+`")`)
	}
	return strings.Join(parts, " "), nil
}

// compileSBPL compiles a Policy into SBPL text (byte-stable: the input order is already fixed by Normalize,
// and each section is sorted again here - the golden tests depend on it).
//
// Order is meaning - SBPL is last-match-wins, and the four sections of the local adaptation each have a required position:
//  1. read: the unfiltered `(allow file-read*)` comes first (this machine's sandbox-exec SIGABRTs 134 on a filtered
//     rule under deny default, so only an upfront blanket allow runs), then `(deny file-read* ...by root)` narrows
//     the sensitive areas, then `(allow file-read* (subpath <FSRead>))` re-allows the workspace, toolchain caches,
//     ~/.gitconfig and so on out of the deny roots;
//  2. write: a blanket `(deny file-write*)` followed by the strict FSWrite whitelist (with /dev literals,
//     otherwise `> /dev/null` fails);
//  3. network: only present when pol.Network is true (deny default already covers "no network");
//  4. the trailing `(deny file-write* ...)` must come last to override the earlier `(allow file-write* <workspace>)`:
//     when the workspace happens to contain .ssh / .yagent subdirectories, that allow would let them through too.
//
// A trailing deny file-read* is deliberately NOT emitted: PTC's FSRead contains ~/.yagent/bin while Deny contains
// ~/.yagent, and a trailing read deny would cover it (read isolation is already carried by section 1's deny roots).
func compileSBPL(pol Policy) (string, error) {
	reads, err := sbplPaths(pol.FSRead)
	if err != nil {
		return "", fmt.Errorf("编译 FSRead 失败: %w", err)
	}
	writes, err := sbplPaths(pol.FSWrite)
	if err != nil {
		return "", fmt.Errorf("编译 FSWrite 失败: %w", err)
	}
	denies, err := sbplPaths(pol.Deny)
	if err != nil {
		return "", fmt.Errorf("编译 Deny 失败: %w", err)
	}
	readDenies, err := sbplPaths(deniedReadRoots)
	if err != nil {
		return "", fmt.Errorf("编译读隔离 deny 根目录失败: %w", err)
	}
	// Reads are allowed everywhere, so an empty deny root table means read isolation disappears entirely - fail-closed, do not compile.
	if len(readDenies) == 0 {
		return "", errors.New("读隔离的 deny 根目录表为空：读已被全域放行，空表等于取消读隔离")
	}

	// The workspace (and its resolved variants) is not added to file-map-executable: a binary in a writable directory
	// would also get an executable mapping, which is a back door for "write to disk and run".
	wsVariants := make(map[string]bool, 2)
	if pol.Workspace != "" {
		clean := filepath.Clean(pol.Workspace)
		wsVariants[clean] = true
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
			wsVariants[resolved] = true
		}
	}
	mapExec := make([]string, 0, len(reads))
	for _, p := range reads {
		if !wsVariants[p] {
			mapExec = append(mapExec, p)
		}
	}

	var b strings.Builder
	b.WriteString(sbplHeader)

	b.WriteString("; ---- 读：先全域放行（本机适配），再按根目录 deny 收窄，最后 re-allow FSRead ----\n")
	b.WriteString("(allow file-read*)\n")
	readDenyList, err := sbplSubpathList(readDenies)
	if err != nil {
		return "", err
	}
	b.WriteString("(deny file-read* " + readDenyList + ")\n")
	readList, err := sbplSubpathList(reads)
	if err != nil {
		return "", err
	}
	b.WriteString("(allow file-read* ")
	if readList != "" {
		b.WriteString(readList)
		b.WriteString(" ")
	}
	b.WriteString(devLiterals)
	b.WriteString(")\n")

	if len(mapExec) > 0 {
		list, err := sbplSubpathList(mapExec)
		if err != nil {
			return "", err
		}
		b.WriteString("(allow file-map-executable " + list + ")\n")
	}

	// Writes are whitelist-only: a blanket deny followed by the FSWrite allows, and the /dev literals must be included,
	// otherwise the redirect `> /dev/null` is refused (an empty FSWrite under the read-only profile still needs them).
	b.WriteString("; ---- 写：blanket deny 之后按 FSWrite 白名单放行 ----\n")
	b.WriteString("(deny file-write*)\n")
	writeList, err := sbplSubpathList(writes)
	if err != nil {
		return "", err
	}
	b.WriteString("(allow file-write* ")
	if writeList != "" {
		b.WriteString(writeList)
		b.WriteString(" ")
	}
	b.WriteString(devLiterals)
	b.WriteString(")\n")

	// Network: when false the whole section is absent (fully denied under (deny default)), and the comment must not mention network-
	// either, or the "no network by default" gate assertion would be fooled by the wording.
	if pol.Network {
		b.WriteString("; ---- 网络：network = true ----\n")
		b.WriteString("(allow network-outbound)\n")
		b.WriteString("(allow network-inbound)\n")
		b.WriteString("(allow network-bind)\n")
	}

	if len(denies) > 0 {
		b.WriteString("; ---- 末尾 deny（last-match-wins）：必须最后 ----\n")
		list, err := sbplSubpathList(denies)
		if err != nil {
			return "", err
		}
		b.WriteString("(deny file-write* " + list + ")\n")
	}

	return b.String(), nil
}

// wrapPlatform rewrites cmd to `/usr/bin/sandbox-exec -p <SBPL> -- <original absolute argv>`.
//
// argv[0] uses the original cmd.Path (the absolute path resolved by exec.Command / LookPath) rather than bash /
// python3: the child's PATH has been cleaned (and may have been changed by env_passthrough), so a name lookup would fail.
// The other fields (Setpgid / Cancel / WaitDelay / Dir / Stdout / Stderr) are left untouched.
func wrapPlatform(cmd *exec.Cmd, pol Policy) error {
	profile, err := compileSBPL(pol)
	if err != nil {
		return fmt.Errorf("sandbox: 编译 SBPL 失败: %w；可用 [tools.sandbox] min_tier = \"none\" 显式降级后重试", err)
	}
	if len(cmd.Args) == 0 {
		return errors.New("sandbox: cmd.Args 为空，无法构造 sandbox-exec 的 argv")
	}
	origPath := cmd.Path
	if origPath == "" {
		origPath = cmd.Args[0]
	}
	args := make([]string, 0, len(cmd.Args)+4)
	args = append(args, sandboxExecPath, "-p", profile, "--", origPath)
	args = append(args, cmd.Args[1:]...)

	cmd.Path = sandboxExecPath
	cmd.Args = args
	return nil
}

// platformProbe probes with a really generated profile: regressions (exit 71 from a nested sandbox, SIGABRT 134
// from a narrow profile) only trigger on a deny-default profile that has filtered rules, so an empty profile cannot show them.
// The current template (deny-list read isolation) should probe as TierOS on macOS 26.4.1 (gate:
// TestDarwinProbeReturnsOSTier); the 134 branch stays because a macOS update may tighten this again.
//
// The probe deliberately uses DefaultPolicy (it does not read GlobalSandbox): a broken config should not change the
// probe result, and the result is computed only once per process.
func platformProbe() ProbeResult {
	ws, err := os.Getwd()
	if err != nil || ws == "" {
		ws = os.TempDir()
	}
	pol := DefaultPolicy(ws)
	if err := pol.Normalize(); err != nil {
		return ProbeResult{Tier: TierNone, Reason: fmt.Sprintf("探针 profile 构造失败: %v", err)}
	}
	profile, err := compileSBPL(pol)
	if err != nil {
		return ProbeResult{Tier: TierNone, Reason: fmt.Sprintf("探针 profile 编译失败: %v", err)}
	}
	if _, err := os.Stat(sandboxExecPath); err != nil {
		return ProbeResult{Tier: TierNone, Reason: fmt.Sprintf("%s 不可用: %v", sandboxExecPath, err)}
	}

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, sandboxExecPath, "-p", profile, "/usr/bin/true").CombinedOutput()
	if err == nil {
		return ProbeResult{Tier: TierOS}
	}
	if ctx.Err() != nil {
		return ProbeResult{Tier: TierNone, Reason: fmt.Sprintf("sandbox-exec 探针超时（%s）", probeTimeout)}
	}

	code := exitCodeOf(err)
	return probeFailure(code, string(out), err)
}

// exitCodeOf normalizes an exec error into the shell convention (128+signum).
//
// It has to be computed here: Go's (*exec.ExitError).ExitCode() returns -1 for a signal-killed process,
// while the 134 in the design is exactly "128 + SIGABRT" - without the conversion the most typical narrow-profile
// regression would be misreported as "failed to start".
func exitCodeOf(err error) int {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return -1
	}
	if code := exitErr.ExitCode(); code >= 0 {
		return code
	}
	if ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return -1
}

// probeFailure translates a probe child process failure into a fail-closed ProbeResult.
//
// It is a separate function so a unit test can pin it: the 71 / 134 wording is the user's escape hatch (§10 item 10),
// but a unit test cannot (and should not) really fork a sandbox-exec that aborts.
func probeFailure(code int, stderr string, err error) ProbeResult {
	switch code {
	case 71:
		return ProbeResult{Tier: TierNone, Reason: "检测到嵌套沙箱（exit 71）：sandbox-exec 不能在已沙箱化的进程里再起一层"}
	case 134:
		return ProbeResult{Tier: TierNone, Reason: "macOS 过滤式规则回归（SIGABRT/134）：本机 sandbox-exec 拒绝了带过滤式规则的 deny-default profile；可用 [tools.sandbox] min_tier = \"none\" 显式降级"}
	}

	reason := fmt.Sprintf("sandbox-exec 探针失败（exit %d）", code)
	if code < 0 {
		reason = fmt.Sprintf("sandbox-exec 启动失败: %v", err)
	}
	if first := firstOutputLine(stderr); first != "" {
		reason += ": " + first
	}
	return ProbeResult{Tier: TierNone, Reason: reason}
}

// firstOutputLine returns the first non-empty line of the stderr excerpt (the full output may be long and not fit the error text).
func firstOutputLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// RunHelper is the cross-platform symbol of the main.go seam. macOS goes through sandbox-exec and has no
// __sandbox_exec mode, so this is only a cross-platform placeholder: reaching it means someone mixed in Linux argv on this machine.
func RunHelper(argv []string) int {
	fmt.Fprintln(os.Stderr, "yagent-sandbox: __sandbox_exec 仅用于 Linux（macOS 走 /usr/bin/sandbox-exec）")
	return 125
}
