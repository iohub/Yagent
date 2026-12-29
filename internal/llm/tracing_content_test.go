package llm_test

// tracing_content_test.go — YAGENT_TELEMETRY_CONTENT 三态（full 默认 / ref / off）的端到端断言
// （设计文档 §9 开关表、附录 B 的 Opt-In 行、§11 内容泄露风险行）。
//
// 默认值是 full（agx 直读 trace 需要正文），off 是要显式写出来的降级档：本文件用
// YAGENT_TELEMETRY_CONTENT=off 钉住"关掉时一个正文字段都不许出现"。
//
// 与 tracing_test.go 一样断言落到本地 jsonl 的真实记录，不复用内部方法调用次数；
// 遥测是进程级单例，本文件用例全部串行（不写 t.Parallel），每个用例自建自清。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

// 四个 Opt-In 内容属性与它们的 *_ref 变体：off 模式下这 8 个键一个都不许出现。
var contentAttrKeys = []string{
	genai.AttrInputMessages, genai.AttrOutputMessages, genai.AttrSystemInstructions, genai.AttrToolDefinitions,
	genai.AttrInputMessagesRef, genai.AttrOutputMessagesRef, genai.AttrSystemInstructionsRef, genai.AttrToolDefinitionsRef,
}

// flatContentKeys 收集属性表里所有 prompt.N / completion.N 扁平数组键（不分下标）。
// 它们与四个整段 JSON 属性同一档隐私口径：off / ref 一个都不许出现。
func flatContentKeys(attrs map[string]any) []string {
	var out []string
	for k := range attrs {
		if strings.HasPrefix(k, genai.AttrPromptPrefix) || strings.HasPrefix(k, genai.AttrCompletionPrefix) {
			out = append(out, k)
		}
	}
	return out
}

// assertNoFlatContentKeys 断言 span 上没有任何 prompt.N / completion.N 键。
func assertNoFlatContentKeys(t *testing.T, mode string, attrs map[string]any) {
	t.Helper()
	for _, k := range flatContentKeys(attrs) {
		t.Errorf("%s 模式不该出现扁平内容键 %s", mode, k)
	}
}

const (
	contentSystemPrompt = "you are a careful engineer"
	contentUserPrompt   = "hello world from the user"
	contentReply        = "hi there, this is the reply"
	contentToolName     = "run_bash"
)

// contentMessages / contentTools / contentEngine 是三个用例共用的输入夹具。
func contentMessages() []llm.Message {
	return []llm.Message{
		{Role: llm.RoleSystem, Content: contentSystemPrompt},
		{Role: llm.RoleUser, Content: contentUserPrompt},
	}
}

func contentTools() []llm.ToolDef {
	return []llm.ToolDef{{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        contentToolName,
			Description: "run a shell command",
			Parameters:  map[string]any{"type": "object"},
		},
	}}
}

func contentEngine() *scripted.Engine {
	return scripted.NewForIdentity("coding", []scripted.Step{
		func(_ []llm.Message, _ []llm.ToolDef) *llm.Response {
			return &llm.Response{Choices: []llm.Choice{{Content: contentReply, FinishReason: llm.FinishStop}}}
		},
	})
}

// runChatOnce 在指定的内容开关下跑一次 chat span，返回（jsonl 行, artifact 根目录）。
//
// content 传空串 = 走默认（full）；extraEnv 是 "K=V" 形式的追加环境变量（artifact store 的
// 根目录与 kill-switch 都在运行时读 env，所以这些必须在 GenerateContent 之前设好）。
func runChatOnce(t *testing.T, content string, extraEnv ...string) ([]map[string]any, string) {
	t.Helper()
	return runChat(t, content, contentMessages(), contentEngine(), extraEnv...)
}

// runChat 是 runChatOnce 的参数化版本：输入消息与引擎由调用方给（「无 system 消息 →
// prompt.0 就是 user」这类形状要对输入做手术）。
func runChat(t *testing.T, content string, messages []llm.Message, inner llm.Engine, extraEnv ...string) ([]map[string]any, string) {
	t.Helper()
	t.Setenv("YAGENT_TELEMETRY", "local")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", content)
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	// artifact store 的根目录每个用例独立：绝不让遥测正文落进开发者真实的 ~/.yagent。
	artDir := filepath.Join(t.TempDir(), "artifacts")
	t.Setenv("YAGENT_ARTIFACT_ROOT", artDir)
	t.Setenv("YAGENT_ARTIFACT_DISABLE", "")
	for _, kv := range extraEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("extraEnv %q 不是 K=V 形式", kv)
		}
		t.Setenv(k, v)
	}

	eng := llm.NewTracingEngine(inner, "scripted")
	if _, err := eng.GenerateContent(context.Background(), messages, contentTools(), &llm.CallOptions{AgentName: "coding"}); err != nil {
		t.Fatalf("GenerateContent: %v", err)
	}

	flushTelemetry(t)
	return readJSONLines(t, dir), artDir
}

