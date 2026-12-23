package tui

import (
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/messaging"
)

// 「模型正在生成长工具参数」的进度上报复用 status_update（phase=tool_args）。
// 这里钉三件事：① 它落到该 Agent 当前 running 的 LLMCall 条目上；② 渲染期文案
// 含「生成参数」与 KB 数字；③ 匹配不到条目或 phase 不对时什么都不新建 —— 那条
// 兜底分支会给每个事件 append 一条日志，每 2 秒一条的噪音会把正文冲走。

func runningLLMCallEntry(agent string) *TimelineEntry {
	return &TimelineEntry{
		ID:        "llm_" + agent + "_1",
		Kind:      TimelineKindLLMCall,
		Timestamp: time.Now(),
		Status:    ToolStatusRunning,
		Name:      "llm_call",
		Agent:     agent,
	}
}

func toolArgsStatusEvent(agent string, bytes int, phase string) *messaging.MessageEvent {
	return buildEvent(llm.ToolArgsProgressEventType, agent, map[string]interface{}{
		"phase":      phase,
		"bytes":      bytes,
		"elapsed_ms": int64(3000),
		"agent":      agent,
	})
}

// status_update(phase=tool_args) 必须落在匹配的 running 条目上，且不产生日志行。
func TestToolArgsProgress_UpdatesRunningLLMCallEntry(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.addTimelineEntry(runningLLMCallEntry("Coding-Agent"))

	before := len(m.logEntries)
	_, cmd := m.Update(taskEventMsg{event: toolArgsStatusEvent("Coding-Agent", 131072, llm.ToolArgsProgressPhase)})
	if cmd == nil {
		t.Error("进度事件处理后必须重新挂上监听器")
	}
	if len(m.logEntries) != before {
		t.Errorf("进度事件落了日志行：%d → %d（每 2 秒一条会把正文冲走）", before, len(m.logEntries))
	}
	if got := m.timelineEntries[0].ProgressBytes; got != 131072 {
		t.Errorf("ProgressBytes = %d, want 131072", got)
	}
	if m.timelineCacheKey != "" {
		t.Error("timelineCacheKey 没清空：时间线面板会继续吃旧缓存")
	}
}

// 匹配坐标是 Agent：事件不能写到别的 Agent 那一行上。
func TestToolArgsProgress_MatchesByAgent(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.addTimelineEntry(runningLLMCallEntry("Repo-Agent"))
	m.addTimelineEntry(runningLLMCallEntry("Coding-Agent"))

	m.Update(taskEventMsg{event: toolArgsStatusEvent("Coding-Agent", 4096, llm.ToolArgsProgressPhase)})

	if got := m.timelineEntries[0].ProgressBytes; got != 0 {
		t.Errorf("Repo-Agent 那一行被写了 %d 字节", got)
	}
	if got := m.timelineEntries[1].ProgressBytes; got != 4096 {
		t.Errorf("Coding-Agent 那一行 ProgressBytes = %d, want 4096", got)
	}
}

// 没有匹配条目（事件先于 llm_call_start 到 / 那一行被丢了）就静默忽略：不新建条目。
func TestToolArgsProgress_WithoutRunningEntryCreatesNothing(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true

	beforeTimeline := len(m.timelineEntries)
	beforeLogs := len(m.logEntries)
	m.Update(taskEventMsg{event: toolArgsStatusEvent("Coding-Agent", 8192, llm.ToolArgsProgressPhase)})

	if len(m.timelineEntries) != beforeTimeline {
		t.Errorf("无匹配条目时新建了 timeline 条目：%d → %d", beforeTimeline, len(m.timelineEntries))
	}
	if len(m.logEntries) != beforeLogs {
		t.Errorf("无匹配条目时落了日志行：%d → %d", beforeLogs, len(m.logEntries))
	}
}

