package agents

//
//

import (
	"context"
	"strings"
	"testing"
	"time"

	"yagent/internal/agents/director"
	"yagent/internal/blueprint"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

const exitPayloadEnv = "YAGENT_MAX_EXIT_PAYLOAD_BYTES"

func unsetExitPayloadEnv(t *testing.T) {
	t.Helper()
	t.Setenv(exitPayloadEnv, "")
}

func TestNormalizeMaxExitPayloadBytes(t *testing.T) {
	cases := []struct {
		name string
		env  string
		in   int
		want int
	}{
		{"没配（0）→ 默认 32 KiB", "", 0, DefaultMaxExitPayloadBytes},
		{"负数 → 默认（配置侧钳制后的形态）", "", -1, DefaultMaxExitPayloadBytes},
		{"显式值原样保留", "", 1024, 1024},
		{"环境变量为正整数时覆盖配置值", "4096", 1024, 4096},
		{"环境变量也覆盖没配的默认", "4096", 0, 4096},
		{"环境变量为 0 不算覆盖（这里没有关掉的语义）", "0", 1024, 1024},
		{"环境变量为垃圾值回落配置值", "abc", 2048, 2048},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(exitPayloadEnv, tc.env)
			if got := NormalizeMaxExitPayloadBytes(tc.in); got != tc.want {
				t.Errorf("NormalizeMaxExitPayloadBytes(%d) (env=%q) = %d, want %d",
					tc.in, tc.env, got, tc.want)
			}
		})
	}
}

func TestCheckExitPayloadBoundaries(t *testing.T) {
	unsetExitPayloadEnv(t)

	if err := CheckExitPayload("read_file", strings.Repeat("x", 100), 10); err != nil {
		t.Errorf("非 agent_exit 工具被拦了: %v", err)
	}
	if err := CheckExitPayload(toolspec.ExitToolName, strings.Repeat("x", 100), 0); err != nil {
		t.Errorf("limit=0 时不该检查: %v", err)
	}
	if err := CheckExitPayload(toolspec.ExitToolName, strings.Repeat("x", 100), 100); err != nil {
		t.Errorf("恰好等于上限被拦了: %v", err)
	}

	err := CheckExitPayload(toolspec.ExitToolName, strings.Repeat("x", 101), 100)
	if err == nil {
		t.Fatal("超限 1 字节却没报错")
	}
	msg := err.Error()
	for _, want := range []string{
		"agent_exit payload too large",
		"101 bytes > 100 bytes",
		"final assistant message body",
		"short reason",
		"12 facts",
		"8 blueprint items",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("错误文案缺 %q：%s", want, msg)
		}
	}
}

func TestExitPayloadCheckersAgree(t *testing.T) {
	if director.DefaultMaxExitPayloadBytes != DefaultMaxExitPayloadBytes {
		t.Errorf("默认上限分叉了: director=%d agents=%d",
			director.DefaultMaxExitPayloadBytes, DefaultMaxExitPayloadBytes)
	}
	arms := []struct {
		name string
		tool string
		args string
		lim  int
	}{
		{"恰好等于上限", toolspec.ExitToolName, strings.Repeat("x", 10), 10},
		{"超限 1 字节", toolspec.ExitToolName, strings.Repeat("x", 11), 10},
		{"多字节内容超限（按字节不按 rune）", toolspec.ExitToolName, strings.Repeat("中", 4), 10},
		{"别的工具超限", "read_file", strings.Repeat("x", 11), 10},
		{"limit=0 不检查", toolspec.ExitToolName, strings.Repeat("x", 11), 0},
		{"空参数", toolspec.ExitToolName, "", 10},
	}
	for _, a := range arms {
		mine := CheckExitPayload(a.tool, a.args, a.lim)
		theirs := director.CheckExitPayload(a.tool, a.args, a.lim)
		if (mine == nil) != (theirs == nil) {
			t.Errorf("%s: 一侧放行一侧拦下 (agents=%v director=%v)", a.name, mine, theirs)
			continue
		}
		if mine != nil && mine.Error() != theirs.Error() {
			t.Errorf("%s: 错误文案分叉了\nagents:   %q\ndirector: %q", a.name, mine.Error(), theirs.Error())
		}
	}
}

