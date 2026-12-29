// 本文件守 Director 侧（planner_delegate.go commitPlannerToolCall）的写入侧预算闸门：
// 超预算时先落盘全文再截断并附 artifact 引用，且产物同时进 messages / memory / rollout /
// tool_call_result 事件（只截 messages 却把原文写进 rollout，回放与现场就分成两份）。
// 子 Agent 侧的同名用例在 internal/agents/tool_budget_test.go。
package director

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"yagent/internal/artifact"
	"yagent/internal/memory"
	"yagent/internal/tokenutil"
)

// plannerBudgetTokens 是这些用例共用的预算：小到逼得出截断，又大得装得下引用行。
const plannerBudgetTokens = 200

// plannerBudgetTestProjectID 是落盘与回读共用的 projectID（生产由门面层注入
// ComputeProjectID(项目路径)；这里固定一份，单测不依赖进程级 projectPathProvider）。
// 只用下划线：artifact 包对 projectID 有字符白名单（与 projectid.Compute 的输出同域，
// 见 internal/artifact/store.go 的 projectIDPattern），连字符会被拒。
const plannerBudgetTestProjectID = "planner_budget_test"

// plannerBudgetBigOutput 造一条明显超预算的工具输出：逐行带行号，尾行的 "line 199:"
// 用来断言整段没进 messages / rollout。
func plannerBudgetBigOutput(lines int) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&b, "line %d: observed output the model would otherwise read in full\n", i)
	}
	return b.String()
}

// plannerArtifactRefRe 取引用行里的 artifact id。
var plannerArtifactRefRe = regexp.MustCompile(`全文见 artifact: (\d{8}-\d{6}-[0-9a-f]{8})`)

// plannerBudgetHarness 装配一条"一步大输出工具 + 一步 agent_exit"的 Planner。
// projectID 固定成 plannerBudgetTestProjectID，让落盘与回读同源。
func plannerBudgetHarness(t *testing.T, budget int, big string) (*Planner, *fakePlannerLLM, *fakePlannerTools) {
	t.Helper()
	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: toolCallResp("call-big", "echo_tool", `{"x":1}`)},
		{resp: toolCallResp("call-exit", "agent_exit", `{"reason":"done"}`)},
	}}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{
		"echo_tool":  big,
		"agent_exit": "exited",
	}}
	p := NewPlanner(PlannerConfig{
		LLM:                 eng,
		Tools:               tools,
		Prompts:             func(_ context.Context, _ PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:            5,
		LLMTimeout:          30 * time.Second,
		ToolResultMaxTokens: budget,
		ProjectID:           plannerBudgetTestProjectID,
	}, tools.state)
	return p, eng, tools
}