// onlyChatSpan 断言本次调用只落了一条 span 行并返回它。
func onlyChatSpan(t *testing.T, lines []map[string]any) map[string]any {
	t.Helper()
	spans := spanLines(t, lines)
	if len(spans) != 1 {
		t.Fatalf("span 行数 = %d, want 1", len(spans))
	}
	return spans[0]
}

// artifactFiles 列出遥测写进 artifact store 的正文文件（目录不存在 → 空）。
func artifactFiles(t *testing.T, artDir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(artDir, "*", "*.json"))
	if err != nil {
		t.Fatalf("glob %s: %v", artDir, err)
	}
	return files
}

// TestTracingEngine_ContentOff：显式 off 时不落任何正文属性，也不写 artifact。
func TestTracingEngine_ContentOff(t *testing.T) {
	lines, artDir := runChatOnce(t, "off")
	attrs := attrsOf(t, onlyChatSpan(t, lines))

	for _, k := range contentAttrKeys {
		if v, ok := attrs[k]; ok {
			t.Errorf("off 模式不该出现内容属性 %s（= %v）", k, v)
		}
	}
	assertNoFlatContentKeys(t, "off", attrs)
	if files := artifactFiles(t, artDir); len(files) != 0 {
		t.Errorf("off 模式不该往 artifact store 落正文，却落了 %v", files)
	}
}

// TestTracingEngine_ContentFull：full 模式把正文内联进 span 属性。
func TestTracingEngine_ContentFull(t *testing.T) {
	lines, artDir := runChatOnce(t, "full")
	attrs := attrsOf(t, onlyChatSpan(t, lines))

	in, ok := attrs[genai.AttrInputMessages].(string)
	if !ok {
		t.Fatalf("full 模式缺 %s（现有 attrs: %v）", genai.AttrInputMessages, attrs)
	}
	if !strings.Contains(in, contentUserPrompt) || !strings.Contains(in, contentSystemPrompt) {
		t.Errorf("%s 应含请求消息正文，实际 %q", genai.AttrInputMessages, in)
	}
	var msgs []llm.Message
	if err := json.Unmarshal([]byte(in), &msgs); err != nil {
		t.Errorf("%s 不是合法 JSON: %v", genai.AttrInputMessages, err)
	} else if len(msgs) != 2 || msgs[0].Role != llm.RoleSystem || msgs[1].Role != llm.RoleUser {
		t.Errorf("%s 反序列化后的消息对不上输入: %+v", genai.AttrInputMessages, msgs)
	}

	out, ok := attrs[genai.AttrOutputMessages].(string)
	if !ok {
		t.Fatalf("full 模式缺 %s（现有 attrs: %v）", genai.AttrOutputMessages, attrs)
	}
	if !strings.Contains(out, contentReply) {
		t.Errorf("%s 应含回复正文，实际 %q", genai.AttrOutputMessages, out)
	}

	if got := attrs[genai.AttrSystemInstructions]; got != contentSystemPrompt {
		t.Errorf("%s = %v, want %q", genai.AttrSystemInstructions, got, contentSystemPrompt)
	}

	tools, ok := attrs[genai.AttrToolDefinitions].(string)
	if !ok {
		t.Fatalf("full 模式缺 %s（现有 attrs: %v）", genai.AttrToolDefinitions, attrs)
	}
	if !strings.Contains(tools, contentToolName) {
		t.Errorf("%s 应含工具声明，实际 %q", genai.AttrToolDefinitions, tools)
	}

	// 扁平数组键（agx 读的就是它）：输入是 system + user 两条 → prompt.0 是 system、
	// prompt.1 是 user；回复一条 → completion.0 是 assistant。下标与输入顺序一一对应。
	for k, want := range map[string]string{
		genai.AttrPromptPrefix + "0" + genai.AttrRoleSuffix:        string(llm.RoleSystem),
		genai.AttrPromptPrefix + "0" + genai.AttrContentSuffix:     contentSystemPrompt,
		genai.AttrPromptPrefix + "1" + genai.AttrRoleSuffix:        string(llm.RoleUser),
		genai.AttrPromptPrefix + "1" + genai.AttrContentSuffix:     contentUserPrompt,
		genai.AttrCompletionPrefix + "0" + genai.AttrRoleSuffix:    "assistant",
		genai.AttrCompletionPrefix + "0" + genai.AttrContentSuffix: contentReply,
	} {
		got, ok := attrs[k]
		if !ok {
			t.Errorf("full 模式缺扁平内容键 %s（现有 attrs: %v）", k, attrs)
			continue
		}
		if got != want {
			t.Errorf("%s = %v, want %q", k, got, want)
		}
	}

	// full 是内联：不该同时写 *_ref，也不该往 artifact store 落盘。
	for _, k := range contentAttrKeys[4:] {
		if v, ok := attrs[k]; ok {
			t.Errorf("full 模式不该写引用属性 %s（= %v）", k, v)
		}
	}
	if files := artifactFiles(t, artDir); len(files) != 0 {
		t.Errorf("full 模式不该落 artifact 文件，却落了 %v", files)
	}
}

