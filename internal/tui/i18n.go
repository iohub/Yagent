package tui

import "fmt"

type Language string

const (
	LangChinese Language = "zh"
	LangEnglish Language = "en"
)

// Translation strings for all UI text
type translations struct {
	Title                            string
	ProjectDirLabel                  string
	TaskDescLabel                    string
	ProjectDirPlaceholder            string
	TaskDescPlaceholder              string
	SubmitButton                     string
	QuitMessage                      string
	ValidationErrorEmptyProjectDir   string
	ValidationErrorInvalidProjectDir string
	ValidationErrorEmptyTaskDesc     string
	ValidationErrorShortTaskDesc     string
	LanguageButton                   string
	LanguageHelp                     string
	// New fields for tips content
	AskTips        string
	BeSpecificTips string
	CreateFileTips string
	HelpTips       string
	// Confirmation dialog
	ConfirmDialogHelp    string
	ConfirmQuitTitle     string
	ConfirmQuitMessage   string
	ConfirmCancelTitle   string
	ConfirmCancelMessage string
	ConfirmDialogYes     string
	ConfirmDialogNo      string
	// 授权确认弹窗选项
	ConfirmOptionAllow        string
	ConfirmOptionAllowTool    string
	ConfirmOptionAllowSession string
	ConfirmOptionAllowProject string
	ConfirmOptionDeny         string
	// 授权确认弹窗快捷方式
	ConfirmShortcutAllow        string
	ConfirmShortcutAllowTool    string
	ConfirmShortcutAllowSession string
	ConfirmShortcutAllowProject string
	ConfirmShortcutDeny         string
	// 授权确认弹窗 - 授权请求标题
	ConfirmAuthTitle   string
	ConfirmAuthWarning string
	// 退出/取消弹窗帮助文字
	ConfirmQuitHelp   string
	ConfirmCancelHelp string
	// 任务完成弹窗
	TaskCompleteTitle string
	TaskCompleteOK    string
	TaskCompleteHelp  string
	// Vim keybinding help dialog
	HelpDialogTitle   string
	HelpDialogContent string
	// Editor / command-line panel chrome
	EditorPanelLabel   string
	EditorHintEdit     string
	CmdlineHintIdle    string
	CmdlineHintEx      string
	CmdlineHintSearch  string
	CmdlinePlaceholder string
	SearchNoMatch      string
	// Delete history confirmation dialog
	DeleteConfirmTitle   string
	DeleteConfirmMessage string
	DeleteSuccess        string
	DeleteFailed         string
	// Timeline panel hints
	TimelineDetailHint string
	TimelineExpandHint string
	// Dashboard hints
	DashboardCollapseHint string
	DashboardExpandHint   string
	// Session tab hints —— 右上角 tab 行右侧的键帽组
	SessionTitlePrefix    string
	TabNewHint            string
	TabCloseHint          string
	TabModelHint          string
	TabRouteHint          string
	TabMaxReached         string
	TabCannotWhileRunning string
	TabCloseLastBlocked   string
	TabCleared            string
	TabClosed             string
	TabNewCreated         string
	// 决策面板家族（ASK/AUTH/ANSWER，docs/ask-panel-redesign.md）
	AskCustomOption     string
	AskFallbackQuestion string
	AskEmptyAnswer      string
	// 斜杠补全面板（tui_completion.go）：内置命令描述、两组组标题、底部操作提示
	SlashCmdDescHistory       string
	SlashCmdDescResume        string
	SlashCmdDescRs            string
	SlashCmdDescPause         string
	SlashCmdDescContinue      string
	SlashCmdDescSkills        string
	SlashCmdDescMcp           string
	SlashCmdDescPlasma        string
	SlashCmdDescProposals     string
	SlashCmdDescProfile       string
	CompletionGroupCmdLabel   string
	CompletionGroupSkillLabel string
	CompletionHintClose       string
	CompletionHintSelect      string
	CompletionHintSwitch      string
	// 命令响应与帮助（第二批）：命令分发通用提示、技能、配置档、plasma、proposals。
	// 键名沿用第一批的"按命令分组"口径（Profile* / Plasma* / Proposals* / Skill*），
	// 中文字面量与改动前逐字节一致 —— 中文用户看到的文案一个字都不许变。
	UnknownCommand  string
	SkillNotEnabled string
	SkillNotFound   string
	SkillRunning    string
	// `:profile` / `/profile`（tui_profile.go）
	ProfileListFailed    string
	ProfileNoneAvailable string
	ProfileInvalidName   string
	ProfileResolveFailed string
	ProfileNotFound      string
	ProfileStatFailed    string
	ProfileSaveFailed    string
	ProfileSwitchedBack  string
	ProfileSwitched      string
	// `/plasma`（tui_plasma.go）
	PlasmaHelp                  string
	PlasmaUsageExplain          string
	PlasmaUsagePromote          string
	PlasmaUnknownSubcommand     string
	PlasmaNoSuchAgent           string
	PlasmaLoadFailed            string
	PlasmaLoadFailedNoWrap      string
	PlasmaPromoteBlocked        string
	PlasmaPromoteAllowed        string
	PlasmaNoReport              string
	PlasmaReportUnreadable      string
	PlasmaEscalationNo          string
	PlasmaEscalationRequired    string
	PlasmaReportGradeLine       string
	PlasmaDiagnosticsHeading    string
	PlasmaNoDiagnostics         string
	PlasmaNoOutcomes            string
	PlasmaOutcomeCounts         string
	PlasmaFailedFixturesHeading string
	PlasmaFixtureRenderFailed   string
	PlasmaPromoteFailed         string
	PlasmaIndexUpdateFailed     string
	PlasmaPromoteRenderFailed   string
	// `/proposals`（tui_proposals.go）
	ProposalsHelp              string
	ProposalsUsageShow         string
	ProposalsUsageDecide       string
	ProposalsUnknownSubcommand string
	ProposalsEmptyList         string
	ProposalsEmptyHint         string
	ProposalsDirLabel          string
	ProposalsUnreadable        string
	ProposalsNoPending         string
	ProposalsDecidedSummary    string
	ProposalsBrokenHeading     string
	ProposalsFooter            string
	ProposalsEmptyProposal     string
	ProposalsPromptPathLine    string
	ProposalsEditableFields    string
	ProposalsRationaleHeading  string
	ProposalsEvidenceHeading   string
	ProposalsDiffHeading       string
	ProposalsNoDiff            string
	ProposalsDecideFooter      string
	ProposalsApproved          string
	ProposalsRejected          string
	ProposalsDecidedStatusLine string
	ProposalsNotFound          string
	ProposalsFailed            string
}

