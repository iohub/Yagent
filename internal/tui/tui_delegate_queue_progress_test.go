package tui

import (
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/messaging"
)

// 委派槽排队复用 status_update（phase=delegate_queue，见 llm.DelegateQueueStatusPayload）。
// 这里钉三件事：① 它落到那条 running 的 delegate_* 工具行上，不落日志行；② 渲染期文案
// 是「等待委派槽 <耗时>」；③ 匹配不到 running 行时什么都不新建（兜底分支会 append 一条
// 日志，排队心跳每 30 秒一条会把正文冲走）。

func runningDelegateEntry(tool string) *TimelineEntry {
	return &TimelineEntry{
		ID:        "call_" + tool,
		Kind:      TimelineKindTool,
		Timestamp: time.Now(),
		Status:    ToolStatusRunning,
		Name:      tool,
		Agent:     "director",
	}
}

func delegateQueueStatusEvent(agent, tool string, waitedMS int64) *messaging.MessageEvent {
	return buildEvent(llm.StatusUpdateEventType, "director", llm.DelegateQueueStatusPayload(agent, tool, time.Duration(waitedMS)*time.Millisecond))
}

// status_update(phase=delegate_queue) 必须落在匹配的 running 工具行上，且不产生日志行。
func TestDelegateQueueProgress_UpdatesRunningDelegateRow(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.addTimelineEntry(runningDelegateEntry("delegate_coding"))

	before := len(m.logEntries)
	_, cmd := m.Update(taskEventMsg{event: delegateQueueStatusEvent("coding", "delegate_coding", 12300)})
	if cmd == nil {
		t.Error("进度事件处理后必须重新挂上监听器")
	}
	if len(m.logEntries) != before {
		t.Errorf("排队心跳落了日志行：%d → %d（每 30 秒一条会把正文冲走）", before, len(m.logEntries))
	}
	if got := m.timelineEntries[0].ProgressPhase; got != llm.DelegateQueueProgressPhase {
		t.Errorf("ProgressPhase = %q, want %q", got, llm.DelegateQueueProgressPhase)
	}
	if m.timelineCacheKey != "" {
		t.Error("timelineCacheKey 没清空：时间线面板会继续吃旧缓存")
	}
}

// 匹配坐标是工具名：另一条 delegate_* 的行不该被写脏（并行排队时两条的 Agent 都是 director）。
func TestDelegateQueueProgress_MatchesByToolName(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.addTimelineEntry(runningDelegateEntry("delegate_repo"))
	m.addTimelineEntry(runningDelegateEntry("delegate_coding"))

	m.Update(taskEventMsg{event: delegateQueueStatusEvent("coding", "delegate_coding", 1000)})

	if got := m.timelineEntries[0].ProgressPhase; got != "" {
		t.Errorf("delegate_repo 那一行被写了 ProgressPhase = %q", got)
	}
	if got := m.timelineEntries[1].ProgressPhase; got != llm.DelegateQueueProgressPhase {
		t.Errorf("delegate_coding 那一行 ProgressPhase = %q, want %q", got, llm.DelegateQueueProgressPhase)
	}
}

// payload 没带 tool 时按 agent 拼回 delegate_<agent>（发布侧总是两个都带，这条是兜底）。
func TestDelegateQueueProgress_FallsBackToAgentName(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.addTimelineEntry(runningDelegateEntry("delegate_coding"))

	ev := buildEvent(llm.StatusUpdateEventType, "director", map[string]interface{}{
		"phase":     llm.DelegateQueueProgressPhase,
		"waited_ms": int64(2000),
		"agent":     "coding",
	})
	m.Update(taskEventMsg{event: ev})

	if got := m.timelineEntries[0].ProgressPhase; got != llm.DelegateQueueProgressPhase {
		t.Errorf("ProgressPhase = %q, want %q", got, llm.DelegateQueueProgressPhase)
	}
}

// 没有 running 的 delegate_* 行（事件先到 / 那一行被丢了 / 已经结束了）就静默忽略。
func TestDelegateQueueProgress_WithoutRunningEntryCreatesNothing(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	done := runningDelegateEntry("delegate_coding")
	done.Status = ToolStatusSuccess
	m.addTimelineEntry(done)

	beforeTimeline := len(m.timelineEntries)
	beforeLogs := len(m.logEntries)
	m.Update(taskEventMsg{event: delegateQueueStatusEvent("coding", "delegate_coding", 5000)})

	if len(m.timelineEntries) != beforeTimeline {
		t.Errorf("无匹配条目时新建了 timeline 条目：%d → %d", beforeTimeline, len(m.timelineEntries))
	}
	if len(m.logEntries) != beforeLogs {
		t.Errorf("无匹配条目时落了日志行：%d → %d", beforeLogs, len(m.logEntries))
	}
	if got := m.timelineEntries[0].ProgressPhase; got != "" {
		t.Errorf("已完成的行被写上了 ProgressPhase = %q", got)
	}
}

// 渲染期文案：running 的委派行带 ProgressPhase 时显示「等待委派槽 <耗时>」。
func TestDelegateQueueProgress_RendersInTimelineRow(t *testing.T) {
	entry := runningDelegateEntry("delegate_coding")
	entry.ProgressPhase = llm.DelegateQueueProgressPhase
	entry.Timestamp = time.Now().Add(-3 * time.Second)

	for name, row := range map[string]string{
		"renderTimelineRow":           renderTimelineRow(entry, 120, false, nil),
		"renderTimelineRowWithCursor": renderTimelineRowWithCursor(entry, 120, nil, false),
	} {
		plain := stripANSI(row)
		if !strings.Contains(plain, "等待委派槽") {
			t.Errorf("%s: 行里没有排队文案：%q", name, plain)
		}
	}

	// 非 running（排到了 / 超时失败）不再显示：那句话的语义是"正在等"。
	done := runningDelegateEntry("delegate_coding")
	done.ProgressPhase = llm.DelegateQueueProgressPhase
	done.Status = ToolStatusSuccess
	if plain := stripANSI(renderTimelineRow(done, 120, false, nil)); strings.Contains(plain, "等待委派槽") {
		t.Errorf("已完成的条目还在显示排队文案：%q", plain)
	}
}

// formatTimelineProgress 两种 phase 互不串味：只带 ProgressPhase 的行不出「生成参数」，
// 只带 ProgressBytes 的行不出「等待委派槽」。
func TestFormatTimelineProgress_PhaseSelection(t *testing.T) {
	queue := runningDelegateEntry("delegate_coding")
	queue.ProgressPhase = llm.DelegateQueueProgressPhase
	if got := formatTimelineProgress(queue); !strings.HasPrefix(got, "等待委派槽") {
		t.Errorf("delegate_queue 行 = %q, want 前缀「等待委派槽」", got)
	}

	gen := runningLLMCallEntry("Coding-Agent")
	gen.ProgressBytes = 131072
	if got := formatTimelineProgress(gen); !strings.HasPrefix(got, "生成参数 128KB") {
		t.Errorf("tool_args 行 = %q, want 前缀「生成参数 128KB」", got)
	}

	if got := formatTimelineProgress(runningLLMCallEntry("Coding-Agent")); got != "" {
		t.Errorf("没有进度的行 = %q, want 空串", got)
	}
}
