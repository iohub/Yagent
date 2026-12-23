package tui

// tui_thinklink_fork_test.go — thinklink 全屏按 b 键 fork 的闸门。
//
// 覆盖四件事：前置条件不满足时给出可见提示（不是"按了没反应"）、正常路径开出的新 tab 形状、
// fork tab 还能继续 fork、以及沿途撞到别的 msg 时绝不留下一枚永不清的 forkPending。

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/http"
	"yagent/internal/memory"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func forkFixtureEnvelope(t *testing.T, ts, typ string, payload interface{}) string {
	t.Helper()
	b, err := json.Marshal(map[string]interface{}{"timestamp": ts, "type": typ, "payload": payload})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return string(b)
}

func forkFixtureMessage(role, text string) map[string]interface{} {
	contentType := "input_text"
	if role == "assistant" {
		contentType = "output_text"
	}
	return map[string]interface{}{
		"type":    "message",
		"role":    role,
		"content": []map[string]string{{"type": contentType, "text": text}},
	}
}

// writeForkRolloutFixture 造一份 3 条 thinklink_entry 与消息交错的 rollout（与真实落盘序同形）：
//
//	msg("first ask") → tl#0(user_input) → msg("answer one") → tl#1(thought_plan)
//	→ msg("second ask") → msg("answer two") → tl#2(thought_plan) → msg("third ask") → msg("answer three")
func writeForkRolloutFixture(t *testing.T) string {
	t.Helper()
	tl := func(kind, text string, step int) map[string]interface{} {
		return map[string]interface{}{
			"type": "thinklink_entry", "kind": kind, "text": text, "step_number": step,
		}
	}
	lines := []string{
		forkFixtureEnvelope(t, "2025-06-01T10:00:00.000Z", "session_meta", map[string]interface{}{
			"session_id": "sess-src", "task_id": "task-src", "cwd": "/repo",
		}),
		forkFixtureEnvelope(t, "2025-06-01T10:00:00.000Z", "turn_context", map[string]interface{}{
			"turn_id": "t1", "cwd": "/repo", "model": "model-x",
		}),
		forkFixtureEnvelope(t, "2025-06-01T10:00:01.000Z", "response_item", forkFixtureMessage("user", "first ask")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:01.000Z", "event_msg", tl("user_input", "first ask", 0)),
		forkFixtureEnvelope(t, "2025-06-01T10:00:02.000Z", "response_item", forkFixtureMessage("assistant", "answer one")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:02.000Z", "event_msg", tl("thought_plan", "## Thought & Plan\n* [ ] step one", 1)),
		forkFixtureEnvelope(t, "2025-06-01T10:00:03.000Z", "response_item", forkFixtureMessage("user", "second ask")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:03.000Z", "response_item", forkFixtureMessage("assistant", "answer two")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:04.000Z", "event_msg", tl("thought_plan", "## Thought & Plan\n* [>] step two", 2)),
		forkFixtureEnvelope(t, "2025-06-01T10:00:05.000Z", "response_item", forkFixtureMessage("user", "third ask")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:06.000Z", "response_item", forkFixtureMessage("assistant", "answer three")),
	}
	path := filepath.Join(t.TempDir(), "fork-source.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write fork fixture: %v", err)
	}
	return path
}

// forkSourceModel 造一个"刚从 /resume 恢复出来"的会话：tab 切换所需的 textarea / langManager
// 由 tabTestModel 备好，taskManager 自己装 —— applyRestoredMemory 会往里 AddTask。
func forkSourceModel(t *testing.T, path string) *model {
	t.Helper()
	m := tabTestModel(t, 120, 40)
	m.taskManager = http.NewTaskManager(nil, 0)
	mem, info, err := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	restoreFromRollout(m, mem, info, path, "director")
	return m
}

// 非 /resume 会话（拿不到 rollout 路径）按 b：不许发 cmd，但必须给一条看得见的提示。
func TestThinklinkFork_RequiresRolloutSource(t *testing.T) {
	m := newThinklinkTestModel()
	m.thinklinkEntries = []ThinklinkEntry{
		{ID: "1", Kind: "user_input", Content: "hi", RolloutOrdinal: 0},
	}

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatalf("b without a rollout source must not schedule a read, got cmd")
	}
	if m.forkPending {
		t.Error("forkPending = true, want false（没有发起任何读）")
	}
	if !strings.Contains(m.thinklinkNotice, "rollout") {
		t.Errorf("thinklinkNotice = %q, want a visible reason naming the rollout", m.thinklinkNotice)
	}
	// 提示必须真的画在屏幕上（全屏不画 footer，写 m.infoMsg 等于什么也没说）。
	view := renderThinklinkFullscreenView(m)
	if !strings.Contains(stripANSI(view.Content), "Fork unavailable") {
		t.Errorf("fullscreen footer does not show the notice:\n%s", stripANSI(view.Content))
	}
	// 底栏换了内容，行宽仍不许溢出终端（另起一行会把详情面板底边挤出屏幕）。
	for i, line := range strings.Split(view.Content, "\n") {
		if lw := lipgloss.Width(line); lw > m.termWidth {
			t.Errorf("line %d overflows (%d > %d): %q", i, lw, m.termWidth, line)
		}
	}
}

// 有 rollout 路径、但这一条是从消息块重建的（RolloutOrdinal = -1）：同样只能提示。
func TestThinklinkFork_RejectsNodeWithoutOrdinal(t *testing.T) {
	m := newThinklinkTestModel()
	m.rolloutSourcePath = "/tmp/whatever.jsonl"
	m.thinklinkEntries = []ThinklinkEntry{
		{ID: "restored-input-0", Kind: "user_input", Content: "hi", RolloutOrdinal: -1},
	}

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatal("b on a node without a rollout ordinal must not schedule a read")
	}
	if !strings.Contains(m.thinklinkNotice, "no rollout position") {
		t.Errorf("thinklinkNotice = %q, want the missing-ordinal reason", m.thinklinkNotice)
	}
}

