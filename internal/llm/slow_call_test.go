package llm

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestWarnSlowLLMCall_BelowThresholdIsSilent(t *testing.T) {
	buf := captureSlog(t)
	WarnSlowLLMCall("Coding-Agent", "claude-x",
		SlowLLMCallThreshold-time.Millisecond,
		&Response{Usage: &TokenUsage{CompletionTokens: 10}}, nil)
	if strings.Contains(buf.String(), "slow LLM call") {
		t.Errorf("没到阈值就告警了：%q", buf.String())
	}
}

func TestWarnSlowLLMCall_LogsDurationTokensModelAgent(t *testing.T) {
	buf := captureSlog(t)
	WarnSlowLLMCall("Coding-Agent", "claude-x",
		SlowLLMCallThreshold+time.Second,
		&Response{Usage: &TokenUsage{CompletionTokens: 4242, PromptTokens: 100}}, nil)

	out := buf.String()
	for _, want := range []string{
		"level=WARN",
		"slow LLM call",
		"agent=Coding-Agent",
		"model=claude-x",
		"completion_tokens=4242",
		"duration_seconds=",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("告警缺 %q：%q", want, out)
		}
	}
}

func TestWarnSlowLLMCall_NilResponseStillLogsError(t *testing.T) {
	buf := captureSlog(t)
	WarnSlowLLMCall("director", "claude-x", SlowLLMCallThreshold,
		nil, errors.New("context deadline exceeded"))

	out := buf.String()
	if !strings.Contains(out, "slow LLM call") {
		t.Fatalf("慢调用（失败）没告警：%q", out)
	}
	if strings.Contains(out, "completion_tokens") {
		t.Errorf("没有 usage 却写了 completion_tokens：%q", out)
	}
	if !strings.Contains(out, "error=") {
		t.Errorf("失败原因没进告警：%q", out)
	}
}

func TestSlowLLMCallThresholdValue(t *testing.T) {
	if SlowLLMCallThreshold != 120*time.Second {
		t.Errorf("SlowLLMCallThreshold = %v, want 120s", SlowLLMCallThreshold)
	}
}