var langMap = map[Language]translations{
	LangChinese: {
		Title:                            "Yagent AI 助手",
		ProjectDirLabel:                  "项目目录",
		TaskDescLabel:                    "任务描述",
		ProjectDirPlaceholder:            "输入项目目录路径",
		TaskDescPlaceholder:              "",
		SubmitButton:                     "提交 (Alt+S)",
		QuitMessage:                      "\n再见！\n\n",
		ValidationErrorEmptyProjectDir:   "项目目录不能为空",
		ValidationErrorInvalidProjectDir: "项目目录不存在或不可访问",
		ValidationErrorEmptyTaskDesc:     "任务描述不能为空",
		ValidationErrorShortTaskDesc:     "任务描述太短，尽量更具体",
		LanguageButton:                   "切换语言",
		LanguageHelp:                     "在此按 Enter/L 切换中文/English",
		AskTips:                          "提问、编辑文件或运行命令。",
		BeSpecificTips:                   "尽量具体，效果更佳。",
		CreateFileTips:                   "创建 GEMINI.md 文件以定制你的交互。",
		HelpTips:                         "输入 / 选择技能命令。",
		ConfirmDialogHelp:                "↑↓ 切换 · Enter 确认 · 字母键快捷选择",
		ConfirmQuitTitle:                 "退出程序",
		ConfirmQuitMessage:               "确定要退出程序吗？",
		ConfirmCancelTitle:               "取消任务",
		ConfirmCancelMessage:             "确定要取消当前任务吗？",
		ConfirmDialogYes:                 "确认 (Enter)",
		ConfirmDialogNo:                  "取消 (Esc)",
		ConfirmOptionAllow:               "允许 (本次)",
		ConfirmOptionAllowTool:           "允许 (本工具会话)",
		ConfirmOptionAllowSession:        "允许 (本次会话全部)",
		ConfirmOptionAllowProject:        "允许 (项目全部)",
		ConfirmOptionDeny:                "拒绝",
		ConfirmShortcutAllow:             "Enter / a",
		ConfirmShortcutAllowTool:         "t",
		ConfirmShortcutAllowSession:      "s",
		ConfirmShortcutAllowProject:      "p",
		ConfirmShortcutDeny:              "d / Esc",
		ConfirmAuthTitle:                 "⚠️ 授权请求",
		ConfirmAuthWarning:               "此操作可能影响工作空间外的文件或系统环境。是否允许执行？",
		ConfirmQuitHelp:                  "←/→ 选择  Enter 确认  y/n",
		ConfirmCancelHelp:                "←/→ 选择  Enter 确认  y 确认  n/Esc 取消",
		TaskCompleteTitle:                "任务完成",
		TaskCompleteOK:                   "确定",
		TaskCompleteHelp:                 "按 ENTER 或 SPACE 关闭",
		EditorPanelLabel:                 "TASK",
		EditorHintEdit:                   "alt+s 提交 · esc 普通模式 · / 技能 · @ 文件 · ctrl+l 时间线 · ctrl+h 帮助",
		CmdlineHintIdle:                  "j/k 滚动 · u/d 半页 · gg/G 首尾 · / 搜索 · : 命令 · i 编辑 · ctrl+l 时间线 · alt+h 思考",
		CmdlineHintEx:                    "enter 执行 · esc 取消 · ↑/↓ 历史",
		CmdlineHintSearch:                "enter 搜索 · n/N 上下个 · esc 取消 · ↑/↓ 历史",
		CmdlinePlaceholder:               ": 执行命令    / 搜索日志",
		SearchNoMatch:                    "无匹配",
		HelpDialogTitle:                  "Vim 快捷键帮助",
		HelpDialogContent: "  导航:\n" +
			"    j / ↓          向下滚动一行\n" +
			"    k / ↑          向上滚动一行\n" +
			"    f / PageDown    向下翻页\n" +
			"    b / PageUp      向上翻页\n" +
			"    gg              跳到开头\n" +
			"    G               跳到末尾\n" +
			"  模式:\n" +
			"    i               进入编辑模式\n" +
			"    ctrl+e          进入命令模式\n" +
			"  命令行:\n" +
			"    :q              退出程序\n" +
			"    :help           显示命令帮助\n" +
			"    /pattern        搜索日志\n" +
			"  其他:\n" +
			"    ?               显示此帮助\n" +
			"    ctrl+c          强制退出\n" +
			"    alt+d         收缩 / 展开仪表盘",
		DeleteConfirmTitle:    "确认删除",
		DeleteConfirmMessage:  "确定要删除这条历史记录吗？此操作不可恢复。",
		DeleteSuccess:         "历史记录已删除",
		DeleteFailed:          "删除失败：",
		TimelineDetailHint:    "详情",
		TimelineExpandHint:    "全屏详情",
		DashboardCollapseHint: "收缩",
		DashboardExpandHint:   "展开",
		SessionTitlePrefix:    "会话",
		TabNewHint:            "新建",
		TabCloseHint:          "关闭",
		TabModelHint:          "模型",
		TabRouteHint:          "路由",
		TabMaxReached:         "已达到最大会话数 (10)",
		TabCannotWhileRunning: "任务运行中，无法切换/新建/清空会话",
		TabCloseLastBlocked:   "无法关闭最后一个会话",
		TabCleared:            "会话已清空",
		TabClosed:             "会话已关闭",
		TabNewCreated:         "已创建新会话",
		AskCustomOption:       "自由输入…",
		AskFallbackQuestion:   "需要你做一个决定",
		AskEmptyAnswer:        "答案不能为空：写点什么，或按 esc 取消",
		// 斜杠补全面板：中文字面量必须与改动前逐字节一致（老的硬编码文案就是这些）
		SlashCmdDescHistory:       "浏览历史任务",
		SlashCmdDescResume:        "恢复会话",
		SlashCmdDescRs:            "恢复会话（简写）",
		SlashCmdDescPause:         "暂停当前任务",
		SlashCmdDescContinue:      "继续当前任务",
		SlashCmdDescSkills:        "列出已加载的技能",
		SlashCmdDescMcp:           "查看 MCP server 状态",
		SlashCmdDescPlasma:        "plasma agent 账目（list/explain/promote）",
		SlashCmdDescProposals:     "内建 Agent prompt 提案（show/approve/reject）",
		SlashCmdDescProfile:       "切换 config 档（重启生效）",
		CompletionGroupCmdLabel:   "◆ 命令",
		CompletionGroupSkillLabel: "◇ 技能",
		CompletionHintClose:       "Esc 关闭",
		CompletionHintSelect:      "⏎ 选择",
		CompletionHintSwitch:      "Tab 切换",
		// 命令响应与帮助（第二批）：中文字面量与改动前逐字节一致，只有 UnknownCommand 例外
		// —— 它本来就是"英文头 + 中文尾"的混血，这一批把它拆成一份说得清的中英对。
		UnknownCommand:       "未知命令：%s（:help 或 ? 查看全部命令）",
		SkillNotEnabled:      "技能未启用（[skills] enable=false 或 YAGENT_SKILLS=0）",
		SkillNotFound:        "技能 %q 不存在",
		SkillRunning:         "正在执行 skill: %s",
		ProfileListFailed:    "读取配置档失败：%v",
		ProfileNoneAvailable: "没有可用的配置档",
		ProfileInvalidName:   "非法档名 %q：%v",
		ProfileResolveFailed: "无法解析档 %q：%v",
		ProfileNotFound:      "档 %q 不存在 — 用 :profile create %s 新建，或用 :profile 查看已有档",
		ProfileStatFailed:    "无法读取档 %q：%v",
		ProfileSaveFailed:    "写入配置档偏好失败：%v",
		ProfileSwitchedBack:  "已切回 %s — 重启 yagent 生效（本次进程继续使用 %s）",
		ProfileSwitched:      "已切换为 %s — 重启 yagent 生效（本次进程继续使用 %s）",
		PlasmaHelp: "/plasma                     这个帮助\n" +
			"/plasma list                列出已落盘的 plasma agent（name/hash/grade/score/runs）\n" +
			"/plasma explain <agent>     该 agent 的 report.json 诊断 + 失败夹具说明\n" +
			"/plasma promote <agent> [hash]  升档并把 index 指针指过去（样本不足会拒绝）\n" +
			"\n" +
			"说明：promote 的判据是 plasma.CanPromote（grade=verified 且 runs ≥ [plasma] promote_min_runs）；\n" +
			"被拒时不会动 index —— 一次失败的 promote 静默切换当前版本，比拒绝更危险。",
		PlasmaUsageExplain:          "用法：/plasma explain <agent>",
		PlasmaUsagePromote:          "用法：/plasma promote <agent> [hash]",
		PlasmaUnknownSubcommand:     "未知子命令 %q（/plasma help）",
		PlasmaNoSuchAgent:           "store 里没有 %q（/plasma list 看已落盘的 agent）",
		PlasmaLoadFailed:            "载入 %s@%s 失败：%w",
		PlasmaLoadFailedNoWrap:      "载入 %s@%s 失败：%v",
		PlasmaPromoteBlocked:        "promote: 不可 —— %s",
		PlasmaPromoteAllowed:        "promote: 可升档（/plasma promote %s）",
		PlasmaNoReport:              "report.json: 无（这份 hash 没落过诊断快照）",
		PlasmaReportUnreadable:      "report.json: 读不出来 —— %s",
		PlasmaEscalationNo:          "否",
		PlasmaEscalationRequired:    "需要（越权能力，升级未批准时自动委派不放行）",
		PlasmaReportGradeLine:       "报告 grade: %s    escalation_required: %s",
		PlasmaDiagnosticsHeading:    "诊断：",
		PlasmaNoDiagnostics:         "诊断：无（上次编译没有发射任何诊断）",
		PlasmaNoOutcomes:            "夹具：report.json 里没有逐条观测（5a 未跑）",
		PlasmaOutcomeCounts:         "夹具：%d 条，通过 %d 条，失败 %d 条",
		PlasmaFailedFixturesHeading: "失败夹具：",
		PlasmaFixtureRenderFailed:   "  （渲染失败：%s）",
		PlasmaPromoteFailed:         "升档失败：%s",
		PlasmaIndexUpdateFailed:     "改 index 失败：%s",
		PlasmaPromoteRenderFailed:   "promote 结果渲染失败：%s",
		ProposalsHelp: "/proposals                  列出待审批的提案（status=pending）\n" +
			"/proposals show <id>        该提案的 diff / 理由 / 证据\n" +
			"/proposals approve <id>     把 status 改成 approved（不动任何 prompt.md）\n" +
			"/proposals reject <id>      把 status 改成 rejected（不动任何 prompt.md）\n" +
			"\n" +
			"提案由 `yagent plasma propose` 生成，落在 [plasma] proposal_dir（默认 ~/.yagent/agents/proposals）。\n" +
			"批准也不自动 apply：内建 Agent 的 prompt 与 Go 代码要同时改。",
		ProposalsUsageShow:         "用法：/proposals show <id>",
		ProposalsUsageDecide:       "用法：/proposals %s <id>",
		ProposalsUnknownSubcommand: "未知子命令 %q（/proposals help）",
		ProposalsEmptyList:         "尚无提案（pending=0）",
		ProposalsEmptyHint:         "生成一份：yagent plasma propose --agent <内建 agent>",
		ProposalsDirLabel:          "目录：%s",
		ProposalsUnreadable:        "⚠ %s  读不出来：%v",
		ProposalsNoPending:         "没有待审批的提案（pending=0）",
		ProposalsDecidedSummary:    "另有 %d 份已判决（/proposals show <id>）：%s",
		ProposalsBrokenHeading:     "读不动的提案：",
		ProposalsFooter:            "审批只改提案 JSON 的 status 字段；不会改写任何 *.prompt.md。",
		ProposalsEmptyProposal:     "（提案为空）",
		ProposalsPromptPathLine:    "prompt:    %s（只显示路径，不读也不写）",
		ProposalsEditableFields:    "可改字段:  %s",
		ProposalsRationaleHeading:  "理由：",
		ProposalsEvidenceHeading:   "证据：",
		ProposalsDiffHeading:       "建议的改动（diff，仅供人读）：",
		ProposalsNoDiff:            "  （提案里没有 diff）",
		ProposalsDecideFooter:      "审批只改 status；不会改写任何 *.prompt.md。",
		ProposalsApproved:          "已批准",
		ProposalsRejected:          "已拒绝",
		ProposalsDecidedStatusLine: "✔ %s %s（只写了 status 字段；未改任何 *.prompt.md）",
		ProposalsNotFound:          "提案 %q 不存在（/proposals 看待审批列表）",
		ProposalsFailed:            "提案 %q 处理失败：%v",
	},
	LangEnglish: {
		Title:                            "Yagent AI Assistant",
		ProjectDirLabel:                  "Project Directory",
		TaskDescLabel:                    "Task Description",
		ProjectDirPlaceholder:            "Enter project directory path",
		TaskDescPlaceholder:              "",
		SubmitButton:                     "Submit (Alt+S)",
		QuitMessage:                      "\nGoodbye!\n\n",
		ValidationErrorEmptyProjectDir:   "Project directory cannot be empty",
		ValidationErrorInvalidProjectDir: "Project directory does not exist or is inaccessible",
		ValidationErrorEmptyTaskDesc:     "Task description cannot be empty",
		ValidationErrorShortTaskDesc:     "Task description is too short, please be more specific",
		LanguageButton:                   "Switch Language",
		LanguageHelp:                     "Press Enter/L here to toggle English/中文",
		AskTips:                          "Ask questions, edit files, or run commands.",
		BeSpecificTips:                   "Be specific for the best results.",
		CreateFileTips:                   "Create GEMINI.md files to customize interactions.",
		HelpTips:                         "Type / to select a skill command.",
		ConfirmDialogHelp:                "↑↓ navigate  ·  Enter confirm  ·  letter shortcuts",
		ConfirmQuitTitle:                 "Quit Program",
		ConfirmQuitMessage:               "Are you sure you want to quit?",
		ConfirmCancelTitle:               "Cancel Task",
		ConfirmCancelMessage:             "Are you sure you want to cancel the current task?",
		ConfirmDialogYes:                 "Confirm (Enter)",
		ConfirmDialogNo:                  "Cancel (Esc)",
		ConfirmOptionAllow:               "Allow (Once)",
		ConfirmOptionAllowTool:           "Allow (Tool Session)",
		ConfirmOptionAllowSession:        "Allow (All Session)",
		ConfirmOptionAllowProject:        "Allow (Project)",
		ConfirmOptionDeny:                "Deny",
		ConfirmShortcutAllow:             "Enter / a",
		ConfirmShortcutAllowTool:         "t",
		ConfirmShortcutAllowSession:      "s",
		ConfirmShortcutAllowProject:      "p",
		ConfirmShortcutDeny:              "d / Esc",
		ConfirmAuthTitle:                 "⚠️ Authorization Request",
		ConfirmAuthWarning:               "This operation may affect files or the system environment outside the workspace. Allow?",
		ConfirmQuitHelp:                  "←/→ navigate  Enter confirm  y/n",
		ConfirmCancelHelp:                "←/→ navigate  Enter confirm  y yes  n/Esc cancel",
		TaskCompleteTitle:                "Task Completed",
		TaskCompleteOK:                   "OK",
		TaskCompleteHelp:                 "Press ENTER or SPACE to close",
		EditorPanelLabel:                 "TASK",
		EditorHintEdit:                   "alt+s submit · esc normal · / skill · @ file · ctrl+l timeline · ctrl+h help",
		CmdlineHintIdle:                  "j/k scroll · u/d half · gg/G ends · / search · : cmd · i edit · ctrl+l timeline · alt+h think",
		CmdlineHintEx:                    "enter run · esc cancel · ↑/↓ history",
		CmdlineHintSearch:                "enter search · n/N next · esc cancel · ↑/↓ history",
		CmdlinePlaceholder:               ": run command    / search log",
		SearchNoMatch:                    "no match",
		HelpDialogTitle:                  "Vim Keybindings Help",
		HelpDialogContent: "  Navigation:\n" +
			"    j / ↓          scroll down one line\n" +
			"    k / ↑          scroll up one line\n" +
			"    f / PageDown   page down\n" +
			"    b / PageUp     page up\n" +
			"    gg             go to top\n" +
			"    G              go to bottom\n" +
			"  Mode:\n" +
			"    i              enter edit mode\n" +
			"    ctrl+e         enter command mode\n" +
			"  Command line:\n" +
			"    :q             quit\n" +
			"    :help          show command help\n" +
			"    /pattern       search log\n" +
			"  Other:\n" +
			"    ?              show this help\n" +
			"    ctrl+c         force quit\n" +
			"    alt+d         collapse / expand dashboard",
		DeleteConfirmTitle:    "Confirm Delete",
		DeleteConfirmMessage:  "Are you sure you want to delete this history entry? This action cannot be undone.",
		DeleteSuccess:         "History entry deleted",
		DeleteFailed:          "Delete failed: ",
		TimelineDetailHint:    "Detail",
		TimelineExpandHint:    "Fullscreen",
		DashboardCollapseHint: "collapse",
		DashboardExpandHint:   "expand",
		SessionTitlePrefix:    "Session",
		TabNewHint:            "New",
		TabCloseHint:          "Close",
		TabModelHint:          "Model",
		TabRouteHint:          "Route",
		TabMaxReached:         "Maximum sessions reached (10)",
		TabCannotWhileRunning: "Cannot switch/new/clear session while a task is running",
		TabCloseLastBlocked:   "Cannot close the last session",
		TabCleared:            "Session cleared",
		TabClosed:             "Session closed",
		TabNewCreated:         "New session created",
		AskCustomOption:       "Custom input…",
		AskFallbackQuestion:   "A decision is needed",
		AskEmptyAnswer:        "Answer cannot be empty: type something, or press esc to cancel",
		// 斜杠补全面板
		SlashCmdDescHistory:       "Browse task history",
		SlashCmdDescResume:        "Resume a session",
		SlashCmdDescRs:            "Resume a session (alias)",
		SlashCmdDescPause:         "Pause the current task",
		SlashCmdDescContinue:      "Continue the current task",
		SlashCmdDescSkills:        "List loaded skills",
		SlashCmdDescMcp:           "Show MCP server status",
		SlashCmdDescPlasma:        "plasma agent ledger (list/explain/promote)",
		SlashCmdDescProposals:     "Built-in agent prompt proposals (show/approve/reject)",
		SlashCmdDescProfile:       "Switch config profile (takes effect after restart)",
		CompletionGroupCmdLabel:   "◆ Commands",
		CompletionGroupSkillLabel: "◇ Skills",
		CompletionHintClose:       "Esc close",
		CompletionHintSelect:      "⏎ select",
		CompletionHintSwitch:      "Tab switch",
		// 命令响应与帮助（第二批）：占位符的顺序与个数必须与中文那一档逐一对齐
		// —— 换语言只换文案，不许换参数含义。
		UnknownCommand:       "Unknown command: %s (see :help or ? for all commands)",
		SkillNotEnabled:      "Skills are disabled ([skills] enable=false or YAGENT_SKILLS=0)",
		SkillNotFound:        "No such skill %q",
		SkillRunning:         "Running skill: %s",
		ProfileListFailed:    "Cannot list config profiles: %v",
		ProfileNoneAvailable: "No config profiles available",
		ProfileInvalidName:   "Invalid profile name %q: %v",
		ProfileResolveFailed: "Cannot resolve profile %q: %v",
		ProfileNotFound:      "profile %q not found — create it with :profile create %s, or :profile to see existing profiles",
		ProfileStatFailed:    "Cannot stat profile %q: %v",
		ProfileSaveFailed:    "Failed to save the profile preference: %v",
		ProfileSwitchedBack:  "Active profile set back to %s — restart yagent to apply (this process keeps using %s)",
		ProfileSwitched:      "Active profile set to %s — restart yagent to apply (this process keeps using %s)",
		PlasmaHelp: "/plasma                     this help\n" +
			"/plasma list                list the plasma agents on disk (name/hash/grade/score/runs)\n" +
			"/plasma explain <agent>     report.json diagnostics + failing fixture details for the agent\n" +
			"/plasma promote <agent> [hash]  promote and repoint the index (refused when runs are insufficient)\n" +
			"\n" +
			"Note: promote is gated by plasma.CanPromote (grade=verified and runs ≥ [plasma] promote_min_runs);\n" +
			"a refused promote leaves the index untouched — a silent switch of the live version is more dangerous than a refusal.",
		PlasmaUsageExplain:          "Usage: /plasma explain <agent>",
		PlasmaUsagePromote:          "Usage: /plasma promote <agent> [hash]",
		PlasmaUnknownSubcommand:     "Unknown subcommand %q (/plasma help)",
		PlasmaNoSuchAgent:           "no such agent %q in the store (see /plasma list for agents on disk)",
		PlasmaLoadFailed:            "failed to load %s@%s: %w",
		PlasmaLoadFailedNoWrap:      "failed to load %s@%s: %v",
		PlasmaPromoteBlocked:        "promote: blocked — %s",
		PlasmaPromoteAllowed:        "promote: eligible (/plasma promote %s)",
		PlasmaNoReport:              "report.json: none (no diagnostic snapshot was ever written for this hash)",
		PlasmaReportUnreadable:      "report.json: unreadable — %s",
		PlasmaEscalationNo:          "no",
		PlasmaEscalationRequired:    "required (privileged capability — auto-delegation is blocked until escalation is approved)",
		PlasmaReportGradeLine:       "report grade: %s    escalation_required: %s",
		PlasmaDiagnosticsHeading:    "Diagnostics:",
		PlasmaNoDiagnostics:         "Diagnostics: none (the last compile emitted no diagnostics)",
		PlasmaNoOutcomes:            "Fixtures: report.json has no per-item outcomes (5a never ran)",
		PlasmaOutcomeCounts:         "Fixtures: %d total, %d passed, %d failed",
		PlasmaFailedFixturesHeading: "Failing fixtures:",
		PlasmaFixtureRenderFailed:   "  (render failed: %s)",
		PlasmaPromoteFailed:         "promote failed: %s",
		PlasmaIndexUpdateFailed:     "failed to update the index: %s",
		PlasmaPromoteRenderFailed:   "failed to render the promote result: %s",
		ProposalsHelp: "/proposals                  list the proposals awaiting review (status=pending)\n" +
			"/proposals show <id>        that proposal's diff / rationale / evidence\n" +
			"/proposals approve <id>     set status to approved (no prompt.md is touched)\n" +
			"/proposals reject <id>      set status to rejected (no prompt.md is touched)\n" +
			"\n" +
			"Proposals are generated by `yagent plasma propose` and land in [plasma] proposal_dir (default ~/.yagent/agents/proposals).\n" +
			"Approval does not auto-apply either: a built-in agent's prompt and its Go code must change together.",
		ProposalsUsageShow:         "Usage: /proposals show <id>",
		ProposalsUsageDecide:       "Usage: /proposals %s <id>",
		ProposalsUnknownSubcommand: "Unknown subcommand %q (/proposals help)",
		ProposalsEmptyList:         "No proposals yet (pending=0)",
		ProposalsEmptyHint:         "Create one: yagent plasma propose --agent <built-in agent>",
		ProposalsDirLabel:          "Directory: %s",
		ProposalsUnreadable:        "⚠ %s  unreadable: %v",
		ProposalsNoPending:         "No proposals awaiting review (pending=0)",
		ProposalsDecidedSummary:    "%d more already decided (/proposals show <id>): %s",
		ProposalsBrokenHeading:     "Unreadable proposals:",
		ProposalsFooter:            "Reviewing only changes the status field of the proposal JSON; no *.prompt.md is ever rewritten.",
		ProposalsEmptyProposal:     "(empty proposal)",
		ProposalsPromptPathLine:    "prompt:    %s (path is shown only — never read, never written)",
		ProposalsEditableFields:    "editable:  %s",
		ProposalsRationaleHeading:  "Rationale:",
		ProposalsEvidenceHeading:   "Evidence:",
		ProposalsDiffHeading:       "Proposed change (diff, for human review):",
		ProposalsNoDiff:            "  (the proposal carries no diff)",
		ProposalsDecideFooter:      "Reviewing only changes status; no *.prompt.md is ever rewritten.",
		ProposalsApproved:          "Approved",
		ProposalsRejected:          "Rejected",
		ProposalsDecidedStatusLine: "✔ %s %s (only the status field was written; no *.prompt.md was touched)",
		ProposalsNotFound:          "proposal %q does not exist (see /proposals for the review queue)",
		ProposalsFailed:            "proposal %q failed: %v",
	},
}

