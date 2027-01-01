package agents

import (
	"fmt"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
)

//

type (
	scriptStep          = scripted.Step
	scriptedCall        = scripted.Call
	agentScriptedEngine = scripted.Engine
)

func newScripted(steps map[string][]scriptStep) *agentScriptedEngine {
	return scripted.New(steps)
}

func textResponse(content string) *llm.Response { return scripted.TextResponse(content) }

func fixed(resp *llm.Response) scriptStep { return scripted.Fixed(resp) }

func toolCallStep(tool string, args map[string]interface{}) scriptStep {
	return scripted.ToolCall(tool, args)
}

func messagesText(msgs []llm.Message) string { return scripted.MessagesText(msgs) }

func truncateForFailure(s string) string { return scripted.TruncateForFailure(s) }

func lastCallFor(t *testing.T, e *agentScriptedEngine, agent string) scriptedCall {
	t.Helper()
	calls := e.CallsFor(agent)
	if len(calls) == 0 {
		t.Fatalf("没有任何一次调用属于 %q（识别到的 Agent：%s）", agent, seenAgents(e))
	}
	return calls[len(calls)-1]
}

func callTextContaining(t *testing.T, e *agentScriptedEngine, needle string) string {
	t.Helper()
	for _, c := range e.Calls() {
		text := messagesText(c.Messages)
		if strings.Contains(text, needle) {
			return text
		}
	}
	var b strings.Builder
	for i, c := range e.Calls() {
		fmt.Fprintf(&b, "--- 第 %d 次调用（识别为 %s）---\n%s\n",
			i+1, c.Agent, truncateForFailure(messagesText(c.Messages)))
	}
	t.Fatalf("没有一次调用包含 %q，实际调用如下：\n%s", needle, b.String())
	return ""
}

func seenAgents(e *agentScriptedEngine) string {
	return strings.Join(e.SeenAgents(), ",")
}
