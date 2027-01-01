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

// flushStreamBuffers writes the throttled stream text that has arrived but not yet reached the log into its entry; maxAge<=0 flushes unconditionally.
// The 300ms timeout used to be evaluated only when the next chunk arrived, so a stalled model or an aborted stream never showed anything.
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

// finalizeStreamingEntryForTool closes the streaming entry that toolName itself published.
//
// The design / deepthinking StreamHandler only sends ai_chunk (no ai_stream_start and no matching From
// for ai_stream_end / ai_response), so that entry stays streaming forever and never gets markdown.
// The end of the tool call is the only correct end for this stream; when no matching entry exists, return without inventing one.
func (m *model) finalizeStreamingEntryForTool(toolName string) {
	if toolName == "" {
		return
	}

	// Two kinds of entry need closing: the active slot under that tool name, and entries still marked streaming that match the source name.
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

	// Never drop the tail: flush the last chunks below the throttle threshold first, then mark them final (the other order truncates streamContent).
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

	// The slot must be cleared, otherwise the next chunk of a same-named call hits the old index and appends to the previous entry.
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

// streamSlotBelongsToTool reports whether a key built by streamSlotKey belongs to a tool: the key is either a bare
// source name (design / deepthinking) or "source#slot" (parallel delegation slots); '#' only appears in keys we build.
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

// addTimelineEntry is the only append entry point for m.timelineEntries (there used to be seven ad-hoc appends plus manual timelineCacheKey).
func (m *model) addTimelineEntry(e *TimelineEntry) {
	m.timelineEntries = append(m.timelineEntries, e)
	m.timelineCacheKey = ""
	// While fullscreen is on, any change to the entry set must re-derive the visible tree rows; toggleTimelineFullscreen rebuilds when opening it.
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
	// Help requests go through a queue rather than a popup: a second concurrent user_help_needed used to be dropped and the asking Agent hung.

	// The user's answer to a help/authorization request is published by the TUI itself and echoed back over the message bus: logging it only adds a map[...] line of noise.
	if msg.event.Type == "user_help_response" {
		return m, listenForEvents(m.eventCh)
	}

	// A live steer has been injected into some Agent's context: the instruction text was written into the body at submit time (postSteer),
	// so no log line is written here - only the transient hint is updated; otherwise it falls into formatEventAsEntry's default branch.
	if msg.event.Type == "steer_injected" {
		m.noteSteerInjected(msg.event)
		return m, listenForEvents(m.eventCh)
	}

	// Render an MCP status transition as one human-readable line; otherwise it falls into formatEventAsEntry's default branch.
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

				// ContextTokens is "the input size of the most recent call" and must be overwritten, not accumulated: after compression the next call must reflect it at once.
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
		// All three publishers send usage with ai_response, so no more estimating from content length; invalidate only, no pre-render (that would use a stale termWidth).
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

	// Interrupted by steering mid-generation: the executor dropped that half of the output (it sends ai_stream_discard, not
	// ai_stream_end), so the streaming entry on this slot must be dropped entirely - what remains in the transcript is
	// a body that has already been retracted. When the slot does not exist (the interrupt happened before ai_stream_start,
	// or the slot was cleared) this is a safe no-op.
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
		// Parse and account for the duration first: when llm_call_start was dropped by the bus it cannot be matched to a line, but the call really did take that long.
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
				// Pair by coordinates, not "the last running LLMCall": under parallel delegation A's end would close B's line.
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
		// Help goes into a queue rather than a popup (ask-panel-redesign §4/§9): the panel is part of the footer and the transcript stays visible.
		var startCmd tea.Cmd
		if content, ok := msg.event.Content.(map[string]interface{}); ok {
			// Switch to INSERT when free text is needed: otherwise the key is swallowed by NORMAL mode first (the main input is never blurred).
			if p := m.enqueueAsk(content, msg.event.From); p != nil && p.inputMode {
				startCmd = m.enterInsertMode()
			}
		} else {
			// The old non-map shape must be answerable too: wrap it rather than dropping the request.
			m.enqueueAsk(map[string]interface{}{
				"question": fmt.Sprintf("%v", msg.event.Content),
			}, msg.event.From)
		}
		// Nothing is written into the transcript on arrival: the question text is already in the ask_user_for_help tool card, which is completed once the answer is given.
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
			// The cumulative effect of the three phases is counted once in this shared branch (it does not return); each phase branch only writes the log and timeline.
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
			// Both publishers send []map[string]interface{}; asserting []interface{} only would leave the details empty on a real machine.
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
				// A live event has neither rollout coordinates (the session is not on disk) nor an in-memory cut point (no message index), so it cannot be forked.
				RolloutOrdinal: -1,
			}
			if e.Agent == "" {
				// The event source is the publishing Agent name (the from argument of Publish)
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
		// First close the stream the tool itself published (design / deepthinking only send ai_chunk): all three dispatch paths go through here.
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
							// Every member of a merged group enters the window separately: counting the group once would turn "last 20 calls" into "last 20 groups".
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

	// status_update reports progress during a long-running operation (the payload phase says which:
	// tool_args = the model is generating long tool arguments, delegate_queue = a delegation is waiting for a concurrency slot,
	// delegate_running = the delegation has a slot and the sub-Agent is running). It only updates the existing running
	// entry and writes no log line - a line every 2 seconds washes out the body; an unknown phase is ignored,
	// never falling through to the fallback branch below to append an empty log line.
	if msg.event.Type == llm.StatusUpdateEventType {
		m.applyStatusProgress(msg.event)
		return m, listenForEvents(m.eventCh)
	}

	// The delegation lifecycle (delegate_started / delegate_finished, see llm/delegate_lifecycle.go) only changes the
	// execution state of that delegate_* line in the timeline: no log line - falling into formatEventAsEntry's default
	// branch below prints a map[...] line of noise, and these two events can arrive every second (parallel delegation).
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
			// Merging also requires the same Agent and the same round of delegation: two Coding read_file calls would otherwise merge into one node.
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
	// Task end: the count of steering requests still awaiting a receipt is voided too (that round's loop has exited and no receipt will come).
	m.pendingSteerCount = 0
	// Freeze total at this point (including settling the segment that was running), otherwise the idle state keeps repainting the whole panel every second.
	m.freezeTotal(time.Now())
	m.viewportDirty = true
	// After the task ends (including cancellation/failure) the tick chain may stop, so buffered tail text never gets flushed.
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
			// The old cancel must be called before replacing it (otherwise one context lives forever), and the new one must hang off shutdown.Root().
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

	// The input box is NOT cleared here: clearing belongs to the submit step; while running you can draft the next instruction in it.
	return m, nil
}

// streamSlotKey is the key shared by the three tables (stream buffers, active entries, finished entries): a per-Agent slot alone
// would glue two streams together under parallel delegation (it falls back to the name when the coordinates are empty). This key must NOT be used as a display name.
func streamSlotKey(event *messaging.MessageEvent, agentName string) string {
	if event == nil || event.DelegationID == "" {
		return agentName
	}
	return agentName + "#" + event.DelegationID
}

// formatMCPStatusEvent rebuilds a ServerHealth from the payload; mcp.FormatServerLine does the actual string formatting.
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

// applyStatusProgress applies a status_update to the matching running entry by the payload phase:
//   - phase=tool_args: the Agent's currently running LLMCall entry, writing the cumulative byte count (ProgressBytes);
//   - phase=delegate_queue: the queued delegate_* tool line, marked with ProgressPhase (elapsed time is computed at render time);
//   - phase=delegate_running: the delegate_* tool line that has a concurrency slot and is running, marked with its execution
//     state (ProgressPhase + target Agent + start time).
//
// An unknown phase and a missing match are both ignored silently: a new entry with only progress and no call
// would only mislead the reader (the event arrives before tool_call_start, or that line was dropped by the bus).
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

// applyToolArgsProgress applies status_update(phase=tool_args) to the Agent's currently running
// LLMCall entry.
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
		// Pair by coordinates (Agent) rather than "the last running LLMCall": under parallel delegation the
		// progress would land on someone else's line; when one Agent runs two at once the most recent is used.
		if te.Kind == TimelineKindLLMCall && te.Status == ToolStatusRunning && te.Agent == agent {
			te.ProgressBytes = bytes
			m.timelineCacheKey = ""
			return
		}
	}
}

