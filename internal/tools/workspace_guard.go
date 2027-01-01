package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"yagent/internal/toolspec"

	"yagent/internal/browserctl"
	"yagent/internal/config"
	"yagent/internal/telemetry"

	"yagent/internal/util"
)

// WorkspaceGuard checks tool calls for dangerous operations and asks the user to
// authorize them before proceeding.
type WorkspaceGuard struct {
	// mu 保护下面四个授权状态：Director 会并行委派（internal/agents/specs.go:71），同一个 map
	// 一边被 Check 读、一边被 RequestAuth 写 —— 无锁是 "fatal error: concurrent map read and map write"。
	// 铁律：绝不把 confirmMgr.RequestConfirmation 包进锁内（它阻塞到用户作答或 ctx 取消）。
	mu                sync.RWMutex
	workspacePath     string
	confirmMgr        *UserConfirmManager
	sessionAllowed    map[string]bool
	sessionAllAllowed bool
	projectAuthorized bool
	yoloMode          bool
}

// NewWorkspaceGuard creates a new WorkspaceGuard.
func NewWorkspaceGuard(workspacePath string, confirmMgr *UserConfirmManager) *WorkspaceGuard {
	g := &WorkspaceGuard{
		workspacePath:  filepath.Clean(workspacePath),
		confirmMgr:     confirmMgr,
		sessionAllowed: make(map[string]bool),
	}
	g.loadProjectAuth()
	return g
}

// SetYoloMode enables or disables YOLO mode, which bypasses all authorization checks.
func (g *WorkspaceGuard) SetYoloMode(enabled bool) {
	g.mu.Lock()
	g.yoloMode = enabled
	g.mu.Unlock()
}

// 危险工具与路径参数名不在本地各写一张表：判据来自注册表（Spec.NeedsAuth / PathParams），分派按能力标签。
// 历史上往 dangerousTools 加名字却忘了加 case，工具就"看着受保护、其实什么都不检查"；Validate() 与按 Effect 的分派把三处绑成一处。

// authBypassed 在一次 RLock 内读完全部四个 bypass 状态，Check 与 RequestAuth 同源调它；
// 逐 flag 加锁会拼出"yolo 刚关、sessionAll 又开"这种假时刻。
func (g *WorkspaceGuard) authBypassed(toolName string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.yoloMode || g.projectAuthorized || g.sessionAllAllowed || g.sessionAllowed[toolName]
}

// Check determines if a tool call requires user authorization, and why.
func (g *WorkspaceGuard) Check(toolName string, params map[string]interface{}) (bool, string) {
	if g == nil || g.confirmMgr == nil {
		return false, ""
	}

	if !toolspec.NeedsAuth(toolName) {
		return false, ""
	}

	// bypass 全部返回 (false, "")；放在 NeedsAuth 之后，不需要授权的工具连锁都不用取。
	if g.authBypassed(toolName) {
		return false, ""
	}

	// 分派按能力标签；三个 check 只依赖不可变的 workspacePath，不需要持锁。
	switch effect := toolspec.EffectOf(toolName); {
	case effect.Has(toolspec.EffectShell):
		return g.checkBash(params)

	case effect.Has(toolspec.EffectFSWrite):
		return g.checkFileOp(toolName, params)

	case effect.Has(toolspec.EffectBrowserEval):
		return g.checkBrowserEval(params)

	case effect.Has(toolspec.EffectPtc):
		return g.checkPtc(params)
	}

	return false, ""
}

// checkBrowserEval 只在 JS 触及敏感能力（cookie/存储、网络请求、表单提交、动态执行）时要求授权；
// 良性逃生口不打断流程，否则模型会把 eval 当禁区、遇死路只能空转。
func (g *WorkspaceGuard) checkBrowserEval(params map[string]interface{}) (bool, string) {
	js, _ := params["js"].(string)
	if strings.TrimSpace(js) == "" {
		return false, ""
	}
	risky, reason := browserctl.RiskyJS(js)
	if !risky {
		return false, ""
	}
	return true, fmt.Sprintf("这段 JS 会在浏览器当前页面执行，且会%s:\n```js\n%s\n```", reason, js)
}