// tab 上限与 ctrl+t 同源：装满以后按 b 只给提示，绝不把 tab 数顶过上限。
func TestThinklinkFork_RespectsTabLimit(t *testing.T) {
	path := writeForkRolloutFixture(t)
	m := forkSourceModel(t, path)
	m.maxTabs = len(m.sessionTabs) // 已经装到上限

	enterThinklinkMode(m)
	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatal("b at the tab limit must not schedule a read")
	}
	if !strings.Contains(m.thinklinkNotice, "tab limit reached") {
		t.Errorf("thinklinkNotice = %q, want the tab limit reason", m.thinklinkNotice)
	}
	if m.forkPending {
		t.Error("forkPending = true after a rejected fork")
	}
}

// 正常路径：b → 前缀读 → 新 tab（截断记忆 + 截断 thinklink + 新便签板 + 新 taskID），原 tab 分毫不动。
func TestThinklinkFork_CreatesTruncatedSessionTab(t *testing.T) {
	path := writeForkRolloutFixture(t)
	m := forkSourceModel(t, path)

	if m.rolloutSourcePath != path {
		t.Fatalf("rolloutSourcePath = %q, want %q（/resume 恢复后必须记下来源）", m.rolloutSourcePath, path)
	}
	if len(m.thinklinkEntries) != 3 {
		t.Fatalf("thinklinkEntries = %d, want 3", len(m.thinklinkEntries))
	}
	if m.thinklinkEntries[1].RolloutOrdinal != 1 {
		t.Fatalf("entry[1].RolloutOrdinal = %d, want 1", m.thinklinkEntries[1].RolloutOrdinal)
	}

	origTab := m.sessionTabs[m.activeSessionIdx]
	origTabCount := len(m.sessionTabs)
	origSessionID := m.sessionID
	origTaskID := ""
	if m.currentTask != nil {
		origTaskID = m.currentTask.ID
	}
	origEntries := append([]ThinklinkEntry(nil), m.thinklinkEntries...)

	// 进全屏（光标落到最后一条），再挪到第 2 条（ordinal = 1）。
	enterThinklinkMode(m)
	m.thinklinkCursor = 1

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd == nil {
		t.Fatal("b on a resumed node must schedule the prefix read")
	}
	if !m.forkPending {
		t.Error("forkPending = false, want true（读完之前不许再发第二次）")
	}

	// 连按 b：第二次只报"已经在进行中"，不再发 cmd。
	if _, second := thinklinkFullscreenUpdate(keyMsgFor("b"), m); second != nil {
		t.Error("a second b while the read is in flight must not schedule another read")
	}

	fm, ok := cmd().(forkRolloutMsg)
	if !ok {
		t.Fatal("prefix read cmd did not produce forkRolloutMsg")
	}
	if fm.err != nil {
		t.Fatalf("prefix read failed: %v", fm.err)
	}

	// 经主 Update 落地（thinklinkMode 仍为真 → 走全屏分支）。这是生产路径。
	newModel, afterCmd := m.Update(fm)
	got := newModel.(*model)
	if afterCmd != nil {
		t.Errorf("forkRolloutMsg must not schedule a listener (it consumed no event), got cmd")
	}
	if got.forkPending {
		t.Error("forkPending stayed true after the fork landed — 之后每次 b 都只会报进行中")
	}
	if got.thinklinkMode {
		t.Fatal("thinklinkMode = true, want false（fork 落地前先退出全屏）")
	}

	// ── 新 tab ──
	if len(got.sessionTabs) != origTabCount+1 {
		t.Fatalf("sessionTabs = %d, want %d", len(got.sessionTabs), origTabCount+1)
	}
	if got.activeSessionIdx != origTabCount {
		t.Fatalf("activeSessionIdx = %d, want %d（fork tab 必须上位）", got.activeSessionIdx, origTabCount)
	}
	forkTab := got.sessionTabs[got.activeSessionIdx]
	if forkTab.id == origTab.id {
		t.Errorf("fork tab reused tab id %d", forkTab.id)
	}
	if forkTab.sessionID == origSessionID {
		t.Error("fork tab shares the source board (sessionID) — fork 是新会话，便签板必须另起")
	}
	if got.sessionID != forkTab.sessionID {
		t.Errorf("m.sessionID = %q, want the fork tab's own %q", got.sessionID, forkTab.sessionID)
	}

	// ── 截断记忆（ordinal=1 → 停在第 2 条 thinklink_entry，恰好 2 条消息）──
	if got.currentTask == nil {
		t.Fatal("currentTask = nil, want the forked task")
	}
	if got.currentTask.ID == origTaskID {
		t.Errorf("fork task reused task ID %q — taskManager 里两个任务会同 ID 互相覆盖", origTaskID)
	}
	if !strings.HasPrefix(got.currentTask.ID, "task-src-fork2-") {
		t.Errorf("fork task ID = %q, want the task-src-fork2-<uuid> shape", got.currentTask.ID)
	}
	if got.currentTask.ProjectDir != "/repo" {
		t.Errorf("fork task ProjectDir = %q, want the rollout's cwd", got.currentTask.ProjectDir)
	}
	if n := got.currentTask.Memory.Size(); n != 2 {
		t.Errorf("fork memory size = %d, want 2 (msgs up to the cut node)", n)
	}
	msgs := got.currentTask.Memory.Snapshot()
	if len(msgs) != 2 || msgs[0].Content != "first ask" || msgs[1].Content != "answer one" {
		t.Errorf("fork memory = %+v, want [first ask → answer one]", msgs)
	}

	// ── 截断 thinklink（带原始 ID 与序号，还能继续 fork）──
	if len(got.thinklinkEntries) != 2 {
		t.Fatalf("thinklinkEntries = %d, want 2", len(got.thinklinkEntries))
	}
	for i, e := range got.thinklinkEntries {
		if e.ID != origEntries[i].ID {
			t.Errorf("entry[%d].ID = %q, want the source %q", i, e.ID, origEntries[i].ID)
		}
		if e.RolloutOrdinal != i {
			t.Errorf("entry[%d].RolloutOrdinal = %d, want %d", i, e.RolloutOrdinal, i)
		}
	}
	if got.thinklinkAgentFilter != "" {
		t.Errorf("thinklinkAgentFilter = %q, want empty", got.thinklinkAgentFilter)
	}
	if got.thinklinkCursor != 1 {
		t.Errorf("thinklinkCursor = %d, want 1 (last entry of the snapshot)", got.thinklinkCursor)
	}

	// ── 会话状态 ──
	if got.rolloutSourcePath != path {
		t.Errorf("rolloutSourcePath = %q, want %q（fork tab 仍可继续 fork）", got.rolloutSourcePath, path)
	}
	if got.resumedFromRollout {
		t.Error("resumedFromRollout = true — fork 是新会话，不是续跑被中断的会话")
	}
	if got.resumedDelegationPath != "" {
		t.Errorf("resumedDelegationPath = %q, want empty", got.resumedDelegationPath)
	}
	if got.resumedFromRollout || got.resumedDelegationPath != "" {
		t.Error("fork tab carries resume markers")
	}
	if !strings.Contains(got.infoMsg, "Forked at thinklink node #2 (2 messages)") {
		t.Errorf("infoMsg = %q, want the fork summary", got.infoMsg)
	}
	if title := forkTab.title; title != "Fork #2" {
		t.Errorf("fork tab title = %q, want %q", title, "Fork #2")
	}
	// 正文只重建截断后的两条消息（user_message + ai_response）。
	if len(got.logEntries) != 2 {
		t.Fatalf("logEntries = %d, want 2", len(got.logEntries))
	}
	if got.logEntries[1].content != "answer one" {
		t.Errorf("last transcript entry = %q, want %q", got.logEntries[1].content, "answer one")
	}

	// ── 原 tab 分毫不动 ──
	if origTab.sessionID != origSessionID {
		t.Errorf("source tab sessionID changed to %q", origTab.sessionID)
	}
	if origTab.rolloutSourcePath != path {
		t.Errorf("source tab rolloutSourcePath = %q", origTab.rolloutSourcePath)
	}
	if len(origTab.thinklinkEntries) != 3 {
		t.Errorf("source tab thinklinkEntries = %d, want the full 3", len(origTab.thinklinkEntries))
	}
	if origTab.thinklinkEntries[2].RolloutOrdinal != 2 {
		t.Errorf("source tab entry[2].RolloutOrdinal = %d, want 2", origTab.thinklinkEntries[2].RolloutOrdinal)
	}

	// 切回原 tab 再切回来：thinklink 与 fork 切点都得跟着 tab 走。
	got.switchSessionTab(0)
	if len(got.thinklinkEntries) != 3 || got.rolloutSourcePath != path {
		t.Errorf("switching back lost the source tab's thinklink state: entries=%d path=%q",
			len(got.thinklinkEntries), got.rolloutSourcePath)
	}
	got.switchSessionTab(got.activeSessionIdx + 1)
	if len(got.thinklinkEntries) != 2 || got.rolloutSourcePath != path {
		t.Errorf("switching to the fork tab lost its snapshot: entries=%d path=%q",
			len(got.thinklinkEntries), got.rolloutSourcePath)
	}
}

