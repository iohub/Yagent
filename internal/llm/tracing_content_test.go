package llm_test

//
//

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/artifact"
	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

var contentAttrKeys = []string{
	genai.AttrInputMessages, genai.AttrOutputMessages, genai.AttrSystemInstructions, genai.AttrToolDefinitions,
	genai.AttrInputMessagesRef, genai.AttrOutputMessagesRef, genai.AttrSystemInstructionsRef, genai.AttrToolDefinitionsRef,
}

func flatContentKeys(attrs map[string]any) []string {
	var out []string
	for k := range attrs {
		if strings.HasPrefix(k, genai.AttrPromptPrefix) || strings.HasPrefix(k, genai.AttrCompletionPrefix) {
			out = append(out, k)
		}
	}
	return out
}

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

func runChatOnce(t *testing.T, content string, extraEnv ...string) ([]map[string]any, string) {
	t.Helper()
	return runChat(t, content, contentMessages(), contentEngine(), extraEnv...)
}

func runChat(t *testing.T, content string, messages []llm.Message, inner llm.Engine, extraEnv ...string) ([]map[string]any, string) {
	t.Helper()
	t.Setenv("YAGENT_TELEMETRY", "local")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", content)
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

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

func onlyChatSpan(t *testing.T, lines []map[string]any) map[string]any {
	t.Helper()
	spans := spanLines(t, lines)
	if len(spans) != 1 {
		t.Fatalf("span 行数 = %d, want 1", len(spans))
	}
	return spans[0]
}

func artifactFiles(t *testing.T, artDir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(artDir, "*", "*.json"))
	if err != nil {
		t.Fatalf("glob %s: %v", artDir, err)
	}
	return files
}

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

	for _, k := range contentAttrKeys[4:] {
		if v, ok := attrs[k]; ok {
			t.Errorf("full 模式不该写引用属性 %s（= %v）", k, v)
		}
	}
	if files := artifactFiles(t, artDir); len(files) != 0 {
		t.Errorf("full 模式不该落 artifact 文件，却落了 %v", files)
	}
}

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

func TestTracingEngine_ContentRef(t *testing.T) {
	lines, artDir := runChatOnce(t, "ref")
	attrs := attrsOf(t, onlyChatSpan(t, lines))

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

	id := strings.TrimPrefix(refURIs[genai.AttrInputMessagesRef], "artifact://")
	art, err := artifact.NewStore(artDir).Load("default", id)
	if err != nil {
		t.Fatalf("读 artifact %s 失败: %v", id, err)
	}
	if !strings.Contains(art.FullText, contentUserPrompt) {
		t.Errorf("artifact.FullText 不含请求正文: %q", art.FullText)
	}
	if art.Agent != "telemetry" {
		t.Errorf("artifact.agent = %q, want telemetry", art.Agent)
	}
	if art.Task != "chat-input-messages" {
		t.Errorf("artifact.task = %q, want chat-input-messages", art.Task)
	}

	if files := artifactFiles(t, artDir); len(files) != 4 {
		t.Errorf("artifact 文件数 = %d, want 4（input/output/system/tools）：%v", len(files), files)
	}
}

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