// TestPlannerToolOutputBudget Director 侧写入预算闸门的三条判据。
func TestPlannerToolOutputBudget(t *testing.T) {
	big := plannerBudgetBigOutput(200)
	if got := tokenutil.EstimateTokens(big); got <= plannerBudgetTokens*3 {
		t.Fatalf("夹具失效：EstimateTokens(大输出) = %d，要远超预算 %d 才测得出截断", got, plannerBudgetTokens)
	}

	t.Run("超预算先落盘全文再截断并带回引用", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("YAGENT_ARTIFACT_ROOT", root)
		t.Setenv("YAGENT_ARTIFACT_DISABLE", "")
		t.Setenv("HOME", t.TempDir())

		w, err := memory.NewRolloutWriter("director", "task-planner-budget", "planner-test")
		if err != nil {
			t.Fatalf("NewRolloutWriter() error = %v", err)
		}
		rolloutPath := w.FilePath()

		p, eng, _ := plannerBudgetHarness(t, plannerBudgetTokens, big)
		p.cfg.Rollout = w
		mem := memory.NewConversationMemory(50)

		if _, err := p.Run(context.Background(), PlanInput{Input: "BUDGET_TASK", Mem: mem}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}

		// 1) 送模型的 tool 消息是截断版 + 引用行。
		tms := toolMessagesAt(t, eng.requests, 2)
		if len(tms) != 1 {
			t.Fatalf("request #2 tool messages = %d, want 1", len(tms))
		}
		content := tms[0].Content
		if !strings.Contains(content, "工具输出已截断") {
			t.Errorf("落账文本没有截断标记：%q", truncateForPlannerLog(content))
		}
		if strings.Contains(content, "line 199:") {
			t.Error("尾行仍在 messages 里 —— 整段输出没有被截断")
		}
		if got := tokenutil.EstimateTokens(content); got > plannerBudgetTokens*3/2 {
			t.Errorf("截断后 tokens = %d, want ≤ %d（预算 %d）", got, plannerBudgetTokens*3/2, plannerBudgetTokens)
		}
		m := plannerArtifactRefRe.FindStringSubmatch(content)
		if m == nil {
			t.Fatalf("截断文本里没有 artifact 引用：%q", truncateForPlannerLog(content))
		}
		id := m[1]

		// 2) 全文确实落了盘（不是只写了个取不回来的 id）。
		full, err := artifact.DefaultStore().LoadFullText(plannerBudgetTestProjectID, id)
		if err != nil {
			t.Fatalf("按引用取回 artifact 全文失败: %v", err)
		}
		if !strings.Contains(full, "line 199:") {
			t.Error("artifact 里的全文不完整")
		}

		// 3) ConversationMemory 与 messages 同源（同一个截断版）。
		var memTool string
		for _, cm := range mem.GetMessages() {
			if cm.Type == memory.MessageTypeTool && cm.ToolCallID != nil && *cm.ToolCallID == "call-big" {
				memTool = cm.Content
			}
		}
		if memTool != content {
			t.Errorf("ConversationMemory 里的工具消息与 messages 不同源（长度 %d vs %d）", len(memTool), len(content))
		}

		// 4) rollout（journal）也是截断版 —— 回放与现场必须长得一样。
		raw, err := os.ReadFile(rolloutPath)
		if err != nil {
			t.Fatalf("读 rollout 失败: %v", err)
		}
		if strings.Contains(string(raw), "line 199:") {
			t.Error("rollout 里写进了原文 —— 回放会看起来与现场不一样")
		}
		if !strings.Contains(string(raw), "工具输出已截断") {
			t.Error("rollout 里没有截断版的工具消息")
		}
	})

	t.Run("预算为0时整段照抄并跳过闸门", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("YAGENT_ARTIFACT_ROOT", root)
		t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

		p, eng, _ := plannerBudgetHarness(t, 0, big)
		if _, err := p.Run(context.Background(), PlanInput{Input: "BUDGET_OFF_TASK"}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}

		content := toolMessagesAt(t, eng.requests, 2)[0].Content
		if strings.Contains(content, "工具输出已截断") {
			t.Errorf("预算 0 仍被截断：%q", truncateForPlannerLog(content))
		}
		if !strings.Contains(content, "line 199:") {
			t.Error("预算 0 时没有保住整段输出（旧行为被改了）")
		}
		if entries, err := os.ReadDir(root); err == nil && len(entries) > 0 {
			t.Errorf("预算 0 时不该落 artifact，实际写了 %d 项", len(entries))
		}
	})

	t.Run("artifact落盘失败时保留全文", func(t *testing.T) {
		// 让根目录建不出来（父路径是普通文件）→ MkdirAll 失败 → Save 返回 error。
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatalf("写阻断文件: %v", err)
		}
		t.Setenv("YAGENT_ARTIFACT_ROOT", filepath.Join(blocker, "artifacts"))
		t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

		p, eng, _ := plannerBudgetHarness(t, plannerBudgetTokens, big)
		if _, err := p.Run(context.Background(), PlanInput{Input: "BUDGET_SAVE_FAIL_TASK"}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}

		content := toolMessagesAt(t, eng.requests, 2)[0].Content
		if strings.Contains(content, "工具输出已截断") {
			t.Errorf("落盘失败却仍然截断了 —— 截断又没有取回路径等于静默丢信息：%q", truncateForPlannerLog(content))
		}
		if !strings.Contains(content, "line 199:") {
			t.Error("落盘失败时全文没有保住")
		}
	})
}

// plannerResultSpy 只收 tool_call_result 的正文：用来观察事件通道里发出去的是哪一版文本。
type plannerResultSpy struct {
	mu     sync.Mutex
	byTool map[string]string
}

func (s *plannerResultSpy) Publish(event string, payload interface{}, _ string) error {
	if event != "tool_call_result" {
		return nil
	}
	m, ok := payload.(map[string]interface{})
	if !ok {
		return nil
	}
	name, _ := m["tool_name"].(string)
	result, _ := m["result"].(string)
	s.mu.Lock()
	if s.byTool == nil {
		s.byTool = map[string]string{}
	}
	s.byTool[name] = result
	s.mu.Unlock()
	return nil
}

func (s *plannerResultSpy) PublishWithMetadata(event string, payload interface{}, src string, _ map[string]interface{}) error {
	return s.Publish(event, payload, src)
}

// TestPlannerToolOutputBudgetSkipsProtected agent_exit 的结构化载荷不走闸门：
// 截断它会把一次成功的收尾变成"不是 agent_exit 的结果"（下游要 JSON 解析它）。
func TestPlannerToolOutputBudgetSkipsProtected(t *testing.T) {
	t.Setenv("YAGENT_ARTIFACT_ROOT", t.TempDir())
	t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

	// 一个超预算的 agent_exit 回执（模拟门面层把收尾摘要原样返回）。
	bigExit := `{"reason":"` + plannerBudgetBigOutput(200) + `"}`
	p, _, tools := plannerBudgetHarness(t, plannerBudgetTokens, bigExit)
	tools.results["agent_exit"] = bigExit
	spy := &plannerResultSpy{}
	p.cfg.Publisher = spy

	if _, err := p.Run(context.Background(), PlanInput{Input: "PROTECTED_TASK"}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	got := spy.byTool["agent_exit"]
	if got != bigExit {
		t.Errorf("agent_exit 的 tool_call_result 被改动了（长度 %d vs %d）—— 收尾载荷必须原样", len(got), len(bigExit))
	}
}

// truncateForPlannerLog 把长文本裁到可读长度再进错误消息。
func truncateForPlannerLog(s string) string {
	const max = 400
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…（截断）"
}
