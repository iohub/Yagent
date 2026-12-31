// Package sandbox 把一份与机制无关的权限意图（Policy）编译成两端可执行的 OS 级沙箱前缀：
// macOS 生成 SBPL 交绝对路径 /usr/bin/sandbox-exec（seatbelt.go），Linux 走 __sandbox_exec
// re-exec（当前为 mock，见 linux_mock.go）。设计稿：docs/sandbox-implementation-design.md。
//
// 三条不变量（改代码前先读）：
//   - fail-closed：探针不过或策略编译失败一律返回 error，绝不静默降级；唯一降级闸门是
//     [tools.sandbox] min_tier = "none"，且配置侧 SetGlobalSandbox 已 slog.Warn 留痕；
//   - Wrap 只重写 cmd.Path / cmd.Args / cmd.Env：进程组（Setpgid）、取消（Cancel）、
//     WaitDelay、Dir、Stdout/Stderr 一个字不动 —— 那些是既有回归闸门钉住的行为；
//   - env 清洗独立于 enabled：关沙箱不等于要把 API key 递给 bash -c（§7.2）。
//
// 本文件（policy.go）不挂构建标签：Policy 与路径表是两端共用的唯一事实源，
// 只有平台实现（seatbelt.go / linux_mock.go）才分平台。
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
	// HelperArg 是 Linux 侧 re-exec 的隐藏子命令名（main.go 的接缝认它）。
	// 常量放在无构建标签的文件里，保证 main.go 能跨平台引用。
	HelperArg = "__sandbox_exec"

	// SpecEnv 是父进程把序列化后的策略递给 helper 的环境变量名。
	SpecEnv = "YAGENT_SANDBOX_SPEC"

	// ProfileWorkspaceWrite 是缺省画像：工作区与 tmp 可写，其余只读。
	ProfileWorkspaceWrite = "workspace-write"
	// ProfileReadOnly 下写白名单为空（工作区也写不了）。
	ProfileReadOnly = "read-only"
)

// Tier 是隔离档位：TierOS 表示内核 / OS 强制策略真的生效了。
type Tier string

const (
	// TierOS 是唯一"有边界"的档位。
	TierOS Tier = "os"
	// TierNone 表示没有 OS 边界 —— 只在 min_tier = "none" 时被接受。
	TierNone Tier = "none"
)

// Policy 是一份与机制无关的权限意图（§3）。
//
// 同一份结构会被编译成两套完全不同的东西：SBPL（last-match-wins，有真 deny）与
// Landlock（纯 allow-list，没有 deny）—— 语义差由 Normalize 的交集硬校验抹平。
type Policy struct {
	Profile   string // workspace-write | read-only
	Workspace string
	FSRead    []string
	FSWrite   []string
	Deny      []string
	Network   bool
}

// 缺省路径表（DefaultPolicy 的唯一事实源）。集中成包级变量的理由：两端、两种画像、
// 以及测试都引用同一张表，散在各处就等于五份会各自漂走的副本。
var (
	// 系统只读集：任何 shell 工具都要读这些。Linux 上不存在的（/System、/Library）
	// 由 pathExists 过滤掉，不报错 —— 同一张表两端共用。
	defaultSystemReadPaths = []string{
		"/usr", "/bin", "/sbin", "/etc", "/lib", "/lib64", "/opt",
		"/System", "/Library", "/private/etc",
	}
	// 运行时前缀：darwin 的 python3 / git 常在 /opt/homebrew，/usr/local 是另一处。
	defaultRuntimePrefixes = []string{"/usr/local", "/opt/homebrew"}
	// 工具链缓存（$HOME 相对，同时进 FSRead 与 FSWrite）：go build / pip install --user /
	// npm 要写这里。必须是精确子路径 —— 写成 $HOME 就等于把 ~/.ssh 一并放行。
	defaultToolchainCaches = []string{
		"go", ".cache", ".cargo", ".rustup", ".npm", ".local", ".pyenv", ".nvm",
	}
	// 单文件只读：git commit 要读 ~/.gitconfig（刻意不含 ~/.git-credentials）。
	defaultReadOnlyFiles = []string{".gitconfig"}
	// 缺省敏感集（$HOME 相对，进 Deny）：Seatbelt 侧显式 deny，Linux 侧只能靠
	// "不在白名单里" 表达。~/.yagent 同时装着 PTC runner 与含 API key 的配置。
	defaultSensitivePaths = []string{
		".ssh", ".aws", ".gnupg", ".yagent", ".netrc", ".npmrc", ".pypirc",
		".kube", ".docker/config.json", ".config/gh",
	}
	// 可写临时目录：os.TempDir() 之外再放两个惯用位置（存在才加）。
	defaultTempWritePaths = []string{"/tmp", "/var/tmp"}
)