// fork 出来的 tab 还能再 fork：切点坐标是原始的，读回来的还是同一份 rollout 的更短前缀。
func TestThinklinkFork_ForkOfForkWorks(t *testing.T) {
	path := writeForkRolloutFixture(t)
	m := forkSourceModel(t, path)

	enterThinklinkMode(m)
	m.thinklinkCursor = 2 // ordinal 2
	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd == nil {
		t.Fatal("first fork did not schedule a read")
	}
	m.Update(cmd())
	if len(m.thinklinkEntries) != 3 {
		t.Fatalf("first fork entries = %d, want 3", len(m.thinklinkEntries))
	}

	enterThinklinkMode(m)
	m.thinklinkCursor = 0 // ordinal 0（fork tab 里第一条）
	_, cmd2 := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd2 == nil {
		t.Fatal("fork of a fork did not schedule a read")
	}
	fm2, ok := cmd2().(forkRolloutMsg)
	if !ok || fm2.err != nil {
		t.Fatalf("second prefix read = %+v", fm2)
	}
	m.Update(fm2)
	if len(m.thinklinkEntries) != 1 {
		t.Errorf("second fork entries = %d, want 1", len(m.thinklinkEntries))
	}
	if m.thinklinkEntries[0].RolloutOrdinal != 0 {
		t.Errorf("entry[0].RolloutOrdinal = %d, want 0", m.thinklinkEntries[0].RolloutOrdinal)
	}
	if n := m.currentTask.Memory.Size(); n != 1 {
		t.Errorf("second fork memory = %d, want 1 message", n)
	}
	if len(m.sessionTabs) != 3 {
		t.Errorf("sessionTabs = %d, want 3 (source + 2 forks)", len(m.sessionTabs))
	}
}

