package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"yagent/internal/llm"
	"yagent/internal/messaging"
	"yagent/internal/shutdown"
	"yagent/internal/tui/components"

	tea "charm.land/bubbletea/v2"
	"yagent/internal/mcp"
)

const (
	aiChunkRenderThreshold = 5
	aiChunkFlushMaxBytes   = 64
	aiChunkFlushInterval   = 300 * time.Millisecond
)

func parseEventInt(v interface{}, fallback int) int {
	switch val := v.(type) {
	case int:
		return val
	case int64:
		return int(val)
	case float64:
		return int(val)
	case json.Number:
		if i, err := val.Int64(); err == nil {
			return int(i)
		}
	}
	return fallback
}

// flushStreamBuffers 把节流缓冲里已到达、尚未落进日志的流式文本写入对应条目；maxAge<=0 无条件落地。
// 300ms 超时原先只在"下一个 chunk 到达"时才被求值，模型一停顿或流被异常中断就再也显示不出来。
func (m *model) flushStreamBuffers(maxAge time.Duration) {
	for agent, buf := range m.aiChunkBuffers {
		if buf == nil || buf.content == "" {
			continue
		}
		if maxAge > 0 && time.Since(buf.lastFlush) < maxAge {
			continue
		}
		idx, ok := m.aiStreamActiveEntries[agent]
		if !ok || idx < 0 || idx >= len(m.logEntries) {
			continue
		}
		le := &m.logEntries[idx]
		le.streamContent += buf.content
		le.content = le.streamContent
		buf.content = ""
		buf.count = 0
		buf.lastFlush = time.Now()
		le.clearRenderCache()
		m.markEntryDirty(idx)
		m.viewportDirty = true
	}
}

// finalizeStreamingEntryForTool 收尾 toolName 这个工具**自己**发出去的那段流式条目。
//
// design / deepthinking 的 StreamHandler 只发 ai_chunk（没有 ai_stream_start，也没有对应 From
// 的 ai_stream_end / ai_response），于是该条目 streaming 恒为 true 且永远拿不到 markdown。
// 工具的调用结束是这段流唯一正确的终点；找不到对应流条目时直接返回，绝不凭空造条目。
func (m *model) finalizeStreamingEntryForTool(toolName string) {
	if toolName == "" {
		return
	}

	// 要收尾的条目有两路：该工具名下的活动槽位，以及按来源名匹配、仍挂着 streaming 的条目。
	targets := make(map[int]struct{})
	for key, idx := range m.aiStreamActiveEntries {
		if streamSlotBelongsToTool(key, toolName) && idx >= 0 && idx < len(m.logEntries) {
			targets[idx] = struct{}{}
		}
	}
	for i := range m.logEntries {
		le := &m.logEntries[i]
		if le.eventType == "ai_stream" && le.streaming && (le.from == toolName || le.agentName == toolName) {
			targets[i] = struct{}{}
		}
	}
	if len(targets) == 0 {
		return
	}

	// 尾部不丢：先把缓冲里没到节流阈值的最后几个 chunk 落地，再置定稿（反过来 streamContent 就少一截）。
	for key, buf := range m.aiChunkBuffers {
		if buf == nil || buf.content == "" || !streamSlotBelongsToTool(key, toolName) {
			continue
		}
		idx, ok := m.aiStreamActiveEntries[key]
		if !ok {
			continue
		}
		if _, want := targets[idx]; !want || idx < 0 || idx >= len(m.logEntries) {
			continue
		}
		le := &m.logEntries[idx]
		le.streamContent += buf.content
		le.content = le.streamContent
		buf.content = ""
		buf.count = 0
	}

	for idx := range targets {
		if idx < 0 || idx >= len(m.logEntries) {
			continue
		}
		le := &m.logEntries[idx]
		le.streaming = false
		le.finalized = true
		le.clearRenderCache()
		m.markEntryDirty(idx)
	}

	// 槽位必须清空：否则下一次同名调用的 chunk 会命中旧下标，把内容追加进上一条条目。
	for key := range m.aiStreamActiveEntries {
		if streamSlotBelongsToTool(key, toolName) {
			delete(m.aiStreamActiveEntries, key)
		}
	}
	for key := range m.aiStreamCompletedEntries {
		if streamSlotBelongsToTool(key, toolName) {
			delete(m.aiStreamCompletedEntries, key)
		}
	}
	for key := range m.aiChunkBuffers {
		if streamSlotBelongsToTool(key, toolName) {
			delete(m.aiChunkBuffers, key)
		}
	}
	m.viewportDirty = true
}

// streamSlotBelongsToTool 判断 streamSlotKey 造出的键是否属于某个工具：键要么是纯来源名
// （design / deepthinking），要么是"来源名#坐标"（并行委派分槽）；'#' 只出现在我们自己拼的键里。
func streamSlotBelongsToTool(slotKey, toolName string) bool {
	if slotKey == toolName {
		return true
	}
	return strings.HasPrefix(slotKey, toolName+"#")
}

func stringFromEventMap(m map[string]interface{}, key string) string {
	s, _ := m[key].(string)
	return s
}

// addTimelineEntry 是 m.timelineEntries 唯一的追加入口（曾经七处各自 append + 手写 timelineCacheKey）。
func (m *model) addTimelineEntry(e *TimelineEntry) {
	m.timelineEntries = append(m.timelineEntries, e)
	m.timelineCacheKey = ""
	// 全屏期间条目集变了必须重派生可见树行；打开全屏时 toggleTimelineFullscreen 会统一 rebuild。
	if m.timelineFullscreenMode {
		rebuildTimelineTreeRows(m)
	}
}

func timelineCoords(event *messaging.MessageEvent) (agent, delegation string) {
	if event == nil {
		return "", ""
	}
	return event.From, event.DelegationID
}

