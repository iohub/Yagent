package tui

// tui_thinklink_fork.go — thinklink 全屏按 b 键 fork 新会话。
//
// fork = "以某个 thinklink 节点为切点，把截至那一刻的历史装进一个全新会话"。
// 切点有两条来源，取决于这个会话的历史是从哪儿来的：
//
//	A. rollout 行序（/resume 恢复的会话）：记忆来自 memory.ReadRolloutMemoryToThinklink
//	   的前缀读，thinklink 日志取原 tab 的同一段快照（带原始 ID 与 RolloutOrdinal，
//	   所以新会话还能继续 fork）。坐标是 RolloutOrdinal，异步读文件。
//	B. 内存快照的消息边界（:hist 载入的会话）：它没有 rollout 文件（rolloutSourcePath 被
//	   applyRestoredMemory 置空），但 m.currentTask.Memory 就是那份 ConversationMemory，
//	   条目本来就是从它的 Snapshot() 逐条重建的 ⇒ 按"前 MemCut 条消息"切即可。同步完成。
//
// 两条路径共用 openForkTab：差异只在"记忆与条目怎么算出来"，落 tab 的每一步都一样。
//
// 与 /resume 的三处刻意不同（写在这里是因为它们都是"照抄 restoreFromRollout 就会错"的地方）：
//  1. 不 adoptRestoredBoard —— fork 是新会话，便签板用 tab 自己的新 uuid，与原会话互不干扰；
//  2. 不挂断点弹框、不置 resumedFromRollout —— 这是新任务，不是"续跑被打断的会话"；
//  3. taskID 必须另起（后缀 + 短 uuid）—— 沿用原 taskID 会让 taskManager 里两个任务同 ID。
//
// 还有一处 fork 独有的修补（只对 rollout 路径成立）：切点节点若是 user_input，要把该节点的
// Content 补回会话。真实 rollout 里 Director 先写 thinklink_entry(user_input)、再写 human 的
// response_item（director/planner_run.go 的 AddUserInput → seedHumanInput），按行切到那条
// thinklink_entry 恰好把这条用户输入自己切掉 —— node #0 的前缀是 0 条消息，不补的话"选第一个
// 节点"永远失败。memory 路径没有这个问题：MemCut 对 user_input 就是"下标 + 1"，自带这条输入。
// memory 侧配合：切点命中而前缀为空是合法结果（空记忆 + nil error），见 ReadRolloutMemoryToThinklink。

import (
	"fmt"
	"path/filepath"
	"strings"

	"yagent/internal/memory"

	tea "charm.land/bubbletea/v2"
	"github.com/google/uuid"
)

// forkRolloutMsg 是"前缀读"的异步结果。与 rolloutRestoreMsg 分开而不是复用：那个 msg 一到就
// 无条件 restoreFromRollout（接管原便签板、挂中断弹框、把会话身份换回原 task），fork 要的正相反。
type forkRolloutMsg struct {
	mem     *memory.ConversationMemory
	info    memory.RolloutInfo
	err     error
	path    string
	ordinal int
	// tabID 是发起 fork 时活动 tab 的 id（0 = 模型里还没有 tab）：到达时对不上就放弃 ——
	// 期间用户可能已经切走或新开了 tab，那时拿的就是别人的 thinklink 日志当快照。
	tabID int
}

// loadForkRolloutCmd 把前缀读扔到消息循环之外。路径/序号先落到局部变量再进闭包：
// cmd 跑在另一条 goroutine 上，闭包里读 m 就是数据竞争。
func loadForkRolloutCmd(path string, ordinal, tabID int) tea.Cmd {
	return func() tea.Msg {
		mem, info, err := memory.ReadRolloutMemoryToThinklink(path, ordinal, memory.DefaultRolloutReadOptions())
		return forkRolloutMsg{mem: mem, info: info, err: err, path: path, ordinal: ordinal, tabID: tabID}
	}
}

