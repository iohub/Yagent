package tui

import (
	"strings"
	"testing"
	"time"

	"yagent/internal/protocol"
	"yagent/internal/tui/components"

	tea "charm.land/bubbletea/v2"
)

const zzTail = "【结尾】"

func zzFeedChunk(t *testing.T, m *model, agent, text string) *model {
	t.Helper()
	return feedEvent(m, buildEvent("ai_chunk", agent, text))
}

func zzStreamedText(m *model) string {
	var sb strings.Builder
	for i := range m.logEntries {
		if m.logEntries[i].from == "director" {
			sb.WriteString(m.logEntries[i].content)
			sb.WriteString(m.logEntries[i].streamContent)
		}
	}
	return sb.String()
}

func zzPushDialog(t *testing.T, m *model) {
	t.Helper()
	d := components.NewTaskCompleteDialog(true, "waiting", components.LanguageEn)
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
}

func TestLiveRender_ChunksDeliveredWhileDialogOpenStillLand(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
	m = zzFeedChunk(t, m, "director", "开头内容")

	zzPushDialog(t, m)
	m = zzFeedChunk(t, m, "director", zzTail)
	m = feedEvent(m, buildEvent("ai_stream_end", "director", nil))
	m = feedEvent(m, buildEvent("ai_response", "director", "开头内容"+zzTail))

	if got := zzStreamedText(m); !strings.Contains(got, zzTail) {
		t.Errorf("tail dropped while a dialog was open, transcript holds %q", got)
	}
}

func TestLiveRender_EventsConsumedInTimelineFullscreen(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
	m = zzFeedChunk(t, m, "director", "开头内容")

	m.timelineFullscreenMode = true
	m = zzFeedChunk(t, m, "director", zzTail)
	m = feedEvent(m, buildEvent("ai_stream_end", "director", nil))
	m = feedEvent(m, buildEvent("ai_response", "director", "开头内容"+zzTail))
	m.timelineFullscreenMode = false

	view := stripANSI(m.View().Content)
	if !strings.Contains(view, zzTail) {
		t.Errorf("message streamed during timeline fullscreen never reached the main view:\n%s", view)
	}
}

func TestLiveRender_EventsConsumedInHistoryMode(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.historyMode = true
	m = feedEvent(m, buildEvent("ai_response", "director", "历史模式期间到达的回复"+zzTail))
	m.historyMode = false

	if got := zzStreamedText(m); !strings.Contains(got, zzTail) {
		t.Errorf("ai_response consumed while history mode was open was dropped: %q", got)
	}
}

func TestLiveRender_ListenerStaysArmedInOverlayModes(t *testing.T) {
	for name, setup := range map[string]func(*model){
		"timeline":  func(mm *model) { mm.timelineFullscreenMode = true },
		"thinklink": func(mm *model) { mm.thinklinkMode = true },
		"history":   func(mm *model) { mm.historyMode = true },
		"resume":    func(mm *model) { mm.resumeMode = true },
		"askReader": func(mm *model) {
			p := feedHelpAsk(mm, "问题", strings.Repeat("长到必须折叠的上下文。", 20), []string{"甲"}, protocol.InteractionSelect)
			p.allowCustom = false
			mm.openAskReader()
		},
	} {
		m := chromeTestModel(t, 120, 40)
		m.taskRunning = true
		setup(m)

		before := len(m.logEntries)
		_, cmd := m.Update(taskEventMsg{
			event: buildEvent("ai_response", "director", "覆盖层期间到达的回复"+zzTail),
		})
		if cmd == nil {
			t.Errorf("%s mode: consumed an event without re-arming the listener", name)
		}
		if len(m.logEntries) != before+1 {
			t.Errorf("%s mode: event swallowed by the overlay, logEntries stayed at %d", name, before)
		}

		_, sizeCmd := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
		if sizeCmd != nil {
			t.Errorf("%s mode: a non-event message scheduled an extra listener", name)
		}
	}
}

func TestLiveRender_StreamBufferTailFlushesOnTick(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
	m = zzFeedChunk(t, m, "director", zzTail)

	if got := zzStreamedText(m); strings.Contains(got, zzTail) {
		t.Fatalf("single chunk should still be buffered, got %q", got)
	}

	buf := m.aiChunkBuffers["director"]
	if buf == nil {
		t.Fatal("expected a pending chunk buffer for director")
	}
	buf.lastFlush = time.Now().Add(-aiChunkFlushInterval - time.Second)

	newModel, _ := m.Update(tickMsg{})
	m = newModel.(*model)
	if got := zzStreamedText(m); !strings.Contains(got, zzTail) {
		t.Errorf("buffered tail was not flushed by the tick: %q", got)
	}
}

func TestLiveRender_SelfPublishedAnswerStaysOutOfTranscript(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true

	_, cmd := m.Update(taskEventMsg{
		event: buildEvent("user_help_response", "director", map[string]interface{}{
			"request_id": "r1",
			"answer":     "yes",
		}),
	})
	if len(m.logEntries) != 0 {
		t.Errorf("echo of our own publish reached the transcript: %d entries", len(m.logEntries))
	}
	if cmd == nil {
		t.Error("skipping the echo must still re-arm the listener")
	}
}

func TestLiveRender_StreamBufferTailFlushesOnTaskComplete(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
	m = zzFeedChunk(t, m, "director", zzTail)

	newModel, _ := m.Update(taskCompleteMsg{taskID: "t1", result: "done"})
	m = newModel.(*model)
	if got := zzStreamedText(m); !strings.Contains(got, zzTail) {
		t.Errorf("buffered tail lost at task completion: %q", got)
	}
}