func (m *model) handleTaskEventMsg(msg taskEventMsg) (tea.Model, tea.Cmd) {
	// 求助走队列而不是弹层：第二条并发的 user_help_needed 曾被直接扔掉，提问的 Agent 就此卡住。

	// 用户对求助/授权的回答由 TUI 自己发布、又经消息总线回送一份：落到日志里只会变成一行 map[...] 噪音。
	if msg.event.Type == "user_help_response" {
		return m, listenForEvents(m.eventCh)
	}

	// 实时转向已注入某个 Agent 的上下文：指令原文在提交那一刻就写进正文了（postSteer），
	// 所以这里不落日志行，只更新瞬时提示；不处理它会落到 formatEventAsEntry 的 default 分支。
	if msg.event.Type == "steer_injected" {
		m.noteSteerInjected(msg.event)
		return m, listenForEvents(m.eventCh)
	}

	// MCP 状态迁移渲染成一行人类可读文本；不处理它会落到 formatEventAsEntry 的 default 分支。
	if msg.event.Type == "mcp_server_status" {
		entry := logEntry{
			timestamp: msg.event.Timestamp,
			eventType: "mcp_status",
			from:      msg.event.From,
			content:   formatMCPStatusEvent(msg.event.Content),
		}
		m.logEntries = append(m.logEntries, entry)
		m.viewportDirty = true
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "ai_response" {
		if usageData, ok := msg.event.Metadata["usage"]; ok {
			if usageMap, ok := usageData.(map[string]interface{}); ok {
				var completionVal int64
				if completionTokens, ok := usageMap["completion_tokens"]; ok {
					switch v := completionTokens.(type) {
					case float64:
						completionVal = int64(v)
					case int64:
						completionVal = v
					case int:
						completionVal = int64(v)
					}
				}
				m.outputTokens += completionVal

				var promptVal int64
				if promptTokens, ok := usageMap["prompt_tokens"]; ok {
					switch v := promptTokens.(type) {
					case float64:
						promptVal = int64(v)
					case int64:
						promptVal = v
					case int:
						promptVal = int64(v)
					}
				}
				m.inputTokens += promptVal

				var cacheCreationVal int64
				if cacheCreationTokens, ok := usageMap["cache_creation_input_tokens"]; ok {
					switch v := cacheCreationTokens.(type) {
					case float64:
						cacheCreationVal = int64(v)
					case int64:
						cacheCreationVal = v
					case int:
						cacheCreationVal = int64(v)
					}
				}
				m.cacheCreationInputTokens += cacheCreationVal

				var cacheReadVal int64
				if cacheReadTokens, ok := usageMap["cache_read_input_tokens"]; ok {
					switch v := cacheReadTokens.(type) {
					case float64:
						cacheReadVal = int64(v)
					case int64:
						cacheReadVal = v
					case int:
						cacheReadVal = int64(v)
					}
				}
				m.cacheReadInputTokens += cacheReadVal

				var totalInputVal int64
				if totalInputTokens, ok := usageMap["total_input_tokens"]; ok {
					switch v := totalInputTokens.(type) {
					case float64:
						totalInputVal = int64(v)
					case int64:
						totalInputVal = v
					case int:
						totalInputVal = int64(v)
					}
				} else {
					totalInputVal = promptVal + cacheReadVal + cacheCreationVal
				}
				m.totalInputTokens += totalInputVal

				agentName := msg.event.From
				if agentName == "" {
					agentName = "Unknown"
				}

				rt := m.runTokens(agentName)
				m.runAgent = agentName
				rt.InputTokens += promptVal
				rt.OutputTokens += completionVal
				rt.CacheReadInputTokens += cacheReadVal
				rt.CacheCreationInputTokens += cacheCreationVal
				rt.TotalInputTokens += totalInputVal

				// ContextTokens 是"最近一次调用的输入规模"，必须覆写而非累加：压缩后下一次调用要立刻反映压缩结果。
				if totalInputVal > 0 {
					m.setContextTokens(agentName, totalInputVal)
				}

				if m.taskRunning && msg.event.From != "" {
					m.currentAgent = msg.event.From
				}

				agentUsage, exists := m.tokenUsagePerAgent[agentName]
				if !exists {
					agentUsage = &AgentTokenUsage{AgentName: agentName}
					m.tokenUsagePerAgent[agentName] = agentUsage
				}
				agentUsage.InputTokens += promptVal
				agentUsage.OutputTokens += completionVal
				agentUsage.CacheCreationInputTokens += cacheCreationVal
				agentUsage.CacheReadInputTokens += cacheReadVal
				agentUsage.TotalInputTokens += totalInputVal
			}
		}
		// 三个发布方的 ai_response 总带 usage，不再按 content 长度自估；只失效不预渲染（预渲染会用过期 termWidth）。
		m.invalidateFooterCache()
	}

	if msg.event.Type == "model_info" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			if modelName, ok := contentMap["model"].(string); ok {
				m.currentModel = modelName
			}
			if agentName, ok := contentMap["agent"].(string); ok && agentName != "" {
				m.currentAgent = agentName
			}
			if providerName, ok := contentMap["provider"].(string); ok && providerName != "" {
				m.currentProvider = providerName
				m.refreshContextWindow()
			}
		}
		m.invalidateFooterCache()
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "model_routed" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			agent, _ := contentMap["agent"].(string)
			tier, _ := contentMap["tier"].(string)
			routedModel, _ := contentMap["model"].(string)
			if routedModel != "" {
				m.currentModel = routedModel
			}
			line := fmt.Sprintf("routed %s → %s tier", agent, strings.ToUpper(tier))
			if routedModel != "" {
				if score, ok := contentMap["score"].(float64); ok {
					line += fmt.Sprintf(" (%s, ai_score %.1f)", routedModel, score)
				} else {
					line += fmt.Sprintf(" (%s)", routedModel)
				}
			}
			m.logEntries = append(m.logEntries, logEntry{
				timestamp: msg.event.Timestamp,
				eventType: "status",
				from:      msg.event.From,
				content:   line,
				isVerbose: true,
			})
			m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		}
		m.invalidateFooterCache()
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "ai_stream_start" {
		agentName := msg.event.From
		if agentName == "" {
			agentName = "default"
		}
		slotKey := streamSlotKey(msg.event, agentName)

		entry := logEntry{
			timestamp:     msg.event.Timestamp,
			eventType:     "ai_stream",
			from:          agentName,
			agentName:     agentName,
			streamContent: "",
			streaming:     true,
			isVerbose:     false,
		}
		m.logEntries = append(m.logEntries, entry)
		idx := len(m.logEntries) - 1
		m.aiStreamActiveEntries[slotKey] = idx
		m.markEntryDirty(idx)
		m.viewportDirty = true
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "ai_chunk" {
		agentName := msg.event.From
		if agentName == "" {
			agentName = "default"
		}
		slotKey := streamSlotKey(msg.event, agentName)

		var content string
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			if c, ok := contentMap["content"].(string); ok {
				content = c
			}
		}

		if idx, ok := m.aiStreamActiveEntries[slotKey]; ok && idx >= 0 && idx < len(m.logEntries) {
			if m.aiChunkBuffers == nil {
				m.aiChunkBuffers = make(map[string]*aiChunkBuffer)
			}
			buf := m.aiChunkBuffers[slotKey]
			if buf == nil {
				buf = &aiChunkBuffer{lastFlush: time.Now()}
				m.aiChunkBuffers[slotKey] = buf
			}
			buf.content += content
			buf.count++

			shouldFlush := buf.count >= aiChunkRenderThreshold ||
				len(buf.content) >= aiChunkFlushMaxBytes ||
				(buf.count > 0 && time.Since(buf.lastFlush) >= aiChunkFlushInterval)
			if shouldFlush {
				le := &m.logEntries[idx]
				le.streamContent += buf.content
				le.content = le.streamContent
				le.clearRenderCache()
				m.markEntryDirty(idx)
				m.viewportDirty = true
				buf.content = ""
				buf.count = 0
				buf.lastFlush = time.Now()
			}
			return m, listenForEvents(m.eventCh)
		}

		entry := logEntry{
			timestamp:     msg.event.Timestamp,
			eventType:     "ai_stream",
			from:          agentName,
			agentName:     agentName,
			streamContent: content,
			content:       content,
			streaming:     true,
			isVerbose:     false,
		}
		m.logEntries = append(m.logEntries, entry)
		idx := len(m.logEntries) - 1
		m.aiStreamActiveEntries[slotKey] = idx
		m.markEntryDirty(idx)
		m.viewportDirty = true
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "ai_stream_end" {
		agentName := msg.event.From
		if agentName == "" {
			agentName = "default"
		}
		slotKey := streamSlotKey(msg.event, agentName)

		if idx, ok := m.aiStreamActiveEntries[slotKey]; ok && idx >= 0 && idx < len(m.logEntries) {
			if buf := m.aiChunkBuffers[slotKey]; buf != nil && buf.content != "" {
				le := &m.logEntries[idx]
				le.streamContent += buf.content
				le.content = le.streamContent
				le.clearRenderCache()
				m.markEntryDirty(idx)
				buf.content = ""
				buf.count = 0
			}
			m.logEntries[idx].streaming = false
			m.aiStreamCompletedEntries[slotKey] = idx
			delete(m.aiStreamActiveEntries, slotKey)
			m.markEntryDirty(idx)
			m.viewportDirty = true
		}
		delete(m.aiChunkBuffers, slotKey)
		return m, tea.Batch(listenForEvents(m.eventCh), m.ensureTick())
	}

	// 生成途中被 steering 打断：执行侧放弃了那半段生成（发的是 ai_stream_discard 而不是
	// ai_stream_end），这条槽位上的流式条目必须整条丢掉 —— 留在 transcript 里的是
	// 一段已经被推翻的正文。槽位不存在（中断发生在 ai_stream_start 之前、或槽已被清）
	// 时安全 no-op。
	if msg.event.Type == "ai_stream_discard" {
		agentName := msg.event.From
		if agentName == "" {
			agentName = "default"
		}
		m.discardStreamEntry(streamSlotKey(msg.event, agentName))
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "ai_response" {
		agentName := msg.event.From
		if agentName == "" {
			agentName = "default"
		}
		slotKey := streamSlotKey(msg.event, agentName)

		content := ""
		if s, ok := msg.event.Content.(string); ok {
			content = s
		} else {
			content = fmt.Sprintf("%v", msg.event.Content)
		}

		if idx, ok := m.aiStreamCompletedEntries[slotKey]; ok && idx >= 0 && idx < len(m.logEntries) {
			le := &m.logEntries[idx]
			if content == "" && le.streamContent != "" {
				content = le.streamContent
			}
			if content != "" {
				le.streamContent = content
				le.content = content
			}
			le.eventType = "ai_response"
			le.finalized = true
			le.streaming = false
			le.from = agentName
			le.clearRenderCache()
			m.markEntryDirty(idx)
			m.viewportDirty = true
			delete(m.aiStreamCompletedEntries, slotKey)
			delete(m.aiChunkBuffers, slotKey)
			return m, tea.Batch(listenForEvents(m.eventCh), m.ensureTick())
		}

		if idx, ok := m.aiStreamActiveEntries[slotKey]; ok && idx >= 0 && idx < len(m.logEntries) {
			le := &m.logEntries[idx]
			if content == "" && le.streamContent != "" {
				content = le.streamContent
			}
			if content != "" {
				le.streamContent = content
				le.content = content
			}
			le.eventType = "ai_response"
			le.finalized = true
			le.streaming = false
			le.from = agentName
			le.clearRenderCache()
			m.markEntryDirty(idx)
			m.viewportDirty = true
			delete(m.aiStreamActiveEntries, slotKey)
			delete(m.aiChunkBuffers, slotKey)
			return m, tea.Batch(listenForEvents(m.eventCh), m.ensureTick())
		}

	}

	if msg.event.Type == "llm_call_start" {
		entry := formatEventAsEntry(msg.event)
		entry.isToolRunning = true

		callID := fmt.Sprintf("llm_%s_%d", msg.event.From, msg.event.Timestamp.UnixNano())
		entry.toolCallID = callID

		agent, delegation := timelineCoords(msg.event)
		m.addTimelineEntry(&TimelineEntry{
			ID:           callID,
			Kind:         TimelineKindLLMCall,
			Timestamp:    msg.event.Timestamp,
			Status:       ToolStatusRunning,
			Name:         "llm_call",
			Detail:       entry.content,
			Agent:        agent,
			DelegationID: delegation,
		})

		m.logEntries = append(m.logEntries, entry)
		m.viewportDirty = true
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])

		m.llmCallActiveEntries[msg.event.From] = len(m.logEntries) - 1
		m.activeAnim = true

		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "llm_call_end" {
		// 时长先解析、先记账：llm_call_start 被总线丢掉时配不上那一行，但这次调用真的花了那么多时间。
		var llmDur time.Duration
		if durationRaw, ok := msg.event.Metadata["duration_seconds"]; ok {
			if dur, ok := durationRaw.(float64); ok {
				llmDur = time.Duration(dur * float64(time.Second))
			}
		}
		m.recordLLMLatency(msg.event, msg.event.Timestamp, llmDur)

		agent, delegation := timelineCoords(msg.event)
		if idx, ok := m.llmCallActiveEntries[msg.event.From]; ok && idx >= 0 && idx < len(m.logEntries) {
			delete(m.llmCallActiveEntries, msg.event.From)

			for i := len(m.timelineEntries) - 1; i >= 0; i-- {
				te := m.timelineEntries[i]
				// 按坐标配对，而不是"最后一条 running 的 LLMCall"：并行委派下 A 的 end 会关掉 B 那一行。
				if te.Kind == TimelineKindLLMCall && te.Status == ToolStatusRunning &&
					te.Agent == agent && te.DelegationID == delegation {
					te.Status = ToolStatusSuccess
					te.Duration = llmDur
					te.IsError = false
					if errStr, ok := msg.event.Metadata["error"]; ok && errStr != "" {
						te.Status = ToolStatusError
						te.IsError = true
						te.Detail = fmt.Sprintf("%v", errStr)
					}
					break
				}
			}
			m.timelineCacheKey = ""

			le := &m.logEntries[idx]
			le.isToolRunning = false

			if durationRaw, ok := msg.event.Metadata["duration_seconds"]; ok {
				var duration float64
				switch v := durationRaw.(type) {
				case float64:
					duration = v
				case int:
					duration = float64(v)
				}

				modelName, _ := msg.event.Metadata["model"].(string)
				if modelName == "" {
					if m, ok := msg.event.Content.(map[string]interface{}); ok {
						modelName, _ = m["model"].(string)
					}
				}

				hasError := false
				if errStr, ok := msg.event.Metadata["error"]; ok && errStr != "" {
					hasError = true
				}

				if hasError {
					le.content = fmt.Sprintf("✗ [%s] · %.2fs", modelName, duration)
				} else {
					le.content = fmt.Sprintf("✓ [%s] · %.2fs", modelName, duration)
				}
			} else {
				le.content = "◂ LLM call completed"
			}

			le.clearRenderCache()
			m.markEntryDirty(idx)
			m.updateActiveAnim()
			m.viewportDirty = true
			m.rebuildViewportScrollLock()
		}
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "thinking" {
		thinkingText := ""
		switch content := msg.event.Content.(type) {
		case string:
			thinkingText = content
		case map[string]interface{}:
			if text, ok := content["content"].(string); ok {
				thinkingText = text
			}
		}
		if thinkingText == "" {
			return m, listenForEvents(m.eventCh)
		}

		maxThinkingLen := 10000
		if len(thinkingText) > maxThinkingLen {
			thinkingText = thinkingText[:maxThinkingLen] + "\n\n[...思考内容已截断...]"
		}

		merged := false
		if n := len(m.logEntries); n > 0 && m.logEntries[n-1].eventType == "thinking" && m.logEntries[n-1].from == msg.event.From {
			lastIdx := n - 1
			last := &m.logEntries[lastIdx]
			if len(last.content)+len(thinkingText) <= 2*maxThinkingLen {
				last.content += "\n" + thinkingText
				last.timestamp = msg.event.Timestamp
				last.clearRenderCache()
				m.markEntryDirty(lastIdx)
				m.viewportDirty = true
				merged = true
			}
		}
		if !merged {
			entry := logEntry{
				timestamp: msg.event.Timestamp,
				eventType: "thinking",
				from:      msg.event.From,
				content:   thinkingText,
				isVerbose: false,
			}

			m.logEntries = append(m.logEntries, entry)
			m.viewportDirty = true
			m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		}

		callID := fmt.Sprintf("thinking_%s_%d", msg.event.From, msg.event.Timestamp.UnixNano())

		preview := thinkingText
		preview = strings.ReplaceAll(preview, "\n", " ")
		if len(preview) > 80 {
			preview = preview[:80] + "..."
		}

		agent, delegation := timelineCoords(msg.event)
		m.addTimelineEntry(&TimelineEntry{
			ID:           callID,
			Kind:         TimelineKindThinking,
			Timestamp:    msg.event.Timestamp,
			Status:       ToolStatusSuccess,
			Name:         "thinking",
			Detail:       preview,
			Agent:        agent,
			DelegationID: delegation,
		})

		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "user_help_needed" {
		// 求助进队列而不是弹层（ask-panel-redesign §4/§9）：面板是 footer 的一块，transcript 保持可见。
		var startCmd tea.Cmd
		if content, ok := msg.event.Content.(map[string]interface{}); ok {
			// 需要自由文本时切到 INSERT：否则按键会先被 NORMAL 模式的命令行吃掉（主输入框从不 blur）。
			if p := m.enqueueAsk(content, msg.event.From); p != nil && p.inputMode {
				startCmd = m.enterInsertMode()
			}
		} else {
			// 不是 map 的旧形状也要能答：包一层，而不是丢掉这次求助。
			m.enqueueAsk(map[string]interface{}{
				"question": fmt.Sprintf("%v", msg.event.Content),
			}, msg.event.From)
		}
		// 到达时不写 transcript 痕迹：问题原文已经在 ask_user_for_help 的工具卡里，答完那条会补齐。
		return m, tea.Batch(listenForEvents(m.eventCh), startCmd)
	}

	if msg.event.Type == "commit_context_loaded" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			if count, ok := contentMap["count"].(float64); ok {
				countInt := int(count)
				entry := logEntry{
					timestamp: msg.event.Timestamp,
					eventType: "commit_context",
					from:      msg.event.From,
					content:   fmt.Sprintf("📦 Loaded %d relevant commit(s) for context", countInt),
				}
				agent, delegation := timelineCoords(msg.event)
				m.addTimelineEntry(&TimelineEntry{
					ID:           fmt.Sprintf("ctx_%d", msg.event.Timestamp.UnixNano()),
					Kind:         TimelineKindContextEvent,
					Timestamp:    msg.event.Timestamp,
					Status:       ToolStatusSuccess,
					Name:         "commit_context",
					Detail:       fmt.Sprintf("Loaded %d commits", countInt),
					Agent:        agent,
					DelegationID: delegation,
				})
				m.logEntries = append(m.logEntries, entry)
				m.viewportDirty = true
				m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
			}
		}
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "context_compressed" ||
		msg.event.Type == "context_emergency_compressed" ||
		msg.event.Type == "context_ultimate_compressed" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			if compTokens := parseEventInt(contentMap["compressed_tokens"], 0); compTokens > 0 {
				m.setContextTokens(msg.event.From, int64(compTokens))
			}
			// 三档的累计效果只在这个共享分支统计一次（它不 return）；各档自己的分支只写日志与时间线。
			m.recordCompression(string(msg.event.Type), contentMap)
		}
	}

	if msg.event.Type == "context_compressed" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			origTokens := parseEventInt(contentMap["original_tokens"], 0)
			compTokens := parseEventInt(contentMap["compressed_tokens"], 0)
			savedTokens := parseEventInt(contentMap["saved_tokens"], 0)
			savedPercent := 0.0
			if sp, ok := contentMap["saved_percent"].(float64); ok {
				savedPercent = sp
			}
			truncCount := parseEventInt(contentMap["truncated_count"], 0)
			var detailLines []string
			detailLines = append(detailLines, fmt.Sprintf("Context compressed: %d → %d tokens (saved %d tokens, %.1f%%)", origTokens, compTokens, savedTokens, savedPercent))
			detailLines = append(detailLines, fmt.Sprintf("Truncated %d tool result(s):", truncCount))
			// 两个发布方给的是 []map[string]interface{}，只断言 []interface{} 会让明细在真机上永远是空的。
			for _, tm := range compressionToolEntries(contentMap) {
				toolName := ""
				if tn, ok := tm["tool_name"].(string); ok {
					toolName = tn
				}
				oTokens := parseEventInt(tm["original_tokens"], 0)
				kTokens := parseEventInt(tm["kept_tokens"], 0)
				sTokens := parseEventInt(tm["omitted_tokens"], 0)
				detailLines = append(detailLines, fmt.Sprintf("  %s: %d → %d tokens (saved %d)", toolName, oTokens, kTokens, sTokens))
			}
			detail := strings.Join(detailLines, "\n")
			entry := logEntry{
				timestamp: msg.event.Timestamp,
				eventType: "context_compressed",
				from:      msg.event.From,
				content:   fmt.Sprintf("🧠 Context compressed: %d → %d tokens (%.1f%%)", origTokens, compTokens, savedPercent),
				isVerbose: true,
			}
			agent, delegation := timelineCoords(msg.event)
			m.addTimelineEntry(&TimelineEntry{
				ID:           fmt.Sprintf("ctx_comp_%d", msg.event.Timestamp.UnixNano()),
				Kind:         TimelineKindContextEvent,
				Timestamp:    msg.event.Timestamp,
				Status:       ToolStatusSuccess,
				Name:         "Context Compressed",
				Detail:       detail,
				Agent:        agent,
				DelegationID: delegation,
			})
			m.logEntries = append(m.logEntries, entry)
			m.viewportDirty = true
			m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		}
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "context_emergency_compressed" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			origTokens := parseEventInt(contentMap["original_tokens"], 0)
			compTokens := parseEventInt(contentMap["compressed_tokens"], 0)
			savedTokens := parseEventInt(contentMap["saved_tokens"], 0)
			entry := logEntry{
				timestamp: msg.event.Timestamp,
				eventType: "context_emergency_compressed",
				from:      msg.event.From,
				content:   fmt.Sprintf("⚡ Emergency compression: %d → %d tokens (saved %d)", origTokens, compTokens, savedTokens),
				isVerbose: true,
			}
			agent, delegation := timelineCoords(msg.event)
			m.addTimelineEntry(&TimelineEntry{
				ID:           fmt.Sprintf("ctx_emg_%d", msg.event.Timestamp.UnixNano()),
				Kind:         TimelineKindContextEvent,
				Timestamp:    msg.event.Timestamp,
				Status:       ToolStatusSuccess,
				Name:         "Emergency Compression",
				Agent:        agent,
				DelegationID: delegation,
				Detail: fmt.Sprintf("Context: %d → %d tokens (saved %d)",
					origTokens, compTokens, savedTokens),
			})
			m.logEntries = append(m.logEntries, entry)
			m.viewportDirty = true
			m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		}
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "context_ultimate_compressed" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			origTokens := parseEventInt(contentMap["original_tokens"], 0)
			compTokens := parseEventInt(contentMap["compressed_tokens"], 0)
			savedTokens := parseEventInt(contentMap["saved_tokens"], 0)
			totalPlans := parseEventInt(contentMap["total_plans"], 0)
			keptPlans := parseEventInt(contentMap["kept_plans"], 0)
			userInputs := parseEventInt(contentMap["user_inputs"], 0)
			truncated, _ := contentMap["truncated"].(bool)
			detailText, _ := contentMap["detail"].(string)

			entry := logEntry{
				timestamp: msg.event.Timestamp,
				eventType: "context_ultimate_compressed",
				from:      msg.event.From,
				content: fmt.Sprintf("⚡ Ultimate compression: %d → %d tokens, kept %d/%d plans, user_inputs=%d, truncated=%v",
					origTokens, compTokens, keptPlans, totalPlans, userInputs, truncated),
				isVerbose: true,
			}
			agent, delegation := timelineCoords(msg.event)
			m.addTimelineEntry(&TimelineEntry{
				ID:           fmt.Sprintf("ctx_ult_%d", msg.event.Timestamp.UnixNano()),
				Kind:         TimelineKindContextEvent,
				Timestamp:    msg.event.Timestamp,
				Status:       ToolStatusSuccess,
				Name:         "Ultimate Compression",
				Agent:        agent,
				DelegationID: delegation,
				Detail: strings.Join([]string{
					detailText,
					fmt.Sprintf("Context: %d → %d tokens (saved %d)", origTokens, compTokens, savedTokens),
					fmt.Sprintf("Plans kept: %d/%d, user inputs: %d, truncated: %v", keptPlans, totalPlans, userInputs, truncated),
				}, "\n"),
			})
			m.logEntries = append(m.logEntries, entry)
			m.viewportDirty = true
			m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		}
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "thinklink_entry" {
		if contentMap, ok := msg.event.Content.(map[string]interface{}); ok {
			e := ThinklinkEntry{
				ID:      stringFromEventMap(contentMap, "id"),
				Kind:    stringFromEventMap(contentMap, "kind"),
				Agent:   stringFromEventMap(contentMap, "agent"),
				Content: stringFromEventMap(contentMap, "content"),
				// 实时事件既没有 rollout 坐标（会话还没落盘）也没有内存切点（没有消息下标）⇒ 不可 fork。
				RolloutOrdinal: -1,
			}
			if e.Agent == "" {
				// 事件来源即发布方 Agent 名（Publish 的 from 参数）
				e.Agent = msg.event.Source
			}
			if tsStr, ok := contentMap["timestamp"].(string); ok {
				if parsed, err := time.Parse(time.RFC3339Nano, tsStr); err == nil {
					e.Timestamp = parsed
				} else {
					e.Timestamp = msg.event.Timestamp
				}
			} else {
				e.Timestamp = msg.event.Timestamp
			}
			e.Step = parseEventInt(contentMap["step"], 0)

			if e.Content == "" {
				slog.Debug("TUI: dropped malformed thinklink_entry event",
					"id", e.ID, "kind", e.Kind)
			} else {
				m.thinklinkEntries = append(m.thinklinkEntries, e)
			}
		} else {
			slog.Debug("TUI: dropped thinklink_entry event with unexpected payload type")
		}
		return m, listenForEvents(m.eventCh)
	}

	if msg.event.Type == "tool_call_result" {
		toolName := getToolNameFromEventContent(msg.event.Content)
		// 先收尾该工具自己发出去的那段流（design / deepthinking 只有 ai_chunk）：三条分派路径都从这里过。
		m.finalizeStreamingEntryForTool(toolName)

		callID := getToolCallIDFromEventContent(msg.event.Content)
		if callID != "" {
			if toolEntry, ok := m.toolCallEntries[callID]; ok {
				resultContent := getResultFromEventContent(msg.event.Content)
				isError := strings.HasPrefix(resultContent, "Error:")
				toolEntry.SetResult(ToolResultInfo{
					ToolCallID: callID,
					Name:       toolEntry.Call.Name,
					Content:    resultContent,
					IsError:    isError,
				})
				for i := len(m.timelineEntries) - 1; i >= 0; i-- {
					entry := m.timelineEntries[i]
					if entry.ID == callID && entry.Kind == TimelineKindTool {
						entry.Status = ToolStatusSuccess
						entry.Duration = time.Since(entry.Timestamp)
						entry.IsError = isError
						if isError {
							entry.Status = ToolStatusError
						}
						entry.Detail = extractToolSummary(toolEntry.Call.Name, toolEntry.Call.Arguments)
						m.recordToolLatency(msg.event, callID, toolEntry.Call.Name, entry.Timestamp, entry.Duration)
						break
					}
					found := false
					for j := range entry.SubEntries {
						if entry.SubEntries[j].ID == callID {
							sub := entry.SubEntries[j]
							sub.Status = ToolStatusSuccess
							sub.Duration = time.Since(sub.Timestamp)
							sub.IsError = isError
							if isError {
								sub.Status = ToolStatusError
							}
							sub.Detail = extractToolSummary(toolEntry.Call.Name, toolEntry.Call.Arguments)
							// 合并组里每一条都要单独进窗口：只给整组记一次的话，"近 20 次"会变成"近 20 组"。
							m.recordToolLatency(msg.event, callID, toolEntry.Call.Name, sub.Timestamp, sub.Duration)
							found = true
							break
						}
					}
					if found {
						break
					}
				}
				m.timelineCacheKey = ""
				if idx := findLogEntryByToolCallID(m.logEntries, callID); idx >= 0 {
					le := &m.logEntries[idx]
					le.content = resultContent
					le.isToolRunning = false
					le.diffText = extractDiffFromResult(resultContent)
					le.clearRenderCache()
					m.markEntryDirty(idx)
					m.viewportDirty = true
				}
				delete(m.toolCallEntries, callID)
				m.updateActiveAnim()
				m.viewportDirty = true
				m.rebuildViewportScrollLock()
				return m, listenForEvents(m.eventCh)
			}
		}
		if toolName != "" {
			if matchedID, matchedEntry := findRunningEntryByName(m.toolCallEntries, toolName); matchedEntry != nil {
				resultContent := getResultFromEventContent(msg.event.Content)
				isError := strings.HasPrefix(resultContent, "Error:")
				matchedEntry.SetResult(ToolResultInfo{
					ToolCallID: matchedID,
					Name:       matchedEntry.Call.Name,
					Content:    resultContent,
					IsError:    isError,
				})
				for i := len(m.timelineEntries) - 1; i >= 0; i-- {
					entry := m.timelineEntries[i]
					if entry.ID == matchedID && entry.Kind == TimelineKindTool {
						entry.Status = ToolStatusSuccess
						entry.Duration = time.Since(entry.Timestamp)
						entry.IsError = isError
						if isError {
							entry.Status = ToolStatusError
						}
						entry.Detail = extractToolSummary(matchedEntry.Call.Name, matchedEntry.Call.Arguments)
						m.recordToolLatency(msg.event, matchedID, matchedEntry.Call.Name, entry.Timestamp, entry.Duration)
						break
					}
					found := false
					for j := range entry.SubEntries {
						if entry.SubEntries[j].ID == matchedID {
							sub := entry.SubEntries[j]
							sub.Status = ToolStatusSuccess
							sub.Duration = time.Since(sub.Timestamp)
							sub.IsError = isError
							if isError {
								sub.Status = ToolStatusError
							}
							sub.Detail = extractToolSummary(matchedEntry.Call.Name, matchedEntry.Call.Arguments)
							m.recordToolLatency(msg.event, matchedID, matchedEntry.Call.Name, sub.Timestamp, sub.Duration)
							found = true
							break
						}
					}
					if found {
						break
					}
				}
				m.timelineCacheKey = ""
				if idx := findLogEntryByToolCallID(m.logEntries, matchedID); idx >= 0 {
					le := &m.logEntries[idx]
					le.content = resultContent
					le.isToolRunning = false
					le.diffText = extractDiffFromResult(resultContent)
					le.clearRenderCache()
					m.markEntryDirty(idx)
					m.viewportDirty = true
				}
				delete(m.toolCallEntries, matchedID)
				m.updateActiveAnim()
				m.viewportDirty = true
				m.rebuildViewportScrollLock()
				return m, listenForEvents(m.eventCh)
			}
		}
	}

	// status_update 是「长耗时操作期间的进度」上报（payload 的 phase 区分是哪一种：
	// tool_args = 模型正在生成长工具参数，delegate_queue = 委派在等并发槽，
	// delegate_running = 委派已拿到槽位、子 Agent 在跑）。它只更新已存在的那条 running
	// 条目，不落日志行 —— 每 2 秒一条的噪音会把正文冲走；认不出的 phase 直接忽略，
	// 不能落到下面的兜底分支 append 一条空日志。
	if msg.event.Type == llm.StatusUpdateEventType {
		m.applyStatusProgress(msg.event)
		return m, listenForEvents(m.eventCh)
	}

	// 委派生命周期（delegate_started / delegate_finished，见 llm/delegate_lifecycle.go）
	// 只改时间线上那条 delegate_* 运行行的执行态：不落日志行 —— 落到下面 formatEventAsEntry
	// 的 default 分支会打印一行 map[...] 噪音，而这两条事件每秒都可能来（并行委派）。
	if msg.event.Type == llm.DelegateStartedEventType {
		m.applyDelegateStarted(msg.event)
		return m, listenForEvents(m.eventCh)
	}
	if msg.event.Type == llm.DelegateFinishedEventType {
		m.applyDelegateFinished(msg.event)
		return m, listenForEvents(m.eventCh)
	}

	entry := formatEventAsEntry(msg.event)

	if entry.eventType == "tool_call_start" && entry.toolCallID != "" {
		m.toolCallEntries[entry.toolCallID] = entry.toolEntry
		m.activeAnim = true
	}

	if entry.eventType == "tool_call_start" && entry.toolCallID != "" && entry.toolEntry != nil {
		agent, delegation := timelineCoords(msg.event)
		merged := false
		if len(m.timelineEntries) > 0 {
			lastEntry := m.timelineEntries[len(m.timelineEntries)-1]
			// 合并还要求同一 Agent、同一轮委派：并行委派下两个 Coding 的 read_file 会串成同一个节点。
			if lastEntry.Kind == TimelineKindTool &&
				lastEntry.Name == entry.toolName &&
				lastEntry.Agent == agent &&
				lastEntry.DelegationID == delegation &&
				IsMergeableTool(entry.toolName) {
				lastEntry.SubEntries = append(lastEntry.SubEntries, &TimelineEntry{
					ID:           entry.toolCallID,
					Kind:         TimelineKindTool,
					Timestamp:    entry.timestamp,
					Status:       ToolStatusRunning,
					Name:         entry.toolName,
					Detail:       entry.executionSummary,
					Agent:        agent,
					DelegationID: delegation,
				})
				merged = true
			}
		}

		if !merged {
			m.addTimelineEntry(&TimelineEntry{
				ID:           entry.toolCallID,
				Kind:         TimelineKindTool,
				Timestamp:    entry.timestamp,
				Status:       ToolStatusRunning,
				Name:         entry.toolName,
				Detail:       entry.executionSummary,
				Agent:        agent,
				DelegationID: delegation,
			})
		}
		m.timelineCacheKey = ""
	}

	m.logEntries = append(m.logEntries, entry)
	m.viewportDirty = true
	m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	return m, listenForEvents(m.eventCh)
}