// TestTracingEngine_ContentFullIndexedUserTurn：一轮**无 system 消息**的对话 ——
// prompt.0 就是 user（agx 按 role 分类，user/assistant 才成对话步），completion.0 是
// assistant 回复。钉住「prompt.0 = 用户输入」这个 agx 时间线的第一步形状。
func TestTracingEngine_ContentFullIndexedUserTurn(t *testing.T) {
	lines, _ := runChat(t, "full",
		[]llm.Message{{Role: llm.RoleUser, Content: contentUserPrompt}}, contentEngine())
	attrs := attrsOf(t, onlyChatSpan(t, lines))

	for k, want := range map[string]string{
		genai.AttrPromptPrefix + "0" + genai.AttrRoleSuffix:        string(llm.RoleUser),
		genai.AttrPromptPrefix + "0" + genai.AttrContentSuffix:     contentUserPrompt,
		genai.AttrCompletionPrefix + "0" + genai.AttrRoleSuffix:    "assistant",
		genai.AttrCompletionPrefix + "0" + genai.AttrContentSuffix: contentReply,
	} {
		got, ok := attrs[k]
		if !ok {
			t.Errorf("full 模式缺扁平内容键 %s（现有 attrs: %v）", k, attrs)
			continue
		}
		if got != want {
			t.Errorf("%s = %v, want %q", k, got, want)
		}
	}
}

// TestTracingEngine_ContentRef：ref 模式只留 artifact:// URI，正文落 artifact store。
func TestTracingEngine_ContentRef(t *testing.T) {
	lines, artDir := runChatOnce(t, "ref")
	attrs := attrsOf(t, onlyChatSpan(t, lines))

	// 明文一律不许出现在 span 上。
	for _, k := range contentAttrKeys[:4] {
		if v, ok := attrs[k]; ok {
			t.Errorf("ref 模式不该内联明文 %s（= %v）", k, v)
		}
	}
	assertNoFlatContentKeys(t, "ref", attrs)
	refURIs := map[string]string{
		genai.AttrInputMessagesRef:      "",
		genai.AttrOutputMessagesRef:     "",
		genai.AttrSystemInstructionsRef: "",
		genai.AttrToolDefinitionsRef:    "",
	}
	for k := range refURIs {
		v, ok := attrs[k].(string)
		if !ok {
			t.Fatalf("ref 模式缺 %s（现有 attrs: %v）", k, attrs)
		}
		if !strings.HasPrefix(v, "artifact://") {
			t.Errorf("%s = %q, want artifact:// 前缀", k, v)
		}
		if strings.Contains(v, contentUserPrompt) || strings.Contains(v, contentReply) {
			t.Errorf("%s 的值里出现了明文正文: %q", k, v)
		}
		refURIs[k] = v
	}

	// 按 URI 里的 ID 真能把正文读回来（证明落盘不是空壳）。
	id := strings.TrimPrefix(refURIs[genai.AttrInputMessagesRef], "artifact://")
	data, err := os.ReadFile(filepath.Join(artDir, "default", id+".json"))
	if err != nil {
		t.Fatalf("读 artifact %s 失败: %v", id, err)
	}
	var art struct {
		Agent    string `json:"agent"`
		Task     string `json:"task"`
		FullText string `json:"full_text"`
	}
	if err := json.Unmarshal(data, &art); err != nil {
		t.Fatalf("artifact JSON 不可解析: %v", err)
	}
	if !strings.Contains(art.FullText, contentUserPrompt) {
		t.Errorf("artifact.full_text 不含请求正文: %q", art.FullText)
	}
	if art.Agent != "telemetry" {
		t.Errorf("artifact.agent = %q, want telemetry", art.Agent)
	}
	if art.Task != "chat-input-messages" {
		t.Errorf("artifact.task = %q, want chat-input-messages", art.Task)
	}

	// 四份正文（input / output / system / tools）各落一个文件。
	if files := artifactFiles(t, artDir); len(files) != 4 {
		t.Errorf("artifact 文件数 = %d, want 4（input/output/system/tools）：%v", len(files), files)
	}
}

// TestTracingEngine_ContentRefArtifactDisabled：artifact kill-switch 打开时 ref 模式静默跳过
// （既不落盘，也不写悬空的 *_ref URI），业务照常返回。
func TestTracingEngine_ContentRefArtifactDisabled(t *testing.T) {
	lines, artDir := runChatOnce(t, "ref", "YAGENT_ARTIFACT_DISABLE=1")
	attrs := attrsOf(t, onlyChatSpan(t, lines))

	for _, k := range contentAttrKeys {
		if v, ok := attrs[k]; ok {
			t.Errorf("artifact 被禁用时不该写内容属性 %s（= %v）", k, v)
		}
	}
	assertNoFlatContentKeys(t, "ref(artifact disabled)", attrs)
	if files := artifactFiles(t, artDir); len(files) != 0 {
		t.Errorf("artifact 被禁用时不该落盘，却落了 %v", files)
	}
}