// startThinklinkFork 是全屏里 b 键的处理：校验前置条件，再按切点来源分派。
// 不满足时写一条 thinklinkNotice（渲染在全屏底栏），绝不"按了没反应"。
func (m *model) startThinklinkFork() tea.Cmd {
	if m.forkPending {
		m.thinklinkNotice = "Fork already in progress…"
		return nil
	}
	visible := thinklinkVisibleEntries(m)
	if m.thinklinkCursor < 0 || m.thinklinkCursor >= len(visible) {
		m.thinklinkNotice = "Fork unavailable: no thinklink node selected"
		return nil
	}
	entry := visible[m.thinklinkCursor]
	// 两条切点来源二选一：rollout 行序（/resume 会话）或内存快照消息边界（:hist 会话）。
	// 都拿不到就没有切点 —— 文案里同时点出 rollout 与 memory，是因为两种缺失都可能发生。
	canRollout := m.rolloutSourcePath != "" && entry.RolloutOrdinal >= 0
	canMemory := entry.MemCut > 0
	if !canRollout && !canMemory {
		m.thinklinkNotice = "Fork unavailable: this node has no rollout position and no memory cut"
		return nil
	}
	// 与 ctrl+t 同一条上限（tab 栏在 maxTabs 处就画不下新 chip 了）：fork 也是开 tab，
	// 不拦的话连按几次能把 tab 数顶过上限，而界面上没有任何地方说得出为什么。
	// maxTabs<=0 是测试夹具的"未设上限"，不参与判断。
	if m.maxTabs > 0 && len(m.sessionTabs) >= m.maxTabs {
		m.thinklinkNotice = fmt.Sprintf("Fork unavailable: tab limit reached (%d)", m.maxTabs)
		return nil
	}
	if canRollout {
		m.forkPending = true
		return loadForkRolloutCmd(m.rolloutSourcePath, entry.RolloutOrdinal, m.activeTabID())
	}
	// memory 切点没有 IO 要等，同步落 tab：先退出全屏（新 tab 的正文不该压在全屏下面），
	// 与 forkRolloutMsg 分支（fullscreen handler 里先 exitThinklinkMode）同序。
	if m.currentTask == nil || m.currentTask.Memory == nil {
		m.thinklinkNotice = "Fork unavailable: no session memory to fork from"
		return nil
	}
	exitThinklinkMode(m)
	m.forkFromMemoryCut(entry)
	return nil
}

// forkPlan 是一次 fork 的完整输入：openForkTab 只负责"把这份计划落成一个新 tab"，
// 两条切点来源各自算完计划后都调它。
type forkPlan struct {
	mem     *memory.ConversationMemory // fork 会话的记忆（已截断）
	entries []ThinklinkEntry           // fork 会话的 thinklink 快照（含选中节点）
	// baseTaskID 是新 taskID 的前缀；projectDir 是新任务的目录；agentName 给
	// applyRolloutRunState 用（memory 路径没有 rollout 统计，用不到）。
	baseTaskID  string
	projectDir  string
	agentName   string
	rolloutPath string              // "" = memory fork（新会话没有 rollout 来源）
	info        *memory.RolloutInfo // rollout 路径才有；nil 时跳过 applyRolloutRunState
	nodeOrdinal int                 // 切点节点序号（标题 / taskID / infoMsg 都按 +1 显示）
}

// openForkTab 把一份 forkPlan 落成新 tab。两条路径共用，顺序是硬契约：
// 先 saveActiveSession（此刻 m 还是原 tab）、再开新 tab 并 restoreSessionTab、
// 最后才让 applyRestoredMemory 覆写活动状态。
func (m *model) openForkTab(p forkPlan) {
	// 1) 原 tab 落袋 → 新 tab 上位（newSessionTab 自带新 uuid sessionID = 新便签板）。
	m.saveActiveSession()
	tab := m.newSessionTab(m.nextTabID, fmt.Sprintf("Fork #%d", p.nodeOrdinal+1))
	m.sessionTabs = append(m.sessionTabs, tab)
	m.activeSessionIdx = len(m.sessionTabs) - 1
	m.nextTabID++
	m.restoreSessionTab(m.activeSessionIdx)

	// 2) 截断记忆装进新会话。taskID 必须唯一：后缀 + 短 uuid，否则 taskManager 里两个任务同 ID，
	//    :hist 与任务列表会互相覆盖。
	forkTaskID := fmt.Sprintf("%s-fork%d-%s", p.baseTaskID, p.nodeOrdinal+1, uuid.New().String()[:8])
	applyRestoredMemory(m, p.mem, forkTaskID, p.projectDir, "Forked")
	if p.info != nil {
		applyRolloutRunState(m, *p.info, p.agentName)
	}

	// 3) thinklink 用快照覆盖（applyRestoredMemory 从消息块重建的那份切点坐标与本快照对不上）。
	m.thinklinkEntries = p.entries
	m.thinklinkAgentFilter = ""
	m.thinklinkCursor = len(p.entries) - 1
	if m.thinklinkCursor < 0 {
		m.thinklinkCursor = 0
	}

	// 4) rollout 来源：rollout fork 仍指向同一份文件（还能再 fork）；memory fork 没有文件，
	//    置空 —— 但快照里的条目自带 MemCut，新会话照样能继续按内存切。
	//    撤掉 applyRestoredMemory 置的续跑标记：fork 是新会话，不是"续跑被中断的会话"。
	m.rolloutSourcePath = p.rolloutPath
	m.resumedFromRollout = false
	m.resumedDelegationPath = ""

	// 消息数用传进来那份 memory 的 Size()，不是 info.Messages —— 后者是"前缀读解析出几条"，
	// 不含补回的 user_input，报出来的数会和用户在新会话里看到的条数对不上。
	m.setInfoMsg(fmt.Sprintf("Forked at thinklink node #%d (%d messages)", p.nodeOrdinal+1, p.mem.Size()))
}

