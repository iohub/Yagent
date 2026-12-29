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

// 本文件守的是"工具结果写入侧预算闸门"（[agent] tool_result_max_tokens）在子 Agent 循环里的
// 表现：超预算要截断并带回 artifact 引用、0 要退回旧行为、落盘失败要保全文。
// Director 侧的同名用例在 internal/agents/director/planner_tool_budget_test.go。

// toolBudgetTestTokens 是这些用例共用的预算：小到逼得出截断，又大得装得下引用行。
const toolBudgetTestTokens = 200

// toolBudgetBigOutput 造一条"明显超预算"的工具输出。逐行带行号，比同字符重复更接近真实
// 工具结果，也让 token 估算不至于因同字符压缩而失真。尾行的 "line 199:" 用来断言
// "整段没进 messages"。
func toolBudgetBigOutput(lines int) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&b, "line %d: observed output the model would otherwise read in full\n", i)
	}
	return b.String()
}

// requireArtifactID 取引用行里的 artifact id（复用 e2e_handoff_test.go 的 mustArtifactID
// 与同一份 id 正则：引用行里的形态与 [Sub-Agent Result] 头部那条是同一种 ID）。
// 取不到就直接判失败 —— 一句"被截断了"而没有取回路径的文本等于静默丢信息，这正是本批要堵的。
func requireArtifactID(t *testing.T, text string) string {
	t.Helper()
	if !strings.Contains(text, "全文见 artifact: ") {
		t.Fatalf("截断文本里没有 artifact 引用行：%q", truncateForFailure(text))
	}
	return mustArtifactID(t, text)
}

func truncateForLog(s string) string { return truncateForFailure(s) }

// readArtifactContinuedRe 匹配 read_artifact 对长单行给出的续读提示。
var readArtifactContinuedRe = regexp.MustCompile(`\[continue with start_line=(\d+) start_col=(\d+)\]`)

// readArtifactMoreRe 匹配 read_artifact 末行的翻页提示（还有 N 行没读）。
var readArtifactMoreRe = regexp.MustCompile(`\[more: \d+ lines left; continue with start_line=(\d+)\]`)

// readArtifactNextParams 从一页 read_artifact 输出里取下一页坐标；末页返回 nil。
//
// 优先 [continue with start_line=X start_col=Y]（本页第一行被截断、这一行还没读完），
// 其次 [more: ... start_line=X]（下一行）。两者同时出现时先续完当前行 —— [more:]
// 指的是本页最后一行之后的行号，跳过当前行的剩余部分就再也取不回来了。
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

// readArtifactAll 照 read_artifact 自己给的续读提示翻页（start_line / start_col / [more:]），
// 把各页输出拼起来 —— 这就是模型取回被截断工具输出全文的路径。
//
// 单行 JSON 工具输出（list_dir 正是这种）一行几万 rune，read_artifact 一次最多展示
// 4000 rune；没有 start_col 续读的话尾部永远取不回来，截断文本里那句"全文见 artifact"
// 就成了一句取不回的承诺。token 预算生效后，多行正文也会被 [more:] 分页，同样照它翻。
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

// toolMessageContent 取该工具在 history 里的那条 tool 消息正文。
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

	// newBudgetCfg 造一条"一步工具调用 + 一步收尾"的运行配置。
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
		// 全文确实落了盘：不是只写了个取不回来的 id。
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
		// 让根目录压根建不出来（父路径是个普通文件）→ MkdirAll 失败 → Save 返回 error。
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

// TestArtifactRoundTrip 截断文本里的引用必须能用**现有读取路径**找回全文：落盘与读取两侧的
// projectID 算法只要差一个字符，模型拿到的就是 "artifact not found" —— 一份写了取回路径却取
// 不回来的输出比不写更糟。所以这里走真正的 read_artifact handler（它自己算 projectID），
// 而不是照着落盘时的 projectID 再读一遍（那样等于把同一份错算抄两遍，永远发现不了）。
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

	// 全文一致性：artifact 里存的就是工具当时返回的那一整段，而不是被截断版。
	// 工具结果经 Adapter.Call 的 json.Marshal 落到文本，所以比对的是转义后的形态。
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

// TestToolResultBudgetDefaultAgrees 钉住"缺省 4000"只有一个值在两个包之间漂不动：
// config 的 [agent] 缺省值与 toolresult 包的构造默认值必须同值（与 exit_payload.go 的
// 两份常量同一套做法 —— 两边各自演化时两边单测都是绿的）。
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

// TestToolResultBudgetExemptDeclaredOnSpec 钉住"哪些工具的结果不进闸门"是 Spec 声明驱动的：
// read_artifact / read_note（分页读取器）在 specs.go 的 registerContextSpecs 里声明
// ResultBudgetExempt，闸门只查 toolspec.ResultBudgetExempt —— 不是 toolresult 包里一份
// 按名字硬编码的名单（那正是 check_no_manual_lookup.sh 要堵的口子）。
// agent_exit 的豁免另有理由（结构化交接载荷要被 JSON 解析），仍按名字判定，这里一并钉住。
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

	// 声明必须真的驱动闸门：同样超预算的文本，分页读取器原样通过，list_notes 被截断。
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