// 失败与过期：两种情形都不许留下 forkPending，提示写 infoMsg（此时已经不在全屏里了）。
func TestThinklinkFork_FailureAndStaleTab(t *testing.T) {
	path := writeForkRolloutFixture(t)
	m := forkSourceModel(t, path)

	// 1) 读失败（越界）：把旗标挂在半路，看它有没有被清掉。
	m.forkPending = true
	m.handleForkRolloutMsg(forkRolloutMsg{err: memory.ErrThinklinkOrdinalOutOfRange, path: path, ordinal: 99})
	if m.forkPending {
		t.Error("forkPending stayed true after a failed read")
	}
	if !strings.Contains(m.infoMsg, "Fork failed") {
		t.Errorf("infoMsg = %q, want the fork failure line", m.infoMsg)
	}
	if len(m.sessionTabs) != 1 {
		t.Errorf("sessionTabs = %d, want 1（失败不许开新 tab）", len(m.sessionTabs))
	}

	// 2) 读回来时活动 tab 已经换人（期间切走/新开了 tab）：放弃，绝不拿别人的日志当快照。
	origTab := m.sessionTabs[m.activeSessionIdx]
	tab := m.newSessionTab(99, "other")
	m.sessionTabs = append(m.sessionTabs, tab)
	m.activeSessionIdx = len(m.sessionTabs) - 1
	m.restoreSessionTab(m.activeSessionIdx)

	mem, info, err := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	m.thinklinkEntries = nil // 这个 tab 没有 thinklink 日志
	m.forkPending = true
	m.handleForkRolloutMsg(forkRolloutMsg{
		mem: mem, info: info, path: path, ordinal: 1, tabID: origTab.id,
	})
	if m.forkPending {
		t.Error("forkPending stayed true after a stale-tab rejection")
	}
	if !strings.Contains(m.infoMsg, "Fork cancelled") {
		t.Errorf("infoMsg = %q, want the cancellation line", m.infoMsg)
	}
	if len(m.sessionTabs) != 2 {
		t.Errorf("sessionTabs = %d, want 2（取消不许再开一个 tab）", len(m.sessionTabs))
	}

	// 3) 空消息且切点是 thought_plan（前缀确实什么都没有，节点自己也没东西可补）：
	//    仍然只报错不建 tab。注意切点若是 user_input 则不然 —— 那条节点自己的内容会被补回
	//    会话（见 TestThinklinkFork_NodeZeroKeepsUserInput），所以这里必须挑 ordinal 1。
	m3 := forkSourceModel(t, path)
	empty := memory.NewConversationMemory(0)
	m3.handleForkRolloutMsg(forkRolloutMsg{mem: empty, path: path, ordinal: 1, tabID: m3.activeTabID()})
	if !strings.Contains(m3.infoMsg, "Fork failed") {
		t.Errorf("infoMsg = %q, want the fork failure line", m3.infoMsg)
	}
	if len(m3.sessionTabs) != 1 {
		t.Errorf("sessionTabs = %d, want 1", len(m3.sessionTabs))
	}

	// 4) 前缀读本身的越界哨兵（fork 场景里唯一会撞上的 memory 错误）。
	_, _, serr := memory.ReadRolloutMemoryToThinklink(path, 3, memory.DefaultRolloutReadOptions())
	if !errors.Is(serr, memory.ErrThinklinkOrdinalOutOfRange) {
		t.Errorf("memory sentinel = %v, want ErrThinklinkOrdinalOutOfRange", serr)
	}
}

// writeForkRolloutFixtureRealOrder 造一份与**真实落盘序**一致的 rollout：Director 先写
// thinklink_entry(user_input)、**再**写 human 的 response_item
// （internal/agents/director/planner_run.go：AddUserInput → seedHumanInput），于是
// node #0 的前缀里一条消息都没有。上面那份 fixture 顺序是反的（human 在前），测不出这条路径。
//
//	tl#0(user_input "first ask") → msg(user "first ask") → msg(assistant "answer one")
//	→ tl#1(thought_plan) → msg(user "second ask") → msg(assistant "answer two")
func writeForkRolloutFixtureRealOrder(t *testing.T) string {
	t.Helper()
	tl := func(kind, text string, step int) map[string]interface{} {
		return map[string]interface{}{
			"type": "thinklink_entry", "kind": kind, "text": text, "step_number": step,
		}
	}
	lines := []string{
		forkFixtureEnvelope(t, "2025-06-01T10:00:00.000Z", "session_meta", map[string]interface{}{
			"session_id": "sess-real", "task_id": "task-real", "cwd": "/repo",
		}),
		forkFixtureEnvelope(t, "2025-06-01T10:00:00.000Z", "turn_context", map[string]interface{}{
			"turn_id": "t1", "cwd": "/repo", "model": "model-x",
		}),
		forkFixtureEnvelope(t, "2025-06-01T10:00:01.000Z", "event_msg", tl("user_input", "first ask", 0)),
		forkFixtureEnvelope(t, "2025-06-01T10:00:01.000Z", "response_item", forkFixtureMessage("user", "first ask")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:02.000Z", "response_item", forkFixtureMessage("assistant", "answer one")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:02.000Z", "event_msg", tl("thought_plan", "## Thought & Plan\n* [ ] step one", 1)),
		forkFixtureEnvelope(t, "2025-06-01T10:00:03.000Z", "response_item", forkFixtureMessage("user", "second ask")),
		forkFixtureEnvelope(t, "2025-06-01T10:00:04.000Z", "response_item", forkFixtureMessage("assistant", "answer two")),
	}
	path := filepath.Join(t.TempDir(), "fork-source-real-order.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write fork fixture: %v", err)
	}
	return path
}