func (m *model) handleTaskCompleteMsg(msg taskCompleteMsg) (tea.Model, tea.Cmd) {
	m.taskRunning = false
	// 任务结束：没等到回执的 steering 计数一并作废（那一轮的循环已经退出，回执不会再来了）。
	m.pendingSteerCount = 0
	// 收尾这一刻把 total 定格（含把"正停着"那段先结算掉），否则空闲态每秒仍在重画整段面板。
	m.freezeTotal(time.Now())
	m.viewportDirty = true
	// 任务结束（含取消/异常）后 tick 链可能就此停下，缓冲里的尾部文字再无机会落地。
	m.flushStreamBuffers(0)
	m.updateActiveAnim()
	if m.anim != nil {
		m.anim.Reset()
	}
	m.currentAgent = ""
	m.dialogStack.CloseDialog("confirm_dialog")
	m.invalidateFooterCache()

	if m.taskCancelled {
		m.taskCancelled = false
		if m.currentTask != nil {
			// 旧 cancel 必须先调用再替换（否则漏一个永远活着的 context），新的这份必须挂在 shutdown.Root() 下。
			if m.currentTask.CancelFunc != nil {
				m.currentTask.CancelFunc()
			}
			newCtx, newCancel := context.WithCancel(shutdown.Root())
			m.currentTask.Context = newCtx
			m.currentTask.CancelFunc = newCancel
			m.currentTask.Status = "finished"
		}
		return m, nil
	}
	m.taskCancelled = false

	if msg.err != nil {
		m.errMsg = msg.err.Error()
		m.logEntries = append(m.logEntries, logEntry{
			timestamp: time.Now(),
			eventType: "error",
			content:   msg.err.Error(),
		})
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
		d := components.NewTaskCompleteDialog(false, "❌ Task Failed\n\n"+msg.err.Error(), components.Language(m.currentLang))
		d.SetBounds(m.termWidth, m.termHeight)
		m.dialogStack.Push(d)
	} else {
		d := components.NewTaskCompleteDialog(true, "All tasks have been finished.", components.Language(m.currentLang))
		d.SetBounds(m.termWidth, m.termHeight)
		m.dialogStack.Push(d)
	}

	// 这里**不**清输入框：清空是提交那一步的事；运行期间输入框一直可以打字起草下一条指令。
	return m, nil
}