// 认不出的 phase 一律忽略（status_update 是通用类型，别处也可能会发）。
func TestToolArgsProgress_IgnoresOtherPhases(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.addTimelineEntry(runningLLMCallEntry("Coding-Agent"))

	beforeLogs := len(m.logEntries)
	m.Update(taskEventMsg{event: toolArgsStatusEvent("Coding-Agent", 8192, "something_else")})

	if got := m.timelineEntries[0].ProgressBytes; got != 0 {
		t.Errorf("别的 phase 写进了 ProgressBytes = %d", got)
	}
	if len(m.logEntries) != beforeLogs {
		t.Errorf("别的 phase 落了日志行：%d → %d", beforeLogs, len(m.logEntries))
	}
}

// 渲染期文案：running 条目带字节计数时显示「生成参数 128KB · <耗时>」。
func TestToolArgsProgress_RendersInTimelineRow(t *testing.T) {
	entry := runningLLMCallEntry("Coding-Agent")
	entry.ProgressBytes = 131072 // 128KB

	for name, row := range map[string]string{
		"renderTimelineRow":           renderTimelineRow(entry, 120, false, nil),
		"renderTimelineRowWithCursor": renderTimelineRowWithCursor(entry, 120, nil, false),
	} {
		plain := stripANSI(row)
		if !strings.Contains(plain, "生成参数 128KB") {
			t.Errorf("%s: 行里没有进度文案：%q", name, plain)
		}
	}

	// 非 running（已完成）条目不再显示进度：那句话的语义是"正在生成"。
	done := runningLLMCallEntry("Coding-Agent")
	done.ProgressBytes = 131072
	done.Status = ToolStatusSuccess
	if plain := stripANSI(renderTimelineRow(done, 120, false, nil)); strings.Contains(plain, "生成参数") {
		t.Errorf("已完成的条目还在显示进度：%q", plain)
	}
}

// 字节数分档：B / KB / MB 各一档，别把 128KB 打成 131072B。
func TestFormatByteSize(t *testing.T) {
	cases := []struct {
		in   int
		want string
	}{
		{512, "512B"},
		{1024, "1KB"},
		{131072, "128KB"},
		{1024 * 1024 * 3 / 2, "1.5MB"},
	}
	for _, c := range cases {
		if got := formatByteSize(c.in); got != c.want {
			t.Errorf("formatByteSize(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

// 状态栏在 taskRunning 时带一格「任务已跑多久」：它是"卡住了吗"在运行期唯一的答案。
// 空闲态不显示这一格（信息量为零且占宽度）。
func TestStatusBar_ElapsedSegment(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.latency.taskStart = time.Now().Add(-65 * time.Second)

	want := formatTimelineDuration(m.latency.elapsed(time.Now()))
	found := false
	for _, s := range m.airlineRightSegments() {
		if s.text == want {
			found = true
		}
	}
	if !found {
		t.Errorf("taskRunning 时右段里没有已跑时长（want %q）", want)
	}

	m.taskRunning = false
	for _, s := range m.airlineRightSegments() {
		if s.text == want {
			t.Errorf("非运行态还在显示 elapsed：%q", s.text)
		}
	}
}

// 秒级刷新：状态栏缓存只在 animChanged || !statusBarValid 时重建，动画帧没变的那一拍
// 必须由"整秒数变了"来作废，否则那一格会一直停在上一秒。
func TestStatusBar_ElapsedSecondsInvalidateCache(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.latency.taskStart = time.Now().Add(-3 * time.Second)
	m.statusBarValid = true
	m.cachedStatusBar = "stale"

	m.handleTickMsg(tickMsg{})

	want := formatTimelineDuration(m.latency.elapsed(time.Now()))
	if !strings.Contains(stripANSI(m.cachedStatusBar), want) {
		t.Errorf("tick 之后状态栏缓存没带上 elapsed（want 含 %q）：%q", want, stripANSI(m.cachedStatusBar))
	}
}