// 缺陷回归：真实写序下 node #0 的前缀是空的（那条 user_input 的 thinklink_entry 就是最早的行），
// 但切点节点自己就是用户原话 —— fork 必须把它补回新会话，否则"选第一个节点"必然失败。
func TestThinklinkFork_NodeZeroKeepsUserInput(t *testing.T) {
	path := writeForkRolloutFixtureRealOrder(t)
	m := forkSourceModel(t, path)
	if len(m.thinklinkEntries) != 2 {
		t.Fatalf("thinklinkEntries = %d, want 2", len(m.thinklinkEntries))
	}
	if e := m.thinklinkEntries[0]; e.Kind != "user_input" || e.Content != "first ask" || e.RolloutOrdinal != 0 {
		t.Fatalf("entry[0] = %+v, want the user_input cut node at ordinal 0", e)
	}

	enterThinklinkMode(m)
	m.thinklinkCursor = 0

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd == nil {
		t.Fatal("b on node #0 did not schedule the prefix read")
	}
	fm, ok := cmd().(forkRolloutMsg)
	if !ok {
		t.Fatal("prefix read cmd did not produce forkRolloutMsg")
	}
	if fm.err != nil {
		t.Fatalf("prefix read err = %v, want nil（切点命中 + 空前缀是合法结果）", fm.err)
	}
	if fm.mem == nil || fm.mem.Size() != 0 {
		t.Fatalf("prefix memory = %v, want an empty memory（真实写序下 node #0 之前确实没有消息）", fm.mem)
	}

	nm, _ := m.Update(fm)
	got := nm.(*model)
	if got.forkPending {
		t.Error("forkPending stayed true after the fork landed")
	}
	if len(got.sessionTabs) != 2 {
		t.Fatalf("sessionTabs = %d, want 2（首节点 fork 必须成功开出新 tab）", len(got.sessionTabs))
	}
	// 切点节点自己的 user_input 补回了会话。
	if n := got.currentTask.Memory.Size(); n != 1 {
		t.Fatalf("fork memory = %d, want 1（切点节点的 user_input 必须补回，否则首节点 fork 是空会话）", n)
	}
	msgs := got.currentTask.Memory.Snapshot()
	if msgs[0].Type != memory.MessageTypeHuman || msgs[0].Content != "first ask" {
		t.Errorf("fork memory[0] = %+v, want human %q", msgs[0], "first ask")
	}
	if len(got.logEntries) != 1 || got.logEntries[0].content != "first ask" {
		t.Errorf("logEntries = %+v, want just the recovered user input", got.logEntries)
	}
	// thinklink 快照仍是"截至该节点"的那一段。
	if len(got.thinklinkEntries) != 1 {
		t.Fatalf("thinklinkEntries = %d, want 1", len(got.thinklinkEntries))
	}
	if got.thinklinkEntries[0].RolloutOrdinal != 0 {
		t.Errorf("entry[0].RolloutOrdinal = %d, want 0", got.thinklinkEntries[0].RolloutOrdinal)
	}
	// 摘要里的条数是补完之后那份记忆的条数，不是前缀读的 info.Messages（那是 0）。
	if !strings.Contains(got.infoMsg, "Forked at thinklink node #1 (1 messages)") {
		t.Errorf("infoMsg = %q, want the fork summary counting the recovered input", got.infoMsg)
	}

	// 同一份真实写序的文件切到 thought_plan（ordinal 1）：前缀有 2 条消息、切点不是 user_input
	// → 不补、不重复（补 user_input 的分支只对 user_input 节点生效）。
	m2 := forkSourceModel(t, path)
	enterThinklinkMode(m2)
	m2.thinklinkCursor = 1
	_, cmd2 := thinklinkFullscreenUpdate(keyMsgFor("b"), m2)
	if cmd2 == nil {
		t.Fatal("b on node #1 did not schedule the prefix read")
	}
	fm2, ok := cmd2().(forkRolloutMsg)
	if !ok || fm2.err != nil {
		t.Fatalf("second prefix read = %+v", fm2)
	}
	nm2, _ := m2.Update(fm2)
	got2 := nm2.(*model)
	if n := got2.currentTask.Memory.Size(); n != 2 {
		t.Fatalf("fork memory = %d, want 2 (human + assistant，不许多补一条)", n)
	}
	got2Msgs := got2.currentTask.Memory.Snapshot()
	if got2Msgs[0].Content != "first ask" || got2Msgs[1].Content != "answer one" {
		t.Errorf("fork memory = %+v, want [first ask → answer one]", got2Msgs)
	}
}

// 去重：human 消息排在 thinklink_entry 之前的形状（另一份 fixture）里，切点节点的内容与
// 记忆最后一条 human 相同 —— 绝不能再加第二条。
func TestThinklinkFork_UserInputNodeDoesNotDuplicateHuman(t *testing.T) {
	path := writeForkRolloutFixture(t)
	m := forkSourceModel(t, path)

	enterThinklinkMode(m)
	m.thinklinkCursor = 0 // user_input 节点，而 human "first ask" 已经在切点之前
	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd == nil {
		t.Fatal("b on node #0 did not schedule the prefix read")
	}
	fm, ok := cmd().(forkRolloutMsg)
	if !ok || fm.err != nil {
		t.Fatalf("prefix read = %+v", fm)
	}
	if fm.info.ThinklinkEntries[0].Kind != "user_input" {
		t.Fatalf("cut node kind = %q, want user_input（否则这条测不到去重）", fm.info.ThinklinkEntries[0].Kind)
	}
	if fm.mem.Size() != 1 {
		t.Fatalf("prefix memory = %d, want 1", fm.mem.Size())
	}
	nm, _ := m.Update(fm)
	got := nm.(*model)
	if n := got.currentTask.Memory.Size(); n != 1 {
		t.Errorf("fork memory = %d, want 1（同一条用户输入被加了两次）", n)
	}
	if msgs := got.currentTask.Memory.Snapshot(); msgs[0].Content != "first ask" {
		t.Errorf("fork memory[0] = %q, want %q", msgs[0].Content, "first ask")
	}
}

