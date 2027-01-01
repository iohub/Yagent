package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"yagent/internal/agents/director"
	"yagent/internal/agents/toolresult"
	"yagent/internal/artifact"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/tokenutil"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

const toolBudgetTestTokens = 200

func toolBudgetBigOutput(lines int) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&b, "line %d: observed output the model would otherwise read in full\n", i)
	}
	return b.String()
}

func requireArtifactID(t *testing.T, text string) string {
	t.Helper()
	if !strings.Contains(text, "全文见 artifact: ") {
		t.Fatalf("截断文本里没有 artifact 引用行：%q", truncateForFailure(text))
	}
	return mustArtifactID(t, text)
}

func truncateForLog(s string) string { return truncateForFailure(s) }

var readArtifactContinuedRe = regexp.MustCompile(`\[continue with start_line=(\d+) start_col=(\d+)\]`)

var readArtifactMoreRe = regexp.MustCompile(`\[more: \d+ lines left; continue with start_line=(\d+)\]`)

func readArtifactNextParams(id, page string) map[string]interface{} {
	if m := readArtifactContinuedRe.FindStringSubmatch(page); m != nil {
		line, _ := strconv.Atoi(m[1])
		col, _ := strconv.Atoi(m[2])
		return map[string]interface{}{
			"id":         id,
			"start_line": float64(line),
			"start_col":  float64(col),
		}
	}
	if m := readArtifactMoreRe.FindStringSubmatch(page); m != nil {
		line, _ := strconv.Atoi(m[1])
		return map[string]interface{}{
			"id":         id,
			"start_line": float64(line),
		}
	}
	return nil
}

func readArtifactAll(t *testing.T, id string) string {
	t.Helper()
	var b strings.Builder
	params := map[string]interface{}{"id": id}
	for page := 0; ; page++ {
		if page > 200 {
			t.Fatalf("read_artifact 翻了 200 页还没读完 —— 续读提示在打转：%s", truncateForLog(b.String()))
		}
		out := callReadArtifact(t, params)
		b.WriteString(out)
		if params = readArtifactNextParams(id, out); params == nil {
			return b.String()
		}
	}
}

func toolMessageContent(t *testing.T, history []llm.Message, toolName string) string {
	t.Helper()
	for _, m := range history {
		if m.Role == llm.RoleTool && m.ToolName == toolName {
			return m.Content
		}
	}
	t.Fatalf("history 里没有 %s 的 tool 消息", toolName)
	return ""
}