// streamSlotKey 是流式缓冲 / 活动条目 / 已完成条目三张表共用的键：只按 Agent 名分槽在并行
// 委派下会把两股流粘成一段（坐标为空时退回按名字）。这个键**不能**当显示名用。
func streamSlotKey(event *messaging.MessageEvent, agentName string) string {
	if event == nil || event.DelegationID == "" {
		return agentName
	}
	return agentName + "#" + event.DelegationID
}

// formatMCPStatusEvent 把 payload 还原成 ServerHealth，真正拼字符串的是 mcp.FormatServerLine。
func formatMCPStatusEvent(content interface{}) string {
	m, ok := content.(map[string]interface{})
	if !ok {
		return "mcp: status update"
	}
	h := mcp.ServerHealth{
		Name:        stringFromEventMap(m, "server"),
		State:       mcp.ServerStateFromString(stringFromEventMap(m, "state")),
		Error:       stringFromEventMap(m, "error"),
		Attempt:     intFromEventMap(m, "attempt"),
		MaxAttempts: intFromEventMap(m, "max_attempts"),
		Tools:       intFromEventMap(m, "tools"),
		Curated:     intFromEventMap(m, "curated"),
	}
	return mcp.FormatServerLine(h)
}

// applyStatusProgress 把一条 status_update 按 payload 的 phase 落到对应的 running 条目上：
//   - phase=tool_args：该 Agent 当前 running 的 LLMCall 条目，写累计字节数（ProgressBytes）；
//   - phase=delegate_queue：排队中的那条 delegate_* 工具行，标记 ProgressPhase（渲染期算耗时）；
//   - phase=delegate_running：已拿到并发槽、正在跑的那条 delegate_* 工具行，标记执行态
//     （ProgressPhase + 目标 Agent + 起算时刻）。
//
// 认不出的 phase 与找不到匹配条目的情况都静默忽略：新建一条只有进度、没有调用的条目
// 只会误导读者（事件先于 tool_call_start 到、或那一行被总线丢了）。
func (m *model) applyStatusProgress(ev *messaging.MessageEvent) {
	content, ok := ev.Content.(map[string]interface{})
	if !ok {
		return
	}
	switch stringFromEventMap(content, "phase") {
	case llm.ToolArgsProgressPhase:
		m.applyToolArgsProgress(content, ev.From)
	case llm.DelegateQueueProgressPhase:
		m.applyDelegateQueueProgress(content)
	case llm.DelegateRunningProgressPhase:
		m.applyDelegateRunningProgress(content)
	}
}