// checkPtc 是 ptc_run 的授权判据（docs/ptc-design.md §3 D8）。
//
// [tools.ptc].require_auth = false 时整体放行 —— 用户显式关掉了这道闸，配置里写明了；
// 否则一律要授权：PTC 脚本就是任意本地 Python，它能通过工具回调与本地代码做任何事，
// "看起来只读"不是放行的理由。
//
// 只有 ptc_run 声明了 NeedsAuth=true，所以这里必然只被它走到；"本 session 允许过"
// 的缓存（sessionAllowed）与项目级授权沿用 Check 的既有语义，不在这里另开一条。
//
// 埋点（yagent.ptc.auth_total）：判据的两个结论各记一次，标签 ptc_outcome 取
//   - not_required: [tools.ptc].require_auth=false，闸门被显式关掉、直接放行；
//   - required:     判据拦下本次调用，必须经用户确认才能执行。
//
// 不记 granted / denied：判据自己并不做放行或拒绝的决定（它只回答"要不要问用户"），
// 用户真正的 allow / deny 发生在随后的 RequestAuth 里 —— 把"要求授权"记成 denied 会让
// 指标说谎（用户可能接着放行）。这一对取值直接读得出"闸门拦下了多少次"。
// 标签里不带脚本名：脚本名来自模型（ptc_run 的 name 参数），进标签就是无界基数。
func (g *WorkspaceGuard) checkPtc(params map[string]interface{}) (bool, string) {
	if !config.GlobalPTC().RequireAuth {
		telemetry.RecordPTCAuth(telemetry.PTCOutcomeNotRequired)
		return false, ""
	}
	name, _ := params["name"].(string)
	telemetry.RecordPTCAuth(telemetry.PTCOutcomeRequired)
	return true, fmt.Sprintf("执行 PTC 脚本 %s：脚本可通过工具调用与本地代码执行操作本机，请确认是否允许", name)
}

// RequestAuth blocks until the user approves or denies the operation.
func (g *WorkspaceGuard) RequestAuth(ctx context.Context, toolName string, reason string) error {
	if g == nil || g.confirmMgr == nil {
		return nil
	}

	// bypass 已成立：直接放行。并行委派下两个 goroutine 可能同时通过 Check（各自的读都早于
	// 对方的写），少了这道再检查就是同一件事弹两次授权框。
	if g.authBypassed(toolName) {
		return nil
	}

	// 向后兼容：保留 question 字段（旧版 TUI 仍可解析）
	question := fmt.Sprintf(
		"⚠️ **授权请求** — 工具 `%s`\n\n%s",
		toolName, reason,
	)

	// 结构化数据供界面渲染：detail 是这次必须让用户读到的正文（越界路径清单 / 命令原文），
	// reason 留作回落；旧的 question 字段不动（HTTP/WS 与老版本 TUI 都在读，docs/ask-panel-redesign.md R5）。
	extraFields := map[string]interface{}{
		"tool_name": toolName,
		"reason":    reason,
		"detail":    reason,
	}

	options := "allow / deny"

	// 这次等待必须在**锁外**：RequestConfirmation 阻塞到用户作答或 ctx 取消。
	response, err := g.confirmMgr.RequestConfirmation(ctx, question, options, extraFields)
	if err != nil {
		return fmt.Errorf("授权请求失败: %w", err)
	}

	response = strings.TrimSpace(strings.ToLower(response))

	if response == "allow_session" {
		g.mu.Lock()
		g.sessionAllowed[toolName] = true
		g.mu.Unlock()
		return nil
	}

	if response == "allow_all_session" {
		g.mu.Lock()
		g.sessionAllAllowed = true
		g.mu.Unlock()
		return nil
	}

	// 项目永久授权：落盘放在 Unlock 之后（磁盘 IO，只读不可变的 workspacePath）。
	if response == "allow_all_project" {
		g.mu.Lock()
		g.projectAuthorized = true
		g.mu.Unlock()
		g.saveProjectAuth()
		return nil
	}

	if !IsAffirmativeAnswer(response) {
		return fmt.Errorf("用户拒绝了操作: %s", toolName)
	}

	return nil
}

func (g *WorkspaceGuard) checkFileOp(toolName string, params map[string]interface{}) (bool, string) {
	pathNames := toolspec.PathParams(toolName)
	if len(pathNames) == 0 {
		return false, ""
	}

	var outsidePaths []string
	for _, pn := range pathNames {
		switch pn {
		case "file_paths":
			// delete_file can take an array of paths
			if paths, ok := params[pn].([]interface{}); ok {
				for _, p := range paths {
					if pathStr, ok := p.(string); ok {
						if resolved := g.resolvePath(pathStr); !g.isInWorkspace(resolved) {
							outsidePaths = append(outsidePaths, resolved)
						}
					}
				}
			}
		default:
			if pathStr, ok := params[pn].(string); ok && pathStr != "" {
				if resolved := g.resolvePath(pathStr); !g.isInWorkspace(resolved) {
					outsidePaths = append(outsidePaths, resolved)
				}
			}
		}
	}

	if len(outsidePaths) > 0 {
		return true, fmt.Sprintf("目标路径在工作空间外部:\n- %s", strings.Join(outsidePaths, "\n- "))
	}

	return false, ""
}