// applyDelegateQueueProgress applies status_update(phase=delegate_queue) to the queued
// delegate_* tool line. The matching coordinate is the tool name (payload tool; when missing it is rebuilt
// as delegate_<agent>) rather than the Agent field - a delegation line's Agent is the director, and two
// queued delegate_* lines have exactly the same Agent.
func (m *model) applyDelegateQueueProgress(content map[string]interface{}) {
	te := m.findRunningDelegateEntry(delegateToolNameFromContent(content), "")
	if te == nil {
		return
	}
	te.ProgressPhase = llm.DelegateQueueProgressPhase
	m.timelineCacheKey = ""
}

// applyDelegateRunningProgress applies status_update(phase=delegate_running) to the running delegate_*
// tool line: the queued state becomes running and the "running since" anchor is refreshed.
//
// The heartbeat arrives every 30s and only updates this line's progress fields (no new line, no log). The anchor is the
// heartbeat arrival time minus the payload's running_ms: the publisher starts running when it gets a concurrency slot, so
// that is a direct anchor, and every heartbeat corrects the drift of the render-time time.Since back to the real value. The
// matching coordinate is the same as for queued state (the tool name; a delegate_running payload carries no delegation_id, so two same-named calls cannot be told apart).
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

// applyDelegateStarted consumes delegate_started: switches that delegate_* tool line to "delegation running".
// The payload carries delegation_id (= the delegation call id = that tool line's ID), which locates it precisely -
// two same-named delegate_* calls in parallel can only be told apart by ID; the tool name is the fallback when it is missing.
//
// Note that delegation_id is in Content, not in event.DelegationID: the TUI goes through the legacy
// MessageConsumer (the internal toMessageEvent adapter carries no DelegationID field), and in practice the field
// arrives empty - reading it by payload key is the only way to get it.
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

// applyDelegateFinished consumes delegate_finished: clears the "delegation running" progress state so the line does not
// stay at "running ..." forever. The final duration / success is written into Duration / Status by the
// tool_call_result that follows immediately; the entry itself is not cleared here (it is still running until the receipt arrives).
//
// When delegation_id is present only the ID is used: not finding it means that line has finished - do NOT fall back
// to the tool name, which would wipe the progress state of another same-named delegation running in parallel.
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

// delegateToolNameFromContent takes the tool name from a delegation progress / lifecycle payload; when it is
// missing, delegate_<agent> is rebuilt from the agent (the publisher sends both; this is the fallback).
func delegateToolNameFromContent(content map[string]interface{}) string {
	if tool := stringFromEventMap(content, "tool"); tool != "" {
		return tool
	}
	if agent := stringFromEventMap(content, "agent"); agent != "" {
		return "delegate_" + agent
	}
	return ""
}

// findRunningDelegateEntry finds the running delegate_* tool line. When delegationID is non-empty it locates the line
// only by tool line ID (= the delegation call id) and returns nil when it is not found (no fallback to the name, which
// would hit another same-named delegation running in parallel); when it is empty the most recent running line with that name is used.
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

// intFromEventMap reads a numeric field: a number on the bus may be an int (in-process pass-through) or a float64.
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