// handleForkRolloutMsg 落地 rollout 路径的 fork。两条路由（全屏分支与主 Update 兜底）都调它，
// 所以 forkPending 的清零点在这里，不在调用方 —— 写在调用方就会漏掉其中一条，旗标一挂永不清。
func (m *model) handleForkRolloutMsg(msg forkRolloutMsg) {
	m.forkPending = false
	if msg.err != nil {
		m.setInfoMsg("Fork failed: " + msg.err.Error())
		return
	}
	if m.activeTabID() != msg.tabID {
		m.setInfoMsg("Fork cancelled: the active tab changed while reading the rollout")
		return
	}
	if m.rolloutSourcePath != msg.path {
		m.setInfoMsg("Fork cancelled: the active session no longer points at that rollout")
		return
	}
	if msg.mem == nil {
		m.setInfoMsg("Fork failed: nothing before this thinklink node")
		return
	}

	// 0) 切点节点若是一条 user_input，把它自己补回会话。
	//    真实 rollout 的落盘序是 thinklink_entry(user_input) → human 的 response_item
	//    （director/planner_run.go：AddUserInput 在 seedHumanInput 之前），所以按行切到那条
	//    thinklink_entry 恰好会把这条用户输入切掉 —— node #0 的前缀更是 0 条消息。
	//    切点节点里存的就是用户原话，补回去才是"截至该节点可用的上下文"。
	//    去重：human 消息排在 thinklink_entry 之前的形状（测试夹具、存量 rollout）里最后一条
	//    本来就是同内容的 human，那时绝不能再加第二条 —— 同一句话在会话里出现两次。
	if cut, ok := cutThinklinkNode(m.thinklinkEntries, msg.ordinal); ok &&
		cut.Kind == "user_input" && !endsWithHumanMessage(msg.mem, cut.Content) {
		msg.mem.AddHumanMessage(cut.Content)
	}
	// 补完之后还是空的才算"切点之前什么都没有"（典型是切在 thought_plan 上而前缀为空）。
	if msg.mem.Size() == 0 {
		m.setInfoMsg("Fork failed: nothing before this thinklink node")
		return
	}

	// 1) 快照切点之前的条目：按 RolloutOrdinal 过滤而不是切片下标 —— /resume 恢复时两者相等，
	//    但"相等"是个巧合（applyRestoredMemory 重建的条目是 -1），按序号取不依赖它。
	srcEntries := make([]ThinklinkEntry, 0, msg.ordinal+1)
	for _, e := range m.thinklinkEntries {
		if e.RolloutOrdinal >= 0 && e.RolloutOrdinal <= msg.ordinal {
			srcEntries = append(srcEntries, e)
		}
	}
	// 原 tab 落袋前先取走要用到的活动状态：openForkTab 一开新 tab 就换人了。
	agentName := m.currentAgent
	projectDir := msg.info.CWD
	if projectDir == "" {
		projectDir = m.projectDir
	}
	m.openForkTab(forkPlan{
		mem:         msg.mem,
		entries:     srcEntries,
		baseTaskID:  forkTaskBaseID(msg.info, msg.path),
		projectDir:  projectDir,
		agentName:   agentName,
		rolloutPath: msg.path,
		info:        &msg.info,
		nodeOrdinal: msg.ordinal,
	})
}