// applyToolArgsProgress 把 status_update(phase=tool_args) 落到该 Agent 当前 running 的
// LLMCall 条目上。
func (m *model) applyToolArgsProgress(content map[string]interface{}, from string) {
	bytes := intFromEventMap(content, "bytes")
	if bytes <= 0 {
		return
	}
	agent := stringFromEventMap(content, "agent")
	if agent == "" {
		agent = from
	}
	for i := len(m.timelineEntries) - 1; i >= 0; i-- {
		te := m.timelineEntries[i]
		// 按坐标（Agent）配对，而不是"最后一条 running 的 LLMCall"：并行委派下会把
		// 进度写到别人那一行；同一 Agent 同时跑两条时取最近的那条。
		if te.Kind == TimelineKindLLMCall && te.Status == ToolStatusRunning && te.Agent == agent {
			te.ProgressBytes = bytes
			m.timelineCacheKey = ""
			return
		}
	}
}

// applyDelegateQueueProgress 把 status_update(phase=delegate_queue) 落到排队中的那条
// delegate_* 工具行上。匹配坐标是工具名（payload 的 tool；缺失时按 agent 拼回
// delegate_<agent>）而不是 Agent 字段 —— 委派行的 Agent 是 director，并行排队时
// 两条 delegate_* 的 Agent 完全相同。
func (m *model) applyDelegateQueueProgress(content map[string]interface{}) {
	te := m.findRunningDelegateEntry(delegateToolNameFromContent(content), "")
	if te == nil {
		return
	}
	te.ProgressPhase = llm.DelegateQueueProgressPhase
	m.timelineCacheKey = ""
}