// 主 Update 的兜底路由：前缀读在退出全屏（甚至别的覆盖层）之后才回来，也要能落地。
func TestThinklinkFork_MainUpdateFallbackHandlesMsg(t *testing.T) {
	path := writeForkRolloutFixture(t)
	m := forkSourceModel(t, path)

	mem, info, err := memory.ReadRolloutMemoryToThinklink(path, 0, memory.DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemoryToThinklink: %v", err)
	}
	m.forkPending = true
	msg := forkRolloutMsg{mem: mem, info: info, path: path, ordinal: 0, tabID: m.activeTabID()}

	// thinklinkMode=false（用户已经 esc 掉了）→ 主路由就地落地，不再依赖全屏分支。
	newModel, cmd := m.Update(msg)
	got := newModel.(*model)
	if cmd != nil {
		t.Errorf("fork fallback must not schedule a listener, got cmd")
	}
	if got.forkPending {
		t.Error("forkPending stayed true through the main-update fallback")
	}
	if len(got.sessionTabs) != 2 {
		t.Fatalf("sessionTabs = %d, want 2", len(got.sessionTabs))
	}
	if got.thinklinkMode {
		t.Error("thinklinkMode = true after the fork")
	}
	if n := got.currentTask.Memory.Size(); n != 1 {
		t.Errorf("fork memory = %d, want 1 message (ordinal 0)", n)
	}

	// 别的覆盖层期间回来同样要落地（这些模式的 default 分支会丢弃陌生 msg）。
	m2 := forkSourceModel(t, path)
	m2.historyMode = true
	mem2, info2, err2 := memory.ReadRolloutMemoryToThinklink(path, 0, memory.DefaultRolloutReadOptions())
	if err2 != nil {
		t.Fatalf("ReadRolloutMemoryToThinklink: %v", err2)
	}
	nm2, _ := m2.Update(forkRolloutMsg{mem: mem2, info: info2, path: path, ordinal: 0, tabID: m2.activeTabID()})
	if got2 := nm2.(*model); len(got2.sessionTabs) != 2 || got2.forkPending {
		t.Errorf("fork inside history overlay: tabs=%d pending=%v, want 2/false",
			len(got2.sessionTabs), got2.forkPending)
	}

	// 全屏里那条提示行：有提示时底栏换成提示（键帽让位），没有提示时回到键帽。
	m3 := newThinklinkTestModel()
	m3.thinklinkEntries = []ThinklinkEntry{{ID: "1", Kind: "user_input", Content: "x", RolloutOrdinal: 0}}
	if line := stripANSI(thinklinkFooterLine(m3, 120)); !strings.Contains(line, "fork") {
		t.Errorf("footer without notice = %q, want the keycap hint line", line)
	}
	m3.thinklinkNotice = "Fork unavailable: test"
	if line := stripANSI(thinklinkFooterLine(m3, 120)); !strings.Contains(line, "Fork unavailable") {
		t.Errorf("footer with notice = %q, want the notice", line)
	}
	// 任意按键都把上一条提示清掉（提示是"上一次按键的回答"，不该粘住）。
	_, _ = thinklinkFullscreenUpdate(tea.KeyPressMsg{Code: tea.KeyDown}, m3)
	if m3.thinklinkNotice != "" {
		t.Errorf("thinklinkNotice = %q after an unrelated key, want empty", m3.thinklinkNotice)
	}
}

// ---------------------------------------------------------------------------
// :hist 会话的 fork（按内存快照的消息边界切）——它没有 rollout 文件，
// rolloutSourcePath 被 applyRestoredMemory 置空，RolloutOrdinal 恒 -1。
// ---------------------------------------------------------------------------

// histSourceModel 造一个"刚从 :hist 载入"的会话：restoreSession（tui_history.go）的两步
// —— applyRestoredMemory + adoptRestoredBoard —— 但没有 rollout 文件。
//
// 消息与重建出的条目（4 条消息 → 3 条 thinklink 条目）：
//
//	msg[0] human "first ask"                          → tl#0 user_input    MemCut 1
//	msg[1] assistant "<thought>…</thought>answer one" → tl#1 thought_plan  MemCut 1
//	msg[2] human "second ask"                         → tl#2 user_input    MemCut 3
//	msg[3] assistant "answer two"                     → （无 thought 块，不出条目）
func histSourceModel(t *testing.T) *model {
	t.Helper()
	m := tabTestModel(t, 120, 40)
	m.taskManager = http.NewTaskManager(nil, 0)
	mem := memory.NewConversationMemory(0)
	mem.AddHumanMessage("first ask")
	mem.AddAssistantMessage("<thought>\ngoal: g\nstep: s\nreason: r\nplan:\n- [ ] p1\n</thought>\nanswer one", nil)
	mem.AddHumanMessage("second ask")
	mem.AddAssistantMessage("answer two", nil)
	applyRestoredMemory(m, mem, "task-hist", "/repo", "Loaded")
	m.adoptRestoredBoard("", "task-hist")
	return m
}

// 重建条目必须带内存切点：user_input 含它自己（下标+1）、thought_plan 不含它所属的
// assistant 消息（下标）—— 与真实落盘序 thinklink_entry 先于对应 response_item 一致。
func TestThinklinkFork_HistEntriesCarryMemoryCut(t *testing.T) {
	m := histSourceModel(t)
	if m.rolloutSourcePath != "" {
		t.Fatalf("rolloutSourcePath = %q, want empty（:hist 载入的会话没有 rollout 文件）", m.rolloutSourcePath)
	}
	if len(m.thinklinkEntries) != 3 {
		t.Fatalf("thinklinkEntries = %d, want 3", len(m.thinklinkEntries))
	}
	wants := []struct {
		kind   string
		memCut int
	}{
		{"user_input", 1},
		{"thought_plan", 1},
		{"user_input", 3},
	}
	for i, w := range wants {
		e := m.thinklinkEntries[i]
		if e.Kind != w.kind || e.MemCut != w.memCut {
			t.Errorf("entry[%d] = {%s MemCut=%d}, want {%s MemCut=%d}", i, e.Kind, e.MemCut, w.kind, w.memCut)
		}
		if e.RolloutOrdinal != -1 {
			t.Errorf("entry[%d].RolloutOrdinal = %d, want -1（重建条目没有 rollout 序号）", i, e.RolloutOrdinal)
		}
	}
}

