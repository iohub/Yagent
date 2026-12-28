// Package tui provides tool call and tool result rendering for the Bubble Tea TUI.
package tui

import "time"

// ToolStatus represents the lifecycle state of a tool call.
type ToolStatus int

const (
	ToolStatusPending  ToolStatus = iota // waiting to start
	ToolStatusRunning                    // currently executing
	ToolStatusSuccess                    // completed successfully
	ToolStatusError                      // completed with error
	ToolStatusCanceled                   // user-canceled
)

// ToolCallInfo holds parsed information about a tool call.
type ToolCallInfo struct {
	ID        string
	Name      string
	Arguments string // raw JSON arguments string
	Summary   string // extracted human-readable summary (file path, command, etc.)
}

// ToolResultInfo holds parsed information about a tool result.
type ToolResultInfo struct {
	ToolCallID string
	Name       string
	Content    string // raw result text
	IsError    bool
}

// ToolEntry tracks the complete lifecycle of a single tool call for rendering.
type ToolEntry struct {
	Call      ToolCallInfo
	Result    *ToolResultInfo
	Status    ToolStatus
	Timestamp time.Time
}

// NewToolEntry creates a new ToolEntry in Running state.
func NewToolEntry(call ToolCallInfo) *ToolEntry {
	return &ToolEntry{
		Call:      call,
		Status:    ToolStatusRunning,
		Timestamp: time.Now(),
	}
}

// SetResult updates the entry with a result and sets the appropriate status.
func (e *ToolEntry) SetResult(result ToolResultInfo) {
	e.Result = &result
	if result.IsError {
		e.Status = ToolStatusError
	} else {
		e.Status = ToolStatusSuccess
	}
}

// SetCanceled marks the tool as canceled.
func (e *ToolEntry) SetCanceled() {
	e.Status = ToolStatusCanceled
}

// TimelineKind 表示时间條目目的種類
type TimelineKind int

const (
	TimelineKindTool         TimelineKind = iota // 工具調用
	TimelineKindLLMCall                          // LLM 調用
	TimelineKindThinking                         // Agent 思考内容
	TimelineKindContextEvent                     // 上下文事件（壓縮、commit載等）
)

// TimelineEntry表示時間線面板中的一個執行條目
type TimelineEntry struct {
	ID         string           // 工具調用 ID 或合成 ID
	Kind       TimelineKind     // 條目種類
	Timestamp  time.Time        // 事件發生時間
	Status     ToolStatus       // 工具狀態
	Name       string           // 名稱，如 \"read_file\", \"llm_call\"
	Detail     string           // 仔細消息（檔案路徑、命令摘要等）
	Duration   time.Duration    // 執行耗時（完成後設定）
	IsError    bool             // 是否出錯
	SubEntries []*TimelineEntry // 連續相同類型工具調用的子條目
	// Agent 是产出这条的 Agent（事件 From）。空 = 该条来自不报身份的旧路径。
	Agent string
	// DelegationID 是这一条所属那轮委派的 tool_call_id（delegate_* 自己的 ID）。
	// Director 自己的调用与委派条目本身都是空；子 Agent 的每一条都非空，
	// 于是"这一轮里发生了什么"只能靠它归组 —— 子 Agent 的正文不进 Director 的记忆。
	DelegationID string
	// ProgressBytes 是「模型正在生成长工具参数」的累计字节数
	// （status_update + phase=tool_args）。只在 running 的 LLMCall 条目上非零；
	// 渲染期据此追加「生成参数 128KB · 12.3s」——耗时也取渲染期时间，不落字段。
	ProgressBytes int
	// ProgressPhase 是这条 running 条目收到的进度 phase
	// （llm.ToolArgsProgressPhase / llm.DelegateQueueProgressPhase /
	// llm.DelegateRunningProgressPhase）。渲染期由 formatTimelineProgress 据此选文案：
	// 委派排队显示「等待委派槽 <耗时>」、委派在跑显示「委派执行中 agent=… 已运行 …」；
	// 耗时一律取渲染期时间（100ms tick 免费刷新），不落字段 —— 委派执行那一支用
	// ProgressSince 当起算点（拿到并发槽那一刻），心跳带的 running_ms 会把它校回真实值。
	ProgressPhase string
	// ProgressAgent 是委派执行进度（delegate_running / delegate_started）的目标 Agent 名：
	// 时间线上那条工具行的 Agent 永远是 director，要显示「委派执行中 agent=devops」
	// 只能靠 payload 这一份。
	ProgressAgent string
	// ProgressSince 是「委派执行中」的起算时刻（拿到并发槽那一刻）。零值 = 没有起算点，
	// 此时渲染不显示「已运行 …」（而不是拿零时间去算出一个 5 万分钟的假耗时）。
	ProgressSince time.Time
}