// applyDelegateRunningProgress 把 status_update(phase=delegate_running) 落到正在跑的
// 那条 delegate_* 工具行上：排队态切成执行态，并刷新「已运行」的起算点。
//
// 心跳每 30s 一条，只改这一行的进度字段（不新增行、不落日志）。起算点 = 收到心跳的
// 时刻 - payload 带的 running_ms：发布侧的 running 从拿到并发槽起算，直接拿它做锚点，
// 每次心跳都把渲染期 time.Since 的漂移校回真实值。匹配坐标与排队期同一套（工具名；
// delegate_running 载荷不带 delegation_id，并行跑两个同名 delegate_* 时分不出谁是谁）。
func (m *model) applyDelegateRunningProgress(content map[string]interface{}) {
	te := m.findRunningDelegateEntry(delegateToolNameFromContent(content), "")
	if te == nil {
		return
	}
	te.ProgressPhase = llm.DelegateRunningProgressPhase
	te.ProgressAgent = stringFromEventMap(content, "agent")
	if running := time.Duration(intFromEventMap(content, "running_ms")) * time.Millisecond; running > 0 {
		te.ProgressSince = time.Now().Add(-running)
	} else if te.ProgressSince.IsZero() {
		te.ProgressSince = time.Now()
	}
	m.timelineCacheKey = ""
}

