package llm

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// 慢 LLM 调用告警：阈值 120s，越过就打一条 slog.Warn（带 duration / completion_tokens /
// model / agent）。判据与日志形状收在本包，子 Agent 与 Director 两条循环各留一行调用 ——
// 这里钉的是那一份实现本身。

// captureSlog 把默认 logger 临时换成写进 buffer 的 TextHandler。
// 本包没有 t.Parallel 用例，串行换全局默认是安全的（t.Cleanup 还原）。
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

// 失败时引擎常常没有响应：nil resp 只是少一行 completion_tokens，duration 与 error 照写
// —— "慢且失败"正是最该被看见的一格。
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

// 阈值常量本身是契约：120s。
func TestSlowLLMCallThresholdValue(t *testing.T) {
	if SlowLLMCallThreshold != 120*time.Second {
		t.Errorf("SlowLLMCallThreshold = %v, want 120s", SlowLLMCallThreshold)
	}
}