func TestToolOutputBudget(t *testing.T) {
	big := toolBudgetBigOutput(200)
	if got := tokenutil.EstimateTokens(big); got <= toolBudgetTestTokens*3 {
		t.Fatalf("夹具失效：EstimateTokens(大输出) = %d，要远超预算 %d 才测得出截断", got, toolBudgetTestTokens)
	}

	newBudgetCfg := func(adapter *tools.Adapter, toolName string, budget int) ExecutorConfig {
		return ExecutorConfig{
			SystemPrompt: "test",
			UserInput:    "列一下目录",
			Surface:      tools.NewSurfaceFromAdapters("test-agent", adapter),
			LLM: &mockLLM{responses: []*llm.Response{
				newToolResponse(makeCall("c1", toolName)),
				newTextResponse("done"),
			}},
			MaxSteps:            3,
			AgentName:           "coding",
			ToolResultMaxTokens: budget,
		}
	}

	t.Run("超预算先落盘全文再截断并带回引用", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("YAGENT_ARTIFACT_ROOT", root)
		t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

		cfg := newBudgetCfg(newFastAdapter("list_dir", "list dir", big), "list_dir", toolBudgetTestTokens)
		res, err := RunAgentLoop(context.Background(), cfg)
		if err != nil {
			t.Fatalf("RunAgentLoop: %v", err)
		}

		content := toolMessageContent(t, res.History, "list_dir")
		if !strings.Contains(content, "工具输出已截断") {
			t.Errorf("落账文本没有截断标记：%q", truncateForLog(content))
		}
		id := requireArtifactID(t, content)
		if strings.Contains(content, "line 199:") {
			t.Error("尾行仍在 messages 里 —— 整段输出没有被截断")
		}
		if got := tokenutil.EstimateTokens(content); got > toolBudgetTestTokens*3/2 {
			t.Errorf("截断后 tokens = %d, want ≤ %d（预算 %d）", got, toolBudgetTestTokens*3/2, toolBudgetTestTokens)
		}
		full, err := artifact.DefaultStore().LoadFullText(director.ComputeProjectID(currentProjectPath()), id)
		if err != nil {
			t.Fatalf("按引用取回 artifact 全文失败: %v", err)
		}
		if !strings.Contains(full, "line 199:") {
			t.Error("artifact 里的全文不完整")
		}
	})

	t.Run("预算为0时整段照抄并跳过闸门", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("YAGENT_ARTIFACT_ROOT", root)
		t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

		cfg := newBudgetCfg(newFastAdapter("list_dir", "list dir", big), "list_dir", 0)
		res, err := RunAgentLoop(context.Background(), cfg)
		if err != nil {
			t.Fatalf("RunAgentLoop: %v", err)
		}

		content := toolMessageContent(t, res.History, "list_dir")
		if strings.Contains(content, "工具输出已截断") {
			t.Errorf("预算 0 仍被截断：%q", truncateForLog(content))
		}
		if !strings.Contains(content, "line 199:") {
			t.Error("预算 0 时没有保住整段输出（旧行为被改了）")
		}
		if entries, err := os.ReadDir(root); err == nil && len(entries) > 0 {
			t.Errorf("预算 0 时不该落 artifact，实际写了 %d 项", len(entries))
		}
	})

	t.Run("artifact落盘失败时保留全文", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatalf("写阻断文件: %v", err)
		}
		t.Setenv("YAGENT_ARTIFACT_ROOT", filepath.Join(blocker, "artifacts"))
		t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

		cfg := newBudgetCfg(newFastAdapter("list_dir", "list dir", big), "list_dir", toolBudgetTestTokens)
		res, err := RunAgentLoop(context.Background(), cfg)
		if err != nil {
			t.Fatalf("RunAgentLoop: %v", err)
		}

		content := toolMessageContent(t, res.History, "list_dir")
		if strings.Contains(content, "工具输出已截断") {
			t.Errorf("落盘失败却仍然截断了 —— 截断又没有取回路径等于静默丢信息：%q", truncateForLog(content))
		}
		if !strings.Contains(content, "line 199:") {
			t.Error("落盘失败时全文没有保住")
		}
	})

	t.Run("并行只读批的tool_call_result事件也是截断后文本", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("YAGENT_ARTIFACT_ROOT", root)
		t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

		pub := &spyPublisher{}
		cfg := newBudgetCfg(newReadOnlyTestAdapter(t, "ro_list", 0, big, nil, nil), "ro_list", toolBudgetTestTokens)
		cfg.Publisher = pub
		cfg.MaxParallelReadOnlyTools = 4

		res, err := RunAgentLoop(context.Background(), cfg)
		if err != nil {
			t.Fatalf("RunAgentLoop: %v", err)
		}

		seen := 0
		for _, e := range pub.snapshot() {
			if e.evType != "tool_call_result" {
				continue
			}
			body, _ := e.content.(map[string]interface{})
			result, _ := body["result"].(string)
			seen++
			if strings.Contains(result, "line 199:") {
				t.Error("tool_call_result 事件里仍是原文 —— 闸门没装在并行发布之前")
			}
			if !strings.Contains(result, "工具输出已截断") {
				t.Errorf("事件正文里没有截断标记：%q", truncateForLog(result))
			}
		}
		if seen == 0 {
			t.Fatal("一条 tool_call_result 事件都没收到，断言等于没跑")
		}
		if content := toolMessageContent(t, res.History, "ro_list"); strings.Contains(content, "line 199:") {
			t.Error("并行批的落账文本没有截断")
		}
	})
}

func TestArtifactRoundTrip(t *testing.T) {
	t.Setenv("YAGENT_ARTIFACT_ROOT", t.TempDir())
	t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

	big := toolBudgetBigOutput(200)
	cfg := ExecutorConfig{
		SystemPrompt: "test",
		UserInput:    "列一下目录",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("list_dir", "list dir", big)),
		LLM: &mockLLM{responses: []*llm.Response{
			newToolResponse(makeCall("c1", "list_dir")),
			newTextResponse("done"),
		}},
		MaxSteps:            3,
		AgentName:           "coding",
		ToolResultMaxTokens: toolBudgetTestTokens,
	}
	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}

	content := toolMessageContent(t, res.History, "list_dir")
	id := requireArtifactID(t, content)

	out := readArtifactAll(t, id)
	wantHeader := fmt.Sprintf("artifact %s | agent: coding", id)
	if !strings.HasPrefix(out, wantHeader) {
		t.Errorf("read_artifact 头部不符：\nwant prefix: %q\ngot:\n%s", wantHeader, truncateForLog(out))
	}
	if !strings.Contains(out, "line 199:") {
		t.Errorf("read_artifact 翻页取回的正文不含尾行（截断把信息丢了？）：%s", truncateForLog(out))
	}

	full, err := artifact.DefaultStore().LoadFullText(director.ComputeProjectID(currentProjectPath()), id)
	if err != nil {
		t.Fatalf("LoadFullText: %v", err)
	}
	raw, err := json.Marshal(big)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if want := strings.Trim(string(raw), `"`); !strings.Contains(full, want) {
		t.Error("artifact 里存的不是工具原始输出全文")
	}
}