// applyDelegateStarted 消费 delegate_started：把那条 delegate_* 工具行切到「委派执行中」。
// payload 带 delegation_id（= 委派 call id = 那条工具行的 ID），先按它精确定位 ——
// 并行跑两个同名 delegate_* 时只有 ID 能分辨谁是谁；缺失才退回按工具名。
//
// 注意 delegation_id 在 Content 里，不在 event.DelegationID：TUI 走的是 legacy
// MessageConsumer（内部适配器 toMessageEvent 不带 DelegationID 字段），实测到达时
// 该字段为空，按 payload 键名读才拿得到。
func (m *model) applyDelegateStarted(ev *messaging.MessageEvent) {
	content, ok := ev.Content.(map[string]interface{})
	if !ok {
		return
	}
	te := m.findRunningDelegateEntry(delegateToolNameFromContent(content), stringFromEventMap(content, "delegation_id"))
	if te == nil {
		return
	}
	te.ProgressPhase = llm.DelegateRunningProgressPhase
	te.ProgressAgent = stringFromEventMap(content, "agent")
	if te.ProgressSince.IsZero() {
		te.ProgressSince = time.Now()
	}
	m.timelineCacheKey = ""
}

// applyDelegateFinished 消费 delegate_finished：把「委派执行中」的进度态清掉，避免那一行
// 永远停在「已运行 …」。收尾的耗时 / 成功失败由紧随其后的 tool_call_result 落到
// Duration / Status，这里不清条目本体（它其实还是 running 的，直到回执到达）。
//
// 有 delegation_id 就只按 ID 找：找不到说明那一行已经收尾了 —— 此时**不能**退回按
// 工具名匹配，否则会把另一个并行的同名委派正在跑的进度态抹掉。
func (m *model) applyDelegateFinished(ev *messaging.MessageEvent) {
	content, ok := ev.Content.(map[string]interface{})
	if !ok {
		return
	}
	te := m.findRunningDelegateEntry(delegateToolNameFromContent(content), stringFromEventMap(content, "delegation_id"))
	if te == nil {
		return
	}
	te.ProgressPhase = ""
	te.ProgressAgent = ""
	te.ProgressSince = time.Time{}
	m.timelineCacheKey = ""
}