// LanguageManager handles language selection and translation
type LanguageManager struct {
	currentLang Language
}

func NewLanguageManager() *LanguageManager {
	return &LanguageManager{currentLang: LangEnglish} // Default to English
}

// InitLangManager creates and assigns a new LanguageManager to the global langManager.
// Called by main.go's init() to initialize the TUI language manager.
func InitLangManager() {
	if langManager == nil {
		langManager = NewLanguageManager()
	}
}

// trText 是 langManager 的 nil 安全外壳，给包级渲染路径用。
//
// langManager.GetText 是值接收者方法：langManager 为 nil 时解引用 currentLang 直接 panic。
// 补全列表组装（skillCompletionItems）与组头渲染（completionGroupHeader）都是包级函数，
// 单测可以根本不走 InitLangManager 就调到它们（见 slash_skill_test.go），所以调用点
// 一律走这里，别直接调 langManager.GetText。
//
// 没初始化时退回默认语言（英文，与 NewLanguageManager 同一取向），并且仍然走 GetText ——
// 缺键的 [Missing translation: key] 语义保持一致，不会静默变成空串。
func trText(key string) string {
	if langManager != nil {
		return langManager.GetText(key)
	}
	return NewLanguageManager().GetText(key)
}

func (lm *LanguageManager) SetLanguage(lang Language) {
	if _, exists := langMap[lang]; exists {
		lm.currentLang = lang
	}
}

