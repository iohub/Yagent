package tui

// tui_thinklink_fork.go — thinklink 全屏按 b 键 fork 新会话。
//
// fork = "以某个 thinklink 节点为切点，把截至那一刻的历史装进一个全新会话"：
// 记忆来自 memory.ReadRolloutMemoryToThinklink 的前缀读，thinklink 日志取原 tab 的同一段
// 快照（带原始 ID 与 RolloutOrdinal，所以新会话还能继续 fork）。
//
// 与 /resume 的三处刻意不同（写在这里是因为它们都是"照抄 restoreFromRollout 就会错"的地方）：
//  1. 不 adoptRestoredBoard —— fork 是新会话，便签板用 tab 自己的新 uuid，与原会话互不干扰；
//  2. 不挂断点弹框、不置 resumedFromRollout —— 这是新任务，不是"续跑被打断的会话"；
//  3. taskID 必须另起（后缀 + 短 uuid）—— 沿用原 taskID 会让 taskManager 里两个任务同 ID。
//
// 还有一处 fork 独有的修补：切点节点若是 user_input，要把该节点的 Content 补回会话。
// 真实 rollout 里 Director 先写 thinklink_entry(user_input)、再写 human 的 response_item
// （director/planner_run.go 的 AddUserInput → seedHumanInput），按行切到那条 thinklink_entry
// 恰好把这条用户输入自己切掉 —— node #0 的前缀是 0 条消息，不补的话"选第一个节点"永远失败。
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

// startThinklinkFork 是全屏里 b 键的处理：校验前置条件，条件满足才发起前缀读。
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
	if m.rolloutSourcePath == "" {
		m.thinklinkNotice = "Fork unavailable: only /resume sessions have a rollout to fork"
		return nil
	}
	if entry.RolloutOrdinal < 0 {
		m.thinklinkNotice = "Fork unavailable: this node has no rollout position"
		return nil
	}
	// 与 ctrl+t 同一条上限（tab 栏在 maxTabs 处就画不下新 chip 了）：fork 也是开 tab，
	// 不拦的话连按几次能把 tab 数顶过上限，而界面上没有任何地方说得出为什么。
	// maxTabs<=0 是测试夹具的"未设上限"，不参与判断。
	if m.maxTabs > 0 && len(m.sessionTabs) >= m.maxTabs {
		m.thinklinkNotice = fmt.Sprintf("Fork unavailable: tab limit reached (%d)", m.maxTabs)
		return nil
	}
	m.forkPending = true
	return loadForkRolloutCmd(m.rolloutSourcePath, entry.RolloutOrdinal, m.activeTabID())
}

// handleForkRolloutMsg 落地 fork。两条路由（全屏分支与主 Update 兜底）都调它，所以
// forkPending 的清零点在这里，不在调用方 —— 写在调用方就会漏掉其中一条，旗标一挂永不清。
//
// 顺序是硬契约：先快照（此刻 m 还是原 tab）、再 saveActiveSession（原 tab 落袋）、
// 再开新 tab 并 restoreSessionTab、最后才让 applyRestoredMemory 覆写活动状态。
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
	agentName := m.currentAgent

	// 2) 原 tab 落袋 → 新 tab 上位（newSessionTab 自带新 uuid sessionID = 新便签板）。
	m.saveActiveSession()
	tab := m.newSessionTab(m.nextTabID, fmt.Sprintf("Fork #%d", msg.ordinal+1))
	m.sessionTabs = append(m.sessionTabs, tab)
	m.activeSessionIdx = len(m.sessionTabs) - 1
	m.nextTabID++
	m.restoreSessionTab(m.activeSessionIdx)

	// 3) 截断记忆装进新会话。taskID 必须唯一：后缀 + 短 uuid，否则 taskManager 里两个任务同 ID，
	//    :hist 与任务列表会互相覆盖。
	forkTaskID := fmt.Sprintf("%s-fork%d-%s",
		forkTaskBaseID(msg.info, msg.path), msg.ordinal+1, uuid.New().String()[:8])
	projectDir := msg.info.CWD
	if projectDir == "" {
		projectDir = m.projectDir
	}
	applyRestoredMemory(m, msg.mem, forkTaskID, projectDir, "Forked")
	applyRolloutRunState(m, msg.info, agentName)

	// 4) thinklink 用快照覆盖（applyRestoredMemory 从消息块重建的那份没有序号，不可 fork）。
	m.thinklinkEntries = srcEntries
	m.thinklinkAgentFilter = ""
	m.thinklinkCursor = len(srcEntries) - 1
	if m.thinklinkCursor < 0 {
		m.thinklinkCursor = 0
	}

	// 5) 新 tab 仍指向同一份 rollout（还能再 fork），但它不是"续跑被中断的会话"：
	//    撤掉 applyRestoredMemory 置的续跑标记，首次提交照全新任务起跑（新便签板、不接管旧板）。
	m.rolloutSourcePath = msg.path
	m.resumedFromRollout = false
	m.resumedDelegationPath = ""

	// 消息数用补完之后那份 memory 的 Size()，不是 msg.info.Messages —— 后者是"前缀读解析出
	// 几条"，不含上面补回的 user_input，报出来的数会和用户在新会话里看到的条数对不上。
	m.setInfoMsg(fmt.Sprintf("Forked at thinklink node #%d (%d messages)", msg.ordinal+1, msg.mem.Size()))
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
