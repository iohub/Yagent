//go:build darwin

// macOS 后端：把 Policy 编译成 SBPL 交 /usr/bin/sandbox-exec。
//
// 三件只有 darwin 才需要操心的事：绝对路径的 sandbox-exec（防 PATH 注入）、
// SBPL 字符串转义、以及 /tmp → /private/tmp 这类符号链接变体（SBPL 的 subpath
// 比对的是内核解析后的真实路径，不同时给出两种写法就匹配不上）。
//
// **与设计稿 §4 的偏差（本机适配，用户已决策采用）**：设计稿把 FSRead 编译成
// `(deny default)` 之上的过滤式读白名单，本机 macOS 26.4.1（Darwin 25.4.0 arm64）实测
// 不可用 —— deny default 下任何过滤式规则（`(subpath …)` / `(literal …)` 的 allow）
// 都会让 sandbox-exec 直接 SIGABRT（exit 134，无 stderr）。可行结构只有「读先全域放行、
// 再用过滤式 deny-list 收窄、最后 re-allow 白名单」；写与网络仍是严格白名单。
// 语义后果：默认敏感路径（~/.ssh / ~/.yagent/config 等）的读保护由 deniedReadRoots
// 提供（它们在 /Users 或 /private/var 这类根目录下，且不在 FSRead 里）。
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

// sandboxExecPath 写死绝对路径：走 PATH 查找等于把沙箱边界交给环境变量。
const sandboxExecPath = "/usr/bin/sandbox-exec"

// probeTimeout 是探针的超时。探针只 fork 一个 /usr/bin/true，5s 足够，
// 超时即视为不可用（fail-closed）。
const probeTimeout = 5 * time.Second

// sbplHeader 是固定段（§4 模板，顺序即语义）：deny default 打底，只放行起子进程
// （process-exec 之外 process-fork 也必须显式放行 —— deny default 下 fork 默认被拒，
// 缺它所有 shell 负载直接 exit 128）、同沙箱内信号 / 进程信息、路径元数据（stat 不该被拦，
// 否则 ls / git status 满屏 EACCES，模型会误判工具坏了）、少量 mach / iokit / ipc
// 与 /dev 设备的 ioctl。读 / 写 / 网络段由 compileSBPL 追加。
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

// devLiterals 是 file-read* 里必须附上的四个 /dev 字面量：进程启动与终端交互要读它们。
const devLiterals = `(literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd")`

// deniedReadRoots 是读隔离的 deny 根目录表（本机适配的关键，见文件头）。
//
// 本机 sandbox-exec 在 `(deny default)` 下拒绝任何过滤式规则，读只能「先全域放行、
// 再按根目录 deny 掉敏感区域」，所以这张表就是读隔离的唯一事实源：/Users 盖住 ~/.ssh、
// ~/.aws、~/.yagent/config 这些缺省敏感集，/private/var 与 /private/tmp 盖住临时目录
// 里的他人残留。真正需要读的路径由紧随其后的 FSRead re-allow 段用 last-match-wins 放回。
//
// /System/Volumes/Data/* 是 firmlink 别名：同一份文件在 SBPL 里可能出现两种写法，
// 只写 /Users 会漏掉 /System/Volumes/Data/Users（反之亦然）。
//
// 用 var 而不是 const：golden 测试要把这张表换成不存在的假路径，否则 EvalSymlinks
// 会把 /home 解析成 /System/Volumes/Data/home，期望值随环境漂移。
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

// escapeSBPL 转义 SBPL 字符串字面量里的 \ 与 "，并拒绝控制字符（含换行）。
//
// 控制字符直接报错而不是转义：路径里出现它不是"难转义"，是配置或调用方被污染的信号 ——
// 拼进 profile 等于让外部输入改写策略本身。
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

// sbplPaths 把一组路径变成"原路径 + 符号链接解析变体"的去重排序列表。
//
// 为什么要变体：macOS 的 /tmp → /private/tmp、/var → /private/var，而 SBPL 的
// subpath 比对的是内核解析后的路径；只给 /tmp 的话 `subpath "/tmp"` 匹配不到任何东西。
// 解析失败（路径不存在）时保留原样 —— 缺省表里本来就有环境相关项。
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

// sbplSubpathList 生成 `(subpath "a") (subpath "b") ...` 形式的片段。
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