// :hist 会话在第 0 条（user_input "first ask"）fork：同步落 tab，不返回任何 cmd。
func TestThinklinkFork_HistSessionForksByMemoryCut(t *testing.T) {
	m := histSourceModel(t)
	origTab := m.sessionTabs[m.activeSessionIdx]
	origTabCount := len(m.sessionTabs)
	origSessionID := m.sessionID
	origTaskID := m.currentTask.ID

	enterThinklinkMode(m)
	m.thinklinkCursor = 0

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatal("b on a :hist node must not schedule a rollout read（memory 切点是同步的）")
	}
	if m.forkPending {
		t.Error("forkPending = true, want false（memory 路径没有异步读，旗标不该挂上）")
	}
	if m.thinklinkMode {
		t.Fatal("thinklinkMode = true, want false（fork 先退出全屏，新 tab 的正文不该压在全屏下面）")
	}

	// ── 新 tab ──
	if len(m.sessionTabs) != origTabCount+1 {
		t.Fatalf("sessionTabs = %d, want %d", len(m.sessionTabs), origTabCount+1)
	}
	if m.activeSessionIdx != origTabCount {
		t.Fatalf("activeSessionIdx = %d, want %d（fork tab 必须上位）", m.activeSessionIdx, origTabCount)
	}
	forkTab := m.sessionTabs[m.activeSessionIdx]
	if forkTab.id == origTab.id {
		t.Errorf("fork tab reused tab id %d", forkTab.id)
	}
	if forkTab.sessionID == origSessionID {
		t.Error("fork tab shares the source board (sessionID) — fork 是新会话，便签板必须另起")
	}
	if m.sessionID != forkTab.sessionID {
		t.Errorf("m.sessionID = %q, want the fork tab's own %q", m.sessionID, forkTab.sessionID)
	}
	if forkTab.title != "Fork #1" {
		t.Errorf("fork tab title = %q, want %q", forkTab.title, "Fork #1")
	}

	// ── 截断记忆：MemCut = 1 → 只有第一条 [first ask] ──
	if m.currentTask == nil {
		t.Fatal("currentTask = nil, want the forked task")
	}
	if m.currentTask.ID == origTaskID {
		t.Errorf("fork task reused task ID %q — taskManager 里两个任务会同 ID 互相覆盖", origTaskID)
	}
	if !strings.HasPrefix(m.currentTask.ID, "task-hist-fork1-") {
		t.Errorf("fork task ID = %q, want the task-hist-fork1-<uuid> shape", m.currentTask.ID)
	}
	if m.currentTask.ProjectDir != "/repo" {
		t.Errorf("fork task ProjectDir = %q, want /repo", m.currentTask.ProjectDir)
	}
	if n := m.currentTask.Memory.Size(); n != 1 {
		t.Fatalf("fork memory = %d, want 1（MemCut=1）", n)
	}
	msgs := m.currentTask.Memory.Snapshot()
	if len(msgs) != 1 || msgs[0].Type != memory.MessageTypeHuman || msgs[0].Content != "first ask" {
		t.Errorf("fork memory = %+v, want [human first ask]", msgs)
	}

	// ── 截断 thinklink：含选中节点自己，且 MemCut 跟着搬（还能继续 fork）──
	if len(m.thinklinkEntries) != 1 {
		t.Fatalf("thinklinkEntries = %d, want 1", len(m.thinklinkEntries))
	}
	if e := m.thinklinkEntries[0]; e.Kind != "user_input" || e.MemCut != 1 || e.Content != "first ask" {
		t.Errorf("fork entry[0] = %+v, want the user_input cut node with MemCut 1", e)
	}
	if m.thinklinkCursor != 0 {
		t.Errorf("thinklinkCursor = %d, want 0", m.thinklinkCursor)
	}
	if m.thinklinkAgentFilter != "" {
		t.Errorf("thinklinkAgentFilter = %q, want empty", m.thinklinkAgentFilter)
	}

	// ── 会话状态：memory fork 没有 rollout 来源，也不是"续跑被中断的会话" ──
	if m.rolloutSourcePath != "" {
		t.Errorf("rolloutSourcePath = %q, want empty（memory fork 没有 rollout 文件）", m.rolloutSourcePath)
	}
	if m.resumedFromRollout {
		t.Error("resumedFromRollout = true — fork 是新会话，不是续跑被中断的会话")
	}
	if m.resumedDelegationPath != "" {
		t.Errorf("resumedDelegationPath = %q, want empty", m.resumedDelegationPath)
	}
	if !strings.Contains(m.infoMsg, "Forked at thinklink node #1 (1 messages)") {
		t.Errorf("infoMsg = %q, want the fork summary", m.infoMsg)
	}
	// 正文只重建截断后的那一条消息。
	if len(m.logEntries) != 1 || m.logEntries[0].content != "first ask" {
		t.Errorf("logEntries = %+v, want just [first ask]", m.logEntries)
	}

	// ── 原 tab 分毫不动 ──
	if origTab.sessionID != origSessionID {
		t.Errorf("source tab sessionID changed to %q", origTab.sessionID)
	}
	if origTab.rolloutSourcePath != "" {
		t.Errorf("source tab rolloutSourcePath = %q, want empty", origTab.rolloutSourcePath)
	}
	if len(origTab.thinklinkEntries) != 3 {
		t.Errorf("source tab thinklinkEntries = %d, want 3", len(origTab.thinklinkEntries))
	}
}