func TestToolResultBudgetDefaultAgrees(t *testing.T) {
	if config.DefaultToolResultMaxTokens != toolresult.DefaultMaxTokens {
		t.Errorf("config.DefaultToolResultMaxTokens = %d, toolresult.DefaultMaxTokens = %d —— 必须同值",
			config.DefaultToolResultMaxTokens, toolresult.DefaultMaxTokens)
	}
	if got := DefaultExecutorConfig().ToolResultMaxTokens; got != toolresult.DefaultMaxTokens {
		t.Errorf("DefaultExecutorConfig().ToolResultMaxTokens = %d, want %d（缺省不生效 = 默认值没人用）",
			got, toolresult.DefaultMaxTokens)
	}
}

func TestToolResultBudgetExemptDeclaredOnSpec(t *testing.T) {
	for _, name := range []string{"read_artifact", "read_note"} {
		if !toolspec.ResultBudgetExempt(name) {
			t.Errorf("%s 的 Spec 未声明 ResultBudgetExempt —— 分页取回的结果会被闸门截成「另一个 artifact id」", name)
		}
	}
	for _, name := range []string{"list_notes", "read_file", "run_bash"} {
		if toolspec.ResultBudgetExempt(name) {
			t.Errorf("%s 不该声明 ResultBudgetExempt（只有分页读取器才免闸门）", name)
		}
	}
	if toolspec.ResultBudgetExempt("never_registered_tool") {
		t.Error("未注册的名字必须返回 false（fail-safe：照常走闸门）")
	}

	gate := toolresult.Gate{MaxTokens: toolBudgetTestTokens, Agent: "coding", ProjectID: "p"}
	big := toolBudgetBigOutput(200)
	for _, name := range []string{"read_artifact", "read_note", "agent_exit"} {
		if res := gate.Apply(name, "c1", big); res.Truncated || res.Text != big {
			t.Errorf("%s 的超预算结果被闸门动了手（Truncated=%v）—— 必须原样通过", name, res.Truncated)
		}
	}
	if res := gate.Apply("list_notes", "c2", big); !res.Truncated {
		t.Error("list_notes 没有分页语义，超预算必须照常截断")
	}
}

func TestTruncationNotePtcHint(t *testing.T) {
	big := toolBudgetBigOutput(200)
	plain := toolresult.Gate{MaxTokens: toolBudgetTestTokens, Agent: "coding", ProjectID: "p"}
	hinted := plain
	hinted.PtcHint = true

	for _, name := range []string{"read_file", "list_dir", "print_dir_tree", "search_by_regex", "semantic_search"} {
		res := hinted.Apply(name, "c1", big)
		if !res.Truncated {
			t.Fatalf("%s 的超预算结果没被截断（夹具失效）", name)
		}
		if n := strings.Count(res.Text, toolresult.PtcHintLine); n != 1 {
			t.Errorf("%s：ptc_run 提示出现 %d 次，want 恰好 1 次", name, n)
		}
		if !strings.HasSuffix(res.Text, toolresult.PtcHintLine) {
			t.Errorf("%s：提示没紧贴末尾（必须排在引用行之后）：%q", name, tail(res.Text, 260))
		}
		if got := tokenutil.EstimateTokens(res.Text); got > toolBudgetTestTokens*3/2 {
			t.Errorf("%s：带上提示后 tokens = %d，越过预算 %d 的宽容上限 —— 提示没算进 keep",
				name, got, toolBudgetTestTokens)
		}
	}

	for _, name := range []string{
		"run_bash", "create_file", "search_replace_in_file", "delete_file",
		"delegate_coding", "load_tool", "browser_navigate", "never_registered_tool",
	} {
		if res := hinted.Apply(name, "c2", big); strings.Contains(res.Text, toolresult.PtcHintLine) {
			t.Errorf("%s 脚本调不到，不该出现 ptc_run 提示：%q", name, tail(res.Text, 260))
		}
	}

	res := plain.Apply("read_file", "c3", big)
	if strings.Contains(res.Text, "ptc_run") {
		t.Errorf("PtcHint=false 时仍出现 ptc_run 字样：%q", tail(res.Text, 260))
	}
	wantNote := toolresult.TruncationNote("", tokenutil.EstimateTokens(big), toolBudgetTestTokens)
	if !strings.HasSuffix(res.Text, wantNote) {
		t.Errorf("PtcHint=false 的标记文本变了（必须与改动前逐字节相同）\n got 结尾: %q\nwant 结尾: %q",
			tail(res.Text, 320), wantNote)
	}
}