// compileSBPL 把 Policy 编译成 SBPL 文本（字节稳定：输入顺序已由 Normalize 定死，
// 这里再各自排序一次，golden 测试依赖这一点）。
//
// 顺序即语义 —— SBPL 是 last-match-wins，本机适配后的四段各有必须待的位置：
//  1. 读：**未过滤**的 `(allow file-read*)` 最前（本机 sandbox-exec 在 deny default 下
//     遇过滤式规则即 SIGABRT 134，只有先全域放行才跑得动），随后 `(deny file-read* …按根目录)`
//     收窄敏感区域，再 `(allow file-read* (subpath <FSRead>))` 把 workspace、工具链缓存、
//     ~/.gitconfig 等从 deny 根里 re-allow 回来；
//  2. 写：blanket `(deny file-write*)` 之后按 FSWrite 严格白名单放行（附 /dev 字面量，
//     否则 `> /dev/null` 会失败）；
//  3. 网络：只有 pol.Network 为真才出现（deny default 已覆盖"不给网络"）；
//  4. 末尾 `(deny file-write* …)` 必须最后，才能压住前面的 `(allow file-write* <workspace>)`：
//     workspace 里恰好存在 .ssh / .yagent 之类的子目录时，那条 allow 会把它们一起放行。
//     刻意**不**在末尾 deny file-read*：PTC 的 FSRead 含 ~/.yagent/bin 而 Deny 含 ~/.yagent，
//     末尾读 deny 会把它盖掉（读隔离已由第 1 段的 deny 根承担）。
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
	// 读是全域放行的，deny 根表空了就等于读隔离整体消失 —— fail-closed，不编译。
	if len(readDenies) == 0 {
		return "", errors.New("读隔离的 deny 根目录表为空：读已被全域放行，空表等于取消读隔离")
	}

	// workspace（及其解析变体）不进 file-map-executable：可写目录的二进制也能拿到
	// 可执行映射，等于给"落盘即执行"开后门。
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

	// 写只能是白名单：blanket deny 之后按 FSWrite 放行，/dev 字面量必须跟着，
	// 否则重定向 `> /dev/null` 会被拒（read-only 画像下 FSWrite 为空时同样需要它）。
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

	// 网络：false 时整段不出现（(deny default) 之下即全拒），注释也不能提 network- 字样，
	// 否则"缺省无网络"的闸门断言就被文案骗过去了。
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

// wrapPlatform 把 cmd 改写成 `/usr/bin/sandbox-exec -p <SBPL> -- <原 absolute argv>`。
//
// argv[0] 用原 cmd.Path（exec.Command / LookPath 解析出来的绝对路径）而不是 bash /
// python3：子进程的 PATH 已被清洗（也可能被 env_passthrough 改过），靠名字找会找不到。
// 其余字段（Setpgid / Cancel / WaitDelay / Dir / Stdout / Stderr）一律不动。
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

// platformProbe 用**真实生成的 profile** 探测：回归（嵌套沙箱的 exit 71、窄 profile 的
// SIGABRT 134）只在带过滤式规则的 deny-default profile 上触发，空 profile 探不出来。
// 当前模板（deny-list 读隔离）在 macOS 26.4.1 上应当探到 TierOS（闸门：
// TestDarwinProbeReturnsOSTier）；134 分支留着是因为 macOS 更新仍可能再次收紧。
//
// 探针刻意用 DefaultPolicy（不读 GlobalSandbox）：配置写坏了不该让探针结果也跟着变，
// 而且这个结果整个进程只算一次。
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

// exitCodeOf 把 exec 的 error 归一成 shell 约定的退出码（128+signum）。
//
// 必须自己算：Go 的 (*exec.ExitError).ExitCode() 对被信号终止的进程返回 -1，
// 而设计里的 134 正是"128 + SIGABRT"—— 不换算就会把最典型的窄 profile 回归
// 误报成"启动失败"。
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

// probeFailure 把探针的子进程失败翻译成 fail-closed 的 ProbeResult。
//
// 单独抽出来是为了能被单测钉住：71 / 134 的文案就是用户的逃生门指引（§10 第 10 条），
// 但单测里没法（也不该）真的去 fork 一个会 abort 的 sandbox-exec。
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

// firstOutputLine 取 stderr 摘录的第一行非空内容（完整输出可能很长，error 文案放不下）。
func firstOutputLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// RunHelper 是 main.go 接缝的跨平台符号。macOS 走 sandbox-exec，不存在 __sandbox_exec 模式，
// 所以这里只是一个跨平台占位：被打到就说明有人在同一台机器上混用了 Linux 侧的 argv。
func RunHelper(argv []string) int {
	fmt.Fprintln(os.Stderr, "yagent-sandbox: __sandbox_exec 仅用于 Linux（macOS 走 /usr/bin/sandbox-exec）")
	return 125
}
