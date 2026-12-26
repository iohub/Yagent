package tui

// tui_stream_discard.go — "生成途中被 steering 打断"时把半截流式条目从 transcript 里整条丢掉。
//
// 执行侧（Director 的 planner_steer_interrupt.go / 子 Agent 的 executor_steer.go）在被打断
// 的那次调用上不发 ai_stream_end 而发 ai_stream_discard：前者语义是"这段生成定稿"，
// 后者是"这段生成被放弃"。用户不该在正文里读到一段已经被推翻的正文，所以收到 discard
// 的槽位要从 logEntries 里整条删掉，而不是留着等 ai_response 来改写。

// discardStreamEntry 丢掉 slotKey 对应的半截流式条目，并清掉这个槽位的三张表
// （活动下标 / 已完成下标 / 节流缓冲）。
//
// 槽位不存在时安全 no-op：中断可能发生在 ai_stream_start 之前（事件被总线丢了），
// 也可能槽已经被 ai_stream_end 迁走 —— 两种情况都不允许 panic 或往 transcript 追加垃圾。
func (m *model) discardStreamEntry(slotKey string) {
	idx, ok := m.aiStreamActiveEntries[slotKey]
	delete(m.aiStreamActiveEntries, slotKey)
	delete(m.aiStreamCompletedEntries, slotKey)
	delete(m.aiChunkBuffers, slotKey)
	if !ok || idx < 0 || idx >= len(m.logEntries) {
		return
	}
	m.removeLogEntry(idx)
	m.viewportDirty = true
	m.invalidateFooterCache()
}

// removeLogEntry 把第 idx 条日志从 transcript 里整条删掉，并把所有**按 index 存的下标表**
// 一起重排（少了一条 → 大于 idx 的下标减一；指向被删那条的槽位直接清掉）。
//
// 为什么必须重排而不是"删了就算"：aiStreamActiveEntries / aiStreamCompletedEntries /
// llmCallActiveEntries 都是 map[槽位] → logEntries 下标。错位的后果是后续 chunk 落进
// 别人的条目（正文串台）、或 llm_call_end 收掉另一行（那一行永远转圈）。
//
// contentParts 与 body 排版块都是按 index 的派生数据：markAllEntriesDirty 把整份缓存
// 作废（needFullRebuild + 清空脏下标），条目数变少时 rebuildContentCache 会整段重排
// （len(contentParts) > len(logEntries) 那条分支），bodyEnsureIndex 也会因 n 变小而
// 从头重排 —— 所以这里不需要手工搬那份缓存。
func (m *model) removeLogEntry(idx int) {
	if idx < 0 || idx >= len(m.logEntries) {
		return
	}
	m.logEntries = append(m.logEntries[:idx], m.logEntries[idx+1:]...)
	shift := func(table map[string]int) {
		for key, v := range table {
			switch {
			case v == idx:
				delete(table, key)
			case v > idx:
				table[key] = v - 1
			}
		}
	}
	shift(m.aiStreamActiveEntries)
	shift(m.aiStreamCompletedEntries)
	shift(m.llmCallActiveEntries)
	m.markAllEntriesDirty()
}