func TestAgentExitSchemaMaxLengths(t *testing.T) {
	s, ok := toolspec.GetSchema("agent_exit")
	if !ok {
		t.Fatal("agent_exit 没有 schema 声明")
	}
	props, _ := s.Parameters["properties"].(map[string]interface{})
	handoff, _ := props["handoff"].(map[string]interface{})
	handoffProps, _ := handoff["properties"].(map[string]interface{})
	facts, _ := handoffProps["facts"].(map[string]interface{})
	factItem, _ := facts["items"].(map[string]interface{})
	factProps, _ := factItem["properties"].(map[string]interface{})
	bp, _ := props["blueprint"].(map[string]interface{})
	bpItem, _ := bp["items"].(map[string]interface{})
	bpProps, _ := bpItem["properties"].(map[string]interface{})

	checks := []struct {
		name string
		node map[string]interface{}
		key  string
		want int
	}{
		{"reason", props, "reason", 500},
		{"handoff.conclusion", handoffProps, "conclusion", 200},
		{"handoff.facts[].claim", factProps, "claim", 160},
		{"handoff.facts[].where", factProps, "where", 120},
		{"blueprint[].claim", bpProps, "claim", blueprint.MaxClaimRunes},
		{"blueprint[].where", bpProps, "where", blueprint.MaxWhereRunes},
	}
	for _, c := range checks {
		field, ok := c.node[c.key].(map[string]interface{})
		if !ok {
			t.Errorf("%s 没声明", c.name)
			continue
		}
		if got := field["maxLength"]; got != float64(c.want) {
			t.Errorf("%s 的 maxLength = %v, want %d", c.name, got, c.want)
		}
	}

	if !strings.Contains(s.Description, "final assistant message") {
		t.Errorf("agent_exit 的顶层 description 没写正文归属：%q", s.Description)
	}
}

func TestExecutor_AgentExitPayloadTooLarge_NotExecuted(t *testing.T) {
	unsetExitPayloadEnv(t)

	w, err := memory.NewRolloutWriter("payload-exit-agent", "task-payload-exit", "exit-payload-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	ctx := memory.WithRolloutWriter(context.Background(), w)

	calls := 0
	exitTool := tools.NewAdapter(toolspec.ExitToolName, "finish the run",
		func(_ context.Context, params map[string]interface{}) (interface{}, error) {
			calls++
			return map[string]interface{}{"finished": true, "reason": params["reason"]}, nil
		})

	const limit = 128
	bigArgs := `{"reason":"` + strings.Repeat("x", 4*limit) + `"}`
	if len(bigArgs) <= limit {
		t.Fatalf("夹具没超限：len=%d limit=%d", len(bigArgs), limit)
	}

	script := &mockLLM{responses: []*llm.Response{
		newToolResponse(agentExitCall("c1", bigArgs)),
		newToolResponse(agentExitCall("c2", `{"reason":"done"}`)),
	}}

	res, runErr := RunAgentLoop(ctx, ExecutorConfig{
		SystemPrompt:        "sp",
		UserInput:           "ui",
		Surface:             tools.NewSurfaceFromAdapters("payload-exit-agent", exitTool),
		LLM:                 script,
		MaxSteps:            4,
		StopOnFinish:        true,
		AgentName:           "payload-exit-agent",
		MaxExitPayloadBytes: limit,
	})
	if runErr != nil {
		t.Fatalf("RunAgentLoop: %v", runErr)
	}
	if calls != 1 {
		t.Errorf("agent_exit 工具被执行了 %d 次, want 1（超限那次不许调用工具）", calls)
	}
	if script.callCount != 2 {
		t.Errorf("LLM called %d times, want 2（超限的 agent_exit 不许认领收尾，模型要能重试）", script.callCount)
	}
	var sawPayloadErr bool
	for _, c := range historyToolContents(res.History) {
		if strings.Contains(c, "agent_exit payload too large") {
			sawPayloadErr = true
		}
	}
	if !sawPayloadErr {
		t.Errorf("history = %v, want a tool result carrying the payload error", historyToolContents(res.History))
	}
	if !strings.Contains(res.Text, `"finished":true`) || !strings.Contains(res.Text, "done") {
		t.Errorf("Text = %q, want 合法收尾的 payload（重试成功的那一次）", res.Text)
	}
	if info := readStopKind(t, w); info.StopReason != StopKindAgentExit {
		t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindAgentExit)
	}
}