func TestToolResultGatePtcHintFollowsGuidanceGate(t *testing.T) {
	requirePtcRuntime(t)
	usePTCConfig(t, true, true)

	surface := guidanceSurface(t, toolspec.ProfileCoding, true)
	if !surfaceHas(surface, "ptc_run") {
		t.Fatalf("ProfileCoding 的工具面上没有 ptc_run（skipped=%v）", surface.Skipped())
	}
	gateFor := func(agent string, s *tools.Surface) toolresult.Gate {
		return newToolResultGate(&ExecutorConfig{
			AgentName:           agent,
			Surface:             s,
			ToolResultMaxTokens: toolBudgetTestTokens,
		})
	}

	for _, name := range []string{"coding", "repo", "Coding-Agent", "Repo-Agent"} {
		if !gateFor(name, surface).PtcHint {
			t.Errorf("%s + 暴露 ptc_run 的工具面：PtcHint 应为 true", name)
		}
	}
	for _, name := range []string{"director", "devops", "browser", "chat", "custom", ""} {
		if gateFor(name, surface).PtcHint {
			t.Errorf("%s 不在 PTC 指导段的画像表里：PtcHint 必须为 false", name)
		}
	}

	usePTCConfig(t, false, true)
	disabled := guidanceSurface(t, toolspec.ProfileCoding, true)
	if surfaceHas(disabled, "ptc_run") {
		t.Fatalf("PTC 关了，工具面上却有 ptc_run（skipped=%v）", disabled.Skipped())
	}
	if gateFor("coding", disabled).PtcHint {
		t.Error("工具面上没有 ptc_run 时 PtcHint 必须为 false")
	}
	if gateFor("coding", nil).PtcHint {
		t.Error("Surface 为 nil 时 PtcHint 必须为 false")
	}
}

func TestTruncatedReadFileCarriesPtcHintInLoop(t *testing.T) {
	requirePtcRuntime(t)
	usePTCConfig(t, true, true)
	t.Setenv("YAGENT_ARTIFACT_ROOT", t.TempDir())
	t.Setenv("YAGENT_ARTIFACT_DISABLE", "")

	workDir := t.TempDir()
	bigFile := filepath.Join(workDir, "big.txt")
	if err := os.WriteFile(bigFile, []byte(toolBudgetBigOutput(300)), 0o600); err != nil {
		t.Fatalf("写大文件: %v", err)
	}
	deps := &toolspec.Deps{
		AgentName:   toolspec.ProfileCoding.Agent,
		ProjectPath: workDir,
		Files:       tools.NewFileOperationsTool(workDir),
	}
	surface := tools.NewSurface(toolspec.ProfileCoding, deps, tools.SurfaceOptions{Deferred: true})
	if !surfaceHas(surface, "ptc_run") {
		t.Fatalf("ProfileCoding 的工具面上没有 ptc_run（skipped=%v）", surface.Skipped())
	}

	readCall := llm.ToolCall{
		ID:   "c1",
		Type: "function",
		Function: llm.FunctionCall{
			Name:      "read_file",
			Arguments: fmt.Sprintf(`{"target_file":%q}`, bigFile),
		},
	}
	cfg := ExecutorConfig{
		SystemPrompt: "test",
		UserInput:    "读一下 big.txt",
		Surface:      surface,
		LLM: &mockLLM{responses: []*llm.Response{
			newToolResponse(readCall),
			newTextResponse("done"),
		}},
		MaxSteps:            3,
		AgentName:           "Coding-Agent",
		ToolResultMaxTokens: toolBudgetTestTokens,
	}
	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}

	content := toolMessageContent(t, res.History, "read_file")
	if !strings.Contains(content, "工具输出已截断") {
		t.Fatalf("read_file 的结果没被截断（夹具失效）：%q", tail(content, 260))
	}
	if n := strings.Count(content, toolresult.PtcHintLine); n != 1 {
		t.Errorf("落账文本里 ptc_run 提示出现 %d 次，want 恰好 1 次：%q", n, tail(content, 320))
	}
	if !strings.HasSuffix(content, toolresult.PtcHintLine) {
		t.Errorf("提示没紧贴末尾（必须排在引用行之后）：%q", tail(content, 320))
	}
}