// forkFromMemoryCut 按内存快照的消息边界开新会话（:hist 载入的会话没有 rollout 文件）。
//
// 切点来自条目自己的 MemCut：applyRestoredMemory 重建条目时记下了"该节点之前的上下文是
// 快照的前几条消息"（user_input 含它自己、thought_plan 不含它所属的 assistant 消息，
// 与真实落盘序 thinklink_entry 先于同 step 的 response_item 一致）。调用方负责已退出全屏。
func (m *model) forkFromMemoryCut(entry ThinklinkEntry) {
	if m.currentTask == nil || m.currentTask.Memory == nil {
		m.setInfoMsg("Fork failed: no session memory to fork from")
		return
	}
	idx := indexOfThinklinkEntry(m.thinklinkEntries, entry)
	if idx < 0 {
		m.setInfoMsg("Fork failed: selected thinklink node is gone")
		return
	}
	cut := entry.MemCut
	snap := m.currentTask.Memory.Snapshot()
	if cut <= 0 || cut > len(snap) {
		m.setInfoMsg("Fork failed: memory no longer matches this thinklink node")
		return
	}
	// 快照含选中节点自己（idx 是它在全量列表里的下标；cursor 与可见列表的下标不是一回事，
	// 可见列表可能被 Agent 过滤过）。
	entries := append([]ThinklinkEntry(nil), m.thinklinkEntries[:idx+1]...)

	// 拷贝一份消息：Replace 直接接管传入的 slice，与源 memory 共用底层数组的话，fork 会话
	// 之后的 Append 会原地改掉原会话的消息。MaxSize 留余量（+300，与 memory 前缀读同口径），
	// 否则 fork 后第一次 Append 就按 MaxSize 把刚恢复的上下文裁掉。
	newMem := memory.NewConversationMemory(cut + 300)
	newMem.Replace(append([]memory.ChatMessage(nil), snap[:cut]...))

	base := m.currentTask.ID
	if base == "" {
		base = m.sessionID
	}
	projectDir := m.currentTask.ProjectDir
	if projectDir == "" {
		projectDir = m.projectDir
	}
	m.openForkTab(forkPlan{
		mem:         newMem,
		entries:     entries,
		baseTaskID:  base,
		projectDir:  projectDir,
		agentName:   m.currentAgent,
		rolloutPath: "",
		info:        nil,
		nodeOrdinal: idx,
	})
}

// indexOfThinklinkEntry 在全量条目里定位选中项的下标（= 快照要切到哪一条为止）。
// 优先按非空 ID 匹配（后端生成的 ID 唯一）；ID 为空或匹配不到时退化为内容全等 ——
// 旧 rollout 恢复出的条目没有 ID，那样也能定位。
func indexOfThinklinkEntry(entries []ThinklinkEntry, target ThinklinkEntry) int {
	if target.ID != "" {
		for i, e := range entries {
			if e.ID == target.ID {
				return i
			}
		}
	}
	for i, e := range entries {
		if e.Kind == target.Kind && e.Content == target.Content &&
			e.Step == target.Step && e.Timestamp.Equal(target.Timestamp) {
			return i
		}
	}
	return -1
}

// cutThinklinkNode 取切点节点：RolloutOrdinal 恰好等于 ordinal 的那条 entry
// （= 前缀快照的最后一条）。按序号找而不是按切片下标 —— 可见列表被 Agent 过滤过，
// 下标与整份日志的序号不是一回事。
func cutThinklinkNode(entries []ThinklinkEntry, ordinal int) (ThinklinkEntry, bool) {
	for _, e := range entries {
		if e.RolloutOrdinal >= 0 && e.RolloutOrdinal == ordinal {
			return e, true
		}
	}
	return ThinklinkEntry{}, false
}

// endsWithHumanMessage 是补 user_input 的去重判据：记忆的最后一条已经是同内容的 human。
func endsWithHumanMessage(mem *memory.ConversationMemory, content string) bool {
	last, ok := mem.LastMessage()
	return ok && last.Type == memory.MessageTypeHuman && last.Content == content
}

// activeTabID 是当前活动 tab 的 id；模型里还没有 tab（测试夹具、极端早退）时返回 0。
func (m *model) activeTabID() int {
	if m.activeSessionIdx < 0 || m.activeSessionIdx >= len(m.sessionTabs) {
		return 0
	}
	return m.sessionTabs[m.activeSessionIdx].id
}

// forkTaskBaseID 给 fork 的任务 ID 取个可读的前缀，口径与 restoreFromRollout 算 taskID 一致
// （TaskID → SessionID → 文件名 stem）。
func forkTaskBaseID(info memory.RolloutInfo, path string) string {
	switch {
	case info.TaskID != "":
		return info.TaskID
	case info.SessionID != "":
		return info.SessionID
	default:
		return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
}