func TestDirector_AgentExitPayloadTooLarge_NotExecuted(t *testing.T) {
	unsetExitPayloadEnv(t)

	w, err := memory.NewRolloutWriter("director", "director-exit-payload", "exit-payload-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}

	const limit = 128
	bigArgs := `{"reason":"` + strings.Repeat("x", 4*limit) + `"}`
	wantErr := CheckExitPayload(toolspec.ExitToolName, bigArgs, limit)
	if wantErr == nil {
		t.Fatalf("夹具没超限：len=%d limit=%d", len(bigArgs), limit)
	}

	calls := 0
	exitTool := tools.NewAdapter(toolspec.ExitToolName, "exit fixture",
		func(_ context.Context, params map[string]interface{}) (interface{}, error) {
			calls++
			return map[string]interface{}{"finished": true, "reason": params["reason"]}, nil
		})
	agent := &DirectorAgent{
		surface:                  tools.NewSurfaceFromAdapters("test-agent", exitTool),
		maxParallelReadOnlyTools: NormalizeMaxParallelReadOnlyTools(1),
	}
	state := &director.RunState{MaxSteps: 4}
	engine := &plannerExitEngine{script: []*llm.Response{
		directorExitCall("call_big", bigArgs),
		directorExitCall("call_ok", `{"reason":"done"}`),
	}}

	cfg := director.PlannerConfig{
		LLM:                      engine,
		Rollout:                  w,
		Tools:                    newDirectorToolRunner(agent, state),
		Prompts:                  func(context.Context, director.PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:                 4,
		LLMTimeout:               30 * time.Second,
		ToolTimeout:              30 * time.Second,
		MaxParallelReadOnlyTools: agent.maxParallelReadOnlyTools,
		IsParallelizableTool:     agent.isToolParallelizable,
		MaxExitPayloadBytes:      limit,
	}

	mem := memory.NewConversationMemory(128)
	mem.AddHumanMessage("task input")
	res, runErr := director.NewPlanner(cfg, state).Run(context.Background(),
		director.PlanInput{Input: "task input", Mem: mem})
	if runErr != nil {
		t.Fatalf("Planner.Run: %v", runErr)
	}
	if calls != 1 {
		t.Errorf("agent_exit 工具被执行了 %d 次, want 1（超限那次不许调用工具）", calls)
	}
	if engine.calls != 2 {
		t.Errorf("Director 调了 %d 次 LLM, want 2（超限的收尾不许终止循环）", engine.calls)
	}
	if res.StopReason != memory.StopKindAgentExit {
		t.Errorf("StopReason = %q, want %q", res.StopReason, memory.StopKindAgentExit)
	}

	want := "Error: " + wantErr.Error()
	var gotTool string
	for _, m := range mem.GetMessagesByType(memory.MessageTypeTool) {
		if strings.Contains(m.Content, "agent_exit payload too large") {
			gotTool = m.Content
		}
	}
	if gotTool != want {
		t.Errorf("Director 侧的回执与 agents 侧不一致\n got: %q\nwant: %q", gotTool, want)
	}
}

func directorExitCall(id, args string) *llm.Response {
	return &llm.Response{Choices: []llm.Choice{{ToolCalls: []llm.ToolCall{{
		ID:       id,
		Type:     "function",
		Function: llm.FunctionCall{Name: toolspec.ExitToolName, Arguments: args},
	}}}}}
}