// DefaultPolicy 按缺省路径表构造一份 workspace-write 策略。
//
// 缺省集用 os.Stat 过滤不存在（这样一张表两端通用），但 Workspace 不过滤 ——
// 调用方说的就是它，缺了 WorkingDir 该由 Normalize 报错而不是被悄悄丢掉。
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
	// os.TempDir() 不过滤：进程自己在用它，它就该可写。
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

// Normalize 把 Policy 规范成可直接编译的形态：展开 ~ 与相对路径、去重排序、
// 空切片归一成 nil、并对 FSRead/FSWrite 与 Deny 做交集硬校验。
//
// 顺序在这里定死而不是留给编译器各自排序：编译产物（SBPL）要求字节稳定，
// golden 测试就是钉这一点的。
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

// PolicyForWorkspace 用缺省表 + [tools.sandbox] 拼出 run_bash 的策略。
// 显式配置的路径在这里做存在性校验（拼错的路径必须报错，不是静默忽略）。
func PolicyForWorkspace(workspace string) (Policy, error) {
	return applySandboxConfig(DefaultPolicy(workspace), workspace)
}

// PolicyForPTC 用缺省表 + [tools.sandbox] 拼出 PTC runner 的策略。
//
// runnerPath 是 runner 本体（ptc.RunnerPath()）：python 要读它，所以它所在的目录必须在
// FSRead 里 —— 生产是 ~/.yagent/bin，go test 回落到仓库的 dist/bin。传空串才退回缺省位置，
// 因为"runner 在哪儿"只有调用方知道，policy 这边猜不到。
//
// 与 PolicyForWorkspace 的两处本质差别：
//   - FSWrite 重置为 workDir + os.TempDir()：runner 不该能写工作区与工具链缓存，
//     它只需要自己的 /tmp/ptc/u<euid>/<projectID> 目录（§7.3）；
//   - FSRead 追加 python 前缀、workDir 及其上两级 rootDir（runner 要读脚本与状态文件；
//     测试里 rootDir 会被重定向到 TempDir，所以不能硬编码 /tmp/ptc）、以及 runner 所在目录。
//     刻意不含 ~/.yagent/config —— API key 在那里，而 Deny 的 ~/.yagent 只 deny 写，
//     读靠"不在 FSRead 白名单里"。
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
	// workDir = <rootDir>/u<euid>/<projectID>，上两级即 rootDir。
	if rootDir := filepath.Dir(filepath.Dir(filepath.Clean(workDir))); pathExists(rootDir) {
		pol.FSRead = append(pol.FSRead, rootDir)
	}

	return applySandboxConfig(pol, workspace)
}

// applySandboxConfig 把 [tools.sandbox] 的显式配置叠到已构造好的缺省策略上：
// 按 profile 归零 FSWrite、追加三组显式路径（做存在性校验）、赋值 Network、最后 Normalize。
func applySandboxConfig(pol Policy, workspace string) (Policy, error) {
	g := config.GlobalSandbox()
	pol.Profile = g.Profile
	if g.Profile == config.SandboxProfileReadOnly {
		pol.FSWrite = nil
	}
	// 显式路径即便在 read-only 下也追加：用户写下来的就是他要的。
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

// expandExplicitPaths 展开并校验用户显式写的路径。缺省集可以跳过不存在的路径，
// 但显式写的路径拼错必须报错 —— 否则用户以为自己放行了某处，实际什么都没放行。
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

// normalizePolicyPaths 逐项展开 + 去重 + 排序；空结果归一成 nil。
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

// expandPolicyPath 展开 ~（取 $HOME，不查 passwd 数据库：策略该跟随当前进程的 HOME，
// 否则测试重定向 HOME 就失效）与相对路径（按 Workspace 解析），最后 Clean。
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

// checkDenyIntersection 只做**精确相等**的硬校验：Deny 里的路径不得同时出现在
// FSRead / FSWrite 里（那是一条自相矛盾的策略，两端行为还不一样 —— Seatbelt 上
// deny 赢、Landlock 上 allow 赢）。
//
// 刻意不做父/子包含判断：PTC 的 FSRead 含 ~/.yagent/bin 而 Deny 含 ~/.yagent 是
// 合法且必要的组合（runner 要读，但不能写整个 ~/.yagent）。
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

// pathExists 是缺省路径表的过滤器：不存在就跳过，不报错。
func pathExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

// homeJoin 拼 $HOME 相对路径；HOME 为空时返回 ""（调用方的 pathExists 会拒掉它）。
func homeJoin(home, rel string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, rel)
}

// existingHomePaths 返回 $HOME 下真实存在的那些相对路径（绝对化后的）。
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