// delegateToolNameFromContent 从委派进度 / 生命周期 payload 取工具名；缺失时按 agent
// 拼回 delegate_<agent>（发布侧两个都带，这条是兜底）。
func delegateToolNameFromContent(content map[string]interface{}) string {
	if tool := stringFromEventMap(content, "tool"); tool != "" {
		return tool
	}
	if agent := stringFromEventMap(content, "agent"); agent != "" {
		return "delegate_" + agent
	}
	return ""
}

// findRunningDelegateEntry 找那条 running 的 delegate_* 工具行。delegationID 非空时只按
// 工具行 ID（= 委派 call id）精确定位、找不到就返回 nil（不退回按名字：那会命中并行跑着
// 的另一个同名委派）；为空时才按工具名取最近一条 running 行。
func (m *model) findRunningDelegateEntry(tool, delegationID string) *TimelineEntry {
	if delegationID != "" {
		for i := len(m.timelineEntries) - 1; i >= 0; i-- {
			te := m.timelineEntries[i]
			if te.Kind == TimelineKindTool && te.Status == ToolStatusRunning && te.ID == delegationID {
				return te
			}
		}
		return nil
	}
	if tool == "" {
		return nil
	}
	for i := len(m.timelineEntries) - 1; i >= 0; i-- {
		te := m.timelineEntries[i]
		if te.Kind == TimelineKindTool && te.Status == ToolStatusRunning && te.Name == tool {
			return te
		}
	}
	return nil
}

// intFromEventMap 读一个数值字段：总线上的数字可能是 int（进程内直传），也可能是 float64。
func intFromEventMap(m map[string]interface{}, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}