// IsMergeableTool判定該工具是否可以被合併到前一條同類條目中。
// 目前只合併 read_file, list_dir, search_by_regex 這三類檔案操作工具。
func IsMergeableTool(name string) bool {
	switch name {
	case "read_file", "list_dir", "search_by_regex", "semantic_search":
		return true
	}
	return false
}

// MergedCount返回合併組的總條目數（自身 + 所有子條目）。
// 如果沒有子條目，返回 1。
func (e *TimelineEntry) MergedCount() int {
	return 1 + len(e.SubEntries)
}

// EffectiveStatus返回合併組的有效狀態。
// 如果沒有子條目，返回自身狀態。
// 如果有子條目：任一子條目為 Running 則整體 Running；
// 任一為 Error 則整體 Error；全部 Success 則整體 Success。
func (e *TimelineEntry) EffectiveStatus() ToolStatus {
	if len(e.SubEntries) == 0 {
		return e.Status
	}
	hasRunning := false
	hasError := false
	allDone := true
	for i := range e.SubEntries {
		sub := e.SubEntries[i]
		if sub.Status == ToolStatusRunning {
			hasRunning = true
		}
		if sub.IsError || sub.Status == ToolStatusError {
			hasError = true
		}
		if sub.Status != ToolStatusSuccess && sub.Status != ToolStatusError {
			allDone = false
		}
	}
	if hasError {
		return ToolStatusError
	}
	if hasRunning {
		return ToolStatusRunning
	}
	if allDone {
		return ToolStatusSuccess
	}
	return e.Status
}

// ThinklinkEntry 表示 thinklink 全屏视图中的条目
// （用户原始输入 / 各 Agent 的 Thought & Plan 块）。
type ThinklinkEntry struct {
	ID        string    // 条目唯一标识（后端 thinklink.Store 生成）
	Kind      string    // "user_input" 或 "thought_plan"
	Agent     string    // 产出该条目的 Agent（"Director" / "Coding-Agent" / "Browser-Agent"…）；旧 rollout 恢复时为空
	Content   string    // 用户原始输入 或 Thought & Plan 块原文
	Timestamp time.Time // 记录时间
	Step      int       // 记录发生时该 Agent 的步数（无则为 0）
	// RolloutOrdinal 是这条 entry 在其来源 rollout 文件里是第几条 thinklink_entry（0-based）——
	// fork（全屏按 b）靠它定位切点行，memory.ReadRolloutMemoryToThinklink 停在同一行上。
	// 只有 /resume 从 RolloutInfo.ThinklinkEntries 转换出来的条目带有效值（= 该条的下标）；
	// 实时事件与从消息块重建的条目一律 -1。
	RolloutOrdinal int
	// MemCut 是「按内存快照切」的 fork 切点：源 memory 快照的前 MemCut 条消息即该节点之前的
	// 上下文（>0 才有效；0 = 没有内存切点，如实时事件与 /resume 的 rollout 条目）。
	// 只有 applyRestoredMemory 从消息块重建的条目带值（:hist 载入的会话没有 rollout 文件，
	// 只能按消息边界切）：
	//   - user_input：该 human 消息下标 + 1（含这条用户输入自己）；
	//   - thought_plan：该 assistant 消息下标（不含这条 assistant 消息，与真实落盘序
	//     thinklink_entry 先于同 step 的 assistant response_item 一致）。
	MemCut int
}