func (lm *LanguageManager) GetText(key string) string {
	translations := langMap[lm.currentLang]
	switch key {
	case "Title":
		return translations.Title
	case "ProjectDirLabel":
		return translations.ProjectDirLabel
	case "TaskDescLabel":
		return translations.TaskDescLabel
	case "ProjectDirPlaceholder":
		return translations.ProjectDirPlaceholder
	case "TaskDescPlaceholder":
		return translations.TaskDescPlaceholder
	case "SubmitButton":
		return translations.SubmitButton
	case "QuitMessage":
		return translations.QuitMessage
	case "ValidationErrorEmptyProjectDir":
		return translations.ValidationErrorEmptyProjectDir
	case "ValidationErrorInvalidProjectDir":
		return translations.ValidationErrorInvalidProjectDir
	case "ValidationErrorEmptyTaskDesc":
		return translations.ValidationErrorEmptyTaskDesc
	case "ValidationErrorShortTaskDesc":
		return translations.ValidationErrorShortTaskDesc
	case "LanguageButton":
		return translations.LanguageButton
	case "LanguageHelp":
		return translations.LanguageHelp
	case "AskTips":
		return translations.AskTips
	case "BeSpecificTips":
		return translations.BeSpecificTips
	case "CreateFileTips":
		return translations.CreateFileTips
	case "HelpTips":
		return translations.HelpTips
	case "ConfirmDialogHelp":
		return translations.ConfirmDialogHelp
	case "ConfirmQuitTitle":
		return translations.ConfirmQuitTitle
	case "ConfirmQuitMessage":
		return translations.ConfirmQuitMessage
	case "ConfirmCancelTitle":
		return translations.ConfirmCancelTitle
	case "ConfirmCancelMessage":
		return translations.ConfirmCancelMessage
	case "ConfirmDialogYes":
		return translations.ConfirmDialogYes
	case "ConfirmDialogNo":
		return translations.ConfirmDialogNo
	case "ConfirmOptionAllow":
		return translations.ConfirmOptionAllow
	case "ConfirmOptionAllowTool":
		return translations.ConfirmOptionAllowTool
	case "ConfirmOptionAllowSession":
		return translations.ConfirmOptionAllowSession
	case "ConfirmOptionAllowProject":
		return translations.ConfirmOptionAllowProject
	case "ConfirmOptionDeny":
		return translations.ConfirmOptionDeny
	case "ConfirmShortcutAllow":
		return translations.ConfirmShortcutAllow
	case "ConfirmShortcutAllowTool":
		return translations.ConfirmShortcutAllowTool
	case "ConfirmShortcutAllowSession":
		return translations.ConfirmShortcutAllowSession
	case "ConfirmShortcutAllowProject":
		return translations.ConfirmShortcutAllowProject
	case "ConfirmShortcutDeny":
		return translations.ConfirmShortcutDeny
	case "ConfirmAuthTitle":
		return translations.ConfirmAuthTitle
	case "ConfirmAuthWarning":
		return translations.ConfirmAuthWarning
	case "ConfirmQuitHelp":
		return translations.ConfirmQuitHelp
	case "ConfirmCancelHelp":
		return translations.ConfirmCancelHelp
	case "TaskCompleteTitle":
		return translations.TaskCompleteTitle
	case "TaskCompleteOK":
		return translations.TaskCompleteOK
	case "TaskCompleteHelp":
		return translations.TaskCompleteHelp
	case "HelpDialogTitle":
		return translations.HelpDialogTitle
	case "HelpDialogContent":
		return translations.HelpDialogContent
	case "EditorPanelLabel":
		return translations.EditorPanelLabel
	case "EditorHintEdit":
		return translations.EditorHintEdit
	case "CmdlineHintIdle":
		return translations.CmdlineHintIdle
	case "CmdlineHintEx":
		return translations.CmdlineHintEx
	case "CmdlineHintSearch":
		return translations.CmdlineHintSearch
	case "CmdlinePlaceholder":
		return translations.CmdlinePlaceholder
	case "SearchNoMatch":
		return translations.SearchNoMatch
	case "DeleteConfirmTitle":
		return translations.DeleteConfirmTitle
	case "DeleteConfirmMessage":
		return translations.DeleteConfirmMessage
	case "DeleteSuccess":
		return translations.DeleteSuccess
	case "DeleteFailed":
		return translations.DeleteFailed
	case "TimelineDetailHint":
		return translations.TimelineDetailHint
	case "TimelineExpandHint":
		return translations.TimelineExpandHint
	case "DashboardCollapseHint":
		return translations.DashboardCollapseHint
	case "DashboardExpandHint":
		return translations.DashboardExpandHint
	case "SessionTitlePrefix":
		return translations.SessionTitlePrefix
	case "TabNewHint":
		return translations.TabNewHint
	case "TabCloseHint":
		return translations.TabCloseHint
	case "TabModelHint":
		return translations.TabModelHint
	case "TabRouteHint":
		return translations.TabRouteHint
	case "TabMaxReached":
		return translations.TabMaxReached
	case "TabCannotWhileRunning":
		return translations.TabCannotWhileRunning
	case "TabCloseLastBlocked":
		return translations.TabCloseLastBlocked
	case "TabCleared":
		return translations.TabCleared
	case "TabClosed":
		return translations.TabClosed
	case "TabNewCreated":
		return translations.TabNewCreated
	case "AskCustomOption":
		return translations.AskCustomOption
	case "AskFallbackQuestion":
		return translations.AskFallbackQuestion
	case "AskEmptyAnswer":
		return translations.AskEmptyAnswer
	case "SlashCmdDescHistory":
		return translations.SlashCmdDescHistory
	case "SlashCmdDescResume":
		return translations.SlashCmdDescResume
	case "SlashCmdDescRs":
		return translations.SlashCmdDescRs
	case "SlashCmdDescPause":
		return translations.SlashCmdDescPause
	case "SlashCmdDescContinue":
		return translations.SlashCmdDescContinue
	case "SlashCmdDescSkills":
		return translations.SlashCmdDescSkills
	case "SlashCmdDescMcp":
		return translations.SlashCmdDescMcp
	case "SlashCmdDescPlasma":
		return translations.SlashCmdDescPlasma
	case "SlashCmdDescProposals":
		return translations.SlashCmdDescProposals
	case "SlashCmdDescProfile":
		return translations.SlashCmdDescProfile
	case "CompletionGroupCmdLabel":
		return translations.CompletionGroupCmdLabel
	case "CompletionGroupSkillLabel":
		return translations.CompletionGroupSkillLabel
	case "CompletionHintClose":
		return translations.CompletionHintClose
	case "CompletionHintSelect":
		return translations.CompletionHintSelect
	case "CompletionHintSwitch":
		return translations.CompletionHintSwitch
	case "UnknownCommand":
		return translations.UnknownCommand
	case "SkillNotEnabled":
		return translations.SkillNotEnabled
	case "SkillNotFound":
		return translations.SkillNotFound
	case "SkillRunning":
		return translations.SkillRunning
	case "ProfileListFailed":
		return translations.ProfileListFailed
	case "ProfileNoneAvailable":
		return translations.ProfileNoneAvailable
	case "ProfileInvalidName":
		return translations.ProfileInvalidName
	case "ProfileResolveFailed":
		return translations.ProfileResolveFailed
	case "ProfileNotFound":
		return translations.ProfileNotFound
	case "ProfileStatFailed":
		return translations.ProfileStatFailed
	case "ProfileSaveFailed":
		return translations.ProfileSaveFailed
	case "ProfileSwitchedBack":
		return translations.ProfileSwitchedBack
	case "ProfileSwitched":
		return translations.ProfileSwitched
	case "PlasmaHelp":
		return translations.PlasmaHelp
	case "PlasmaUsageExplain":
		return translations.PlasmaUsageExplain
	case "PlasmaUsagePromote":
		return translations.PlasmaUsagePromote
	case "PlasmaUnknownSubcommand":
		return translations.PlasmaUnknownSubcommand
	case "PlasmaNoSuchAgent":
		return translations.PlasmaNoSuchAgent
	case "PlasmaLoadFailed":
		return translations.PlasmaLoadFailed
	case "PlasmaLoadFailedNoWrap":
		return translations.PlasmaLoadFailedNoWrap
	case "PlasmaPromoteBlocked":
		return translations.PlasmaPromoteBlocked
	case "PlasmaPromoteAllowed":
		return translations.PlasmaPromoteAllowed
	case "PlasmaNoReport":
		return translations.PlasmaNoReport
	case "PlasmaReportUnreadable":
		return translations.PlasmaReportUnreadable
	case "PlasmaEscalationNo":
		return translations.PlasmaEscalationNo
	case "PlasmaEscalationRequired":
		return translations.PlasmaEscalationRequired
	case "PlasmaReportGradeLine":
		return translations.PlasmaReportGradeLine
	case "PlasmaDiagnosticsHeading":
		return translations.PlasmaDiagnosticsHeading
	case "PlasmaNoDiagnostics":
		return translations.PlasmaNoDiagnostics
	case "PlasmaNoOutcomes":
		return translations.PlasmaNoOutcomes
	case "PlasmaOutcomeCounts":
		return translations.PlasmaOutcomeCounts
	case "PlasmaFailedFixturesHeading":
		return translations.PlasmaFailedFixturesHeading
	case "PlasmaFixtureRenderFailed":
		return translations.PlasmaFixtureRenderFailed
	case "PlasmaPromoteFailed":
		return translations.PlasmaPromoteFailed
	case "PlasmaIndexUpdateFailed":
		return translations.PlasmaIndexUpdateFailed
	case "PlasmaPromoteRenderFailed":
		return translations.PlasmaPromoteRenderFailed
	case "ProposalsHelp":
		return translations.ProposalsHelp
	case "ProposalsUsageShow":
		return translations.ProposalsUsageShow
	case "ProposalsUsageDecide":
		return translations.ProposalsUsageDecide
	case "ProposalsUnknownSubcommand":
		return translations.ProposalsUnknownSubcommand
	case "ProposalsEmptyList":
		return translations.ProposalsEmptyList
	case "ProposalsEmptyHint":
		return translations.ProposalsEmptyHint
	case "ProposalsDirLabel":
		return translations.ProposalsDirLabel
	case "ProposalsUnreadable":
		return translations.ProposalsUnreadable
	case "ProposalsNoPending":
		return translations.ProposalsNoPending
	case "ProposalsDecidedSummary":
		return translations.ProposalsDecidedSummary
	case "ProposalsBrokenHeading":
		return translations.ProposalsBrokenHeading
	case "ProposalsFooter":
		return translations.ProposalsFooter
	case "ProposalsEmptyProposal":
		return translations.ProposalsEmptyProposal
	case "ProposalsPromptPathLine":
		return translations.ProposalsPromptPathLine
	case "ProposalsEditableFields":
		return translations.ProposalsEditableFields
	case "ProposalsRationaleHeading":
		return translations.ProposalsRationaleHeading
	case "ProposalsEvidenceHeading":
		return translations.ProposalsEvidenceHeading
	case "ProposalsDiffHeading":
		return translations.ProposalsDiffHeading
	case "ProposalsNoDiff":
		return translations.ProposalsNoDiff
	case "ProposalsDecideFooter":
		return translations.ProposalsDecideFooter
	case "ProposalsApproved":
		return translations.ProposalsApproved
	case "ProposalsRejected":
		return translations.ProposalsRejected
	case "ProposalsDecidedStatusLine":
		return translations.ProposalsDecidedStatusLine
	case "ProposalsNotFound":
		return translations.ProposalsNotFound
	case "ProposalsFailed":
		return translations.ProposalsFailed
	default:
		return fmt.Sprintf("[Missing translation: %s]", key)
	}
}