// checkBash checks whether a run_bash command needs authorization based on the is_dangerous flag set by the LLM.
func (g *WorkspaceGuard) checkBash(params map[string]interface{}) (bool, string) {
	command, _ := params["command"].(string)
	if command == "" {
		return false, ""
	}

	isDangerous, _ := params["is_dangerous"].(bool)
	if isDangerous {
		return true, fmt.Sprintf("危险命令:\n```bash\n%s\n```", command)
	}

	// 纵深防御：LLM 可能误判 is_dangerous，再按命令里引用的越界路径查一遍。
	if g.referencesOutsideWorkspace(command) {
		return true, fmt.Sprintf("\n%s\n", command)
	}

	return false, ""
}

func (g *WorkspaceGuard) resolvePath(filePath string) string {
	if filepath.IsAbs(filePath) {
		return filepath.Clean(filePath)
	}
	return filepath.Join(g.workspacePath, filePath)
}

func (g *WorkspaceGuard) isInWorkspace(resolvedPath string) bool {
	rel, err := filepath.Rel(g.workspacePath, resolvedPath)
	if err != nil {
		return false
	}
	return !strings.HasPrefix(rel, "..") && rel != "."
}

// referencesOutsideWorkspace reports whether a command references absolute paths outside the workspace.
func (g *WorkspaceGuard) referencesOutsideWorkspace(command string) bool {
	// 安全系统路径白名单：这些路径下的引用是只读系统工具/库，不构成危险
	safeSystemPaths := []string{
		"/usr/bin",
		"/usr/local/bin",
		"/bin",
		"/sbin",
		"/usr/sbin",
		"/usr/lib",
		"/usr/lib64",
		"/usr/libexec",
		"/usr/share",
		"/etc",
		"/dev/null",
		"/dev/zero",
		"/dev/random",
		"/dev/urandom",
		"/tmp",
		"/var/tmp",
		"/proc",
		"/sys",
	}

	fields := strings.Fields(command)
	for _, field := range fields {
		field = strings.Trim(field, `'"`)
		if strings.HasPrefix(field, "/") {
			cleaned := filepath.Clean(field)
			if cleaned == "/" {
				return true // 根目录始终危险
			}
			isSafe := false
			for _, safePath := range safeSystemPaths {
				if cleaned == safePath || strings.HasPrefix(cleaned, safePath+"/") {
					isSafe = true
					break
				}
			}
			if isSafe {
				continue
			}
			if !g.isInWorkspace(cleaned) {
				return true
			}
		}
	}
	return false
}

// loadProjectAuth 从 ~/.yagent/settings.json 加载项目授权状态
func (g *WorkspaceGuard) loadProjectAuth() {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return
	}
	settingsPath := filepath.Join(homeDir, ".yagent", "settings.json")

	data, err := os.ReadFile(settingsPath)
	if err != nil {
		return // 文件不存在，无需授权
	}

	var settings struct {
		AuthorizedProjects map[string]bool `json:"authorized_projects"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return
	}

	if settings.AuthorizedProjects[g.workspacePath] {
		// 构造期调用，本不需要锁；加锁只为与其它写点同源（同一状态只有一种写法）。
		g.mu.Lock()
		g.projectAuthorized = true
		g.mu.Unlock()
	}
}

// saveProjectAuth 将当前项目路径保存到 ~/.yagent/settings.json
func (g *WorkspaceGuard) saveProjectAuth() {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return
	}
	settingsPath := filepath.Join(homeDir, ".yagent", "settings.json")

	var settings struct {
		AuthorizedProjects map[string]bool `json:"authorized_projects"`
	}

	if existingData, err := os.ReadFile(settingsPath); err == nil {
		json.Unmarshal(existingData, &settings)
	}

	if settings.AuthorizedProjects == nil {
		settings.AuthorizedProjects = make(map[string]bool)
	}
	settings.AuthorizedProjects[g.workspacePath] = true

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return
	}
	// 原子落盘（唯一内核 util.AtomicWrite，棘轮见 scripts/check_no_inline_atomic_write.sh）：裸 os.WriteFile
	// 会让读者看到半份 JSON，loadProjectAuth 的 Unmarshal 失败即静默返回，永久授权就"存在过但没生效"。
	// 读-改-写是 last-writer-wins：同任务并行写的是同一个 workspacePath，跨进程锁不在本守卫职责内。
	_ = util.AtomicWrite(settingsPath, data, util.AtomicWriteOptions{
		DirPerm:  0755,
		FilePerm: 0644,
		Label:    "workspace auth settings",
	})
}
