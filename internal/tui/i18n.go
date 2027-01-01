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
	default:
		return fmt.Sprintf("[Missing translation: %s]", key)
	}
}