// 切在 thought_plan 上：MemCut = 1（不含它所属的 assistant 消息）→ 记忆 1 条、条目 2 条。
func TestThinklinkFork_HistThoughtPlanCutExcludesOwnAssistant(t *testing.T) {
	m := histSourceModel(t)
	enterThinklinkMode(m)
	m.thinklinkCursor = 1 // thought_plan（来自 msg[1]）

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatal("b on a :hist thought_plan node must not schedule a rollout read")
	}
	if n := m.currentTask.Memory.Size(); n != 1 {
		t.Fatalf("fork memory = %d, want 1（切点不含这条 assistant 消息）", n)
	}
	if len(m.thinklinkEntries) != 2 {
		t.Fatalf("thinklinkEntries = %d, want 2（user_input + thought_plan）", len(m.thinklinkEntries))
	}
	if e := m.thinklinkEntries[1]; e.Kind != "thought_plan" || e.MemCut != 1 {
		t.Errorf("fork entry[1] = %+v, want thought_plan with MemCut 1", e)
	}
	if title := m.sessionTabs[m.activeSessionIdx].title; title != "Fork #2" {
		t.Errorf("fork tab title = %q, want %q", title, "Fork #2")
	}
	if !strings.Contains(m.infoMsg, "Forked at thinklink node #2 (1 messages)") {
		t.Errorf("infoMsg = %q, want the fork summary", m.infoMsg)
	}
}

// 切在最后一条 user_input 上：MemCut = 3（含之前的两轮）→ 记忆 3 条。
func TestThinklinkFork_HistLastUserInputCutKeepsThreeMessages(t *testing.T) {
	m := histSourceModel(t)
	enterThinklinkMode(m)
	m.thinklinkCursor = 2 // user_input "second ask"（来自 msg[2]）

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatal("b on a :hist user_input node must not schedule a rollout read")
	}
	if n := m.currentTask.Memory.Size(); n != 3 {
		t.Fatalf("fork memory = %d, want 3（MemCut=3：first ask / answer one / second ask）", n)
	}
	msgs := m.currentTask.Memory.Snapshot()
	if msgs[0].Content != "first ask" || msgs[2].Content != "second ask" || msgs[2].Type != memory.MessageTypeHuman {
		t.Errorf("fork memory = %+v, want [first ask, answer one, second ask]", msgs)
	}
	if len(m.thinklinkEntries) != 3 {
		t.Fatalf("thinklinkEntries = %d, want 3", len(m.thinklinkEntries))
	}
}

// fork 出来的 tab 还能再 fork：快照条目自带 MemCut，按同一份（已截断的）memory 再切一次。
func TestThinklinkFork_HistForkOfForkWorks(t *testing.T) {
	m := histSourceModel(t)
	enterThinklinkMode(m)
	m.thinklinkCursor = 2 // 切到 user_input MemCut=3 → 新会话 3 条消息、3 条条目
	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatal("first :hist fork must not schedule a read")
	}
	if len(m.sessionTabs) != 2 || len(m.thinklinkEntries) != 3 {
		t.Fatalf("first fork: tabs=%d entries=%d, want 2/3", len(m.sessionTabs), len(m.thinklinkEntries))
	}

	enterThinklinkMode(m)
	m.thinklinkCursor = 1 // 同一份快照里的 thought_plan（MemCut=1）
	_, cmd2 := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd2 != nil {
		t.Fatal("fork of a :hist fork must not schedule a read")
	}
	if len(m.sessionTabs) != 3 {
		t.Errorf("sessionTabs = %d, want 3 (source + 2 forks)", len(m.sessionTabs))
	}
	if len(m.thinklinkEntries) != 2 {
		t.Errorf("thinklinkEntries = %d, want 2", len(m.thinklinkEntries))
	}
	if n := m.currentTask.Memory.Size(); n != 1 {
		t.Errorf("second fork memory = %d, want 1（前 1 条消息）", n)
	}
	if m.rolloutSourcePath != "" {
		t.Errorf("rolloutSourcePath = %q, want empty", m.rolloutSourcePath)
	}
}

// 不可 fork 的两条拒绝路径：节点没有内存切点（实时事件条目），以及没有会话记忆。
func TestThinklinkFork_HistRejectsWithoutMemoryCut(t *testing.T) {
	// 1) 节点没有内存切点（模拟实时事件条目：MemCut 0 / RolloutOrdinal -1）。
	m := histSourceModel(t)
	m.thinklinkEntries[0].MemCut = 0
	m.thinklinkEntries[0].RolloutOrdinal = -1
	enterThinklinkMode(m)
	m.thinklinkCursor = 0

	_, cmd := thinklinkFullscreenUpdate(keyMsgFor("b"), m)
	if cmd != nil {
		t.Fatal("a node with neither rollout position nor memory cut must not schedule a read")
	}
	if !strings.Contains(m.thinklinkNotice, "no rollout position") ||
		!strings.Contains(m.thinklinkNotice, "memory cut") {
		t.Errorf("thinklinkNotice = %q, want the missing-cut reason", m.thinklinkNotice)
	}
	if len(m.sessionTabs) != 1 {
		t.Errorf("sessionTabs = %d, want 1（拒绝不许开新 tab）", len(m.sessionTabs))
	}
	if !m.thinklinkMode {
		t.Error("thinklinkMode = false after a rejected fork（拒绝时不该退出全屏）")
	}

	// 2) 没有会话记忆（currentTask == nil）：仍然只给提示，不建 tab。
	m2 := histSourceModel(t)
	m2.currentTask = nil
	enterThinklinkMode(m2)
	m2.thinklinkCursor = 0
	_, cmd2 := thinklinkFullscreenUpdate(keyMsgFor("b"), m2)
	if cmd2 != nil {
		t.Fatal("b without session memory must not schedule anything")
	}
	if !strings.Contains(m2.thinklinkNotice, "no session memory to fork from") {
		t.Errorf("thinklinkNotice = %q, want the missing-memory reason", m2.thinklinkNotice)
	}
	if len(m2.sessionTabs) != 1 {
		t.Errorf("sessionTabs = %d, want 1", len(m2.sessionTabs))
	}
}
