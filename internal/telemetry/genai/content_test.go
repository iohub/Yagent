package genai

import (
	"context"

	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/artifact"
	"yagent/internal/telemetry"
)

// initTestTelemetryWithContent 与 genai_test.go 的 initTestTelemetry 同形，但显式指定
// 内容开关（那边把 YAGENT_TELEMETRY_CONTENT 置空 = off）。
func initTestTelemetryWithContent(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY", "local")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", content)
	if err := telemetry.Init(telemetry.Config{Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return dir
}

// useTestContentStore 把 ref 模式写的 artifact store 换到 t.TempDir()（默认实现会写进
// ~/.yagent），测试结束还原；返回根目录便于断言落盘。
func useTestContentStore(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	st := artifact.NewStore(root)
	old := contentStore
	contentStore = func() *artifact.Store { return st }
	t.Cleanup(func() { contentStore = old })
	return root
}

// contentAttrKeys 是 4 个内联属性 + 4 个 *_ref 属性的全集。
func contentAttrKeys() []string {
	return []string{
		AttrInputMessages, AttrOutputMessages, AttrSystemInstructions, AttrToolDefinitions,
		AttrInputMessagesRef, AttrOutputMessagesRef, AttrSystemInstructionsRef, AttrToolDefinitionsRef,
	}
}

func testChatContent() ChatContent {
	return ChatContent{
		InputMessages:      `[{"role":"user","content":"hello"}]`,
		OutputMessages:     `[{"content":"hi"}]`,
		SystemInstructions: "you are terse",
		ToolDefinitions:    `[{"type":"function","function":{"name":"run_bash"}}]`,
	}
}

// artifactFiles 列出 root 下的 artifact 文件（目录不存在 → 空）。
func artifactFiles(t *testing.T, root string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "*", "*.json"))
	if err != nil {
		t.Fatalf("glob %s: %v", root, err)
	}
	return files
}

// TestAttachChatContentOff：默认 off，什么都不写。
func TestAttachChatContentOff(t *testing.T) {
	initTestTelemetryWithContent(t, "")
	root := useTestContentStore(t)

	_, span := StartChat(context.Background(), "gpt-x", "openai")
	AttachChatContent(span, testChatContent())
	for _, k := range contentAttrKeys() {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("off 模式不该写 %s（= %v）", k, v)
		}
	}
	span.End()
	if files := artifactFiles(t, root); len(files) != 0 {
		t.Errorf("off 模式不该落 artifact 文件，却落了 %v", files)
	}
}

// TestAttachChatContentFull：full 模式内联 4 个属性，不碰 artifact store。
func TestAttachChatContentFull(t *testing.T) {
	initTestTelemetryWithContent(t, "full")
	root := useTestContentStore(t)

	cc := testChatContent()
	_, span := StartChat(context.Background(), "gpt-x", "openai")
	AttachChatContent(span, cc)

	for k, want := range map[string]string{
		AttrInputMessages:      cc.InputMessages,
		AttrOutputMessages:     cc.OutputMessages,
		AttrSystemInstructions: cc.SystemInstructions,
		AttrToolDefinitions:    cc.ToolDefinitions,
	} {
		if got := span.Attrs[k]; got != want {
			t.Errorf("%s = %v, want %q", k, got, want)
		}
	}
	for _, k := range []string{AttrInputMessagesRef, AttrOutputMessagesRef, AttrSystemInstructionsRef, AttrToolDefinitionsRef} {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("full 模式不该写引用属性 %s（= %v）", k, v)
		}
	}
	span.End()
	if files := artifactFiles(t, root); len(files) != 0 {
		t.Errorf("full 模式不该落 artifact 文件，却落了 %v", files)
	}
}

// TestAttachChatContentFullSkipsEmptyParts：空字段（= 该部分不存在）不写属性。
func TestAttachChatContentFullSkipsEmptyParts(t *testing.T) {
	initTestTelemetryWithContent(t, "full")

	_, span := StartChat(context.Background(), "gpt-x", "openai")
	AttachChatContent(span, ChatContent{InputMessages: "only input"})
	if got := span.Attrs[AttrInputMessages]; got != "only input" {
		t.Errorf("%s = %v, want only input", AttrInputMessages, got)
	}
	for _, k := range []string{AttrOutputMessages, AttrSystemInstructions, AttrToolDefinitions} {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("空字段不该写 %s（= %v）", k, v)
		}
	}
	span.End()
}

// TestAttachChatContentRef：ref 模式只写 artifact://<ID>，正文落 artifact store 且可读回。
func TestAttachChatContentRef(t *testing.T) {
	initTestTelemetryWithContent(t, "ref")
	root := useTestContentStore(t)

	cc := testChatContent()
	_, span := StartChat(context.Background(), "gpt-x", "openai")
	AttachChatContent(span, cc)

	st := artifact.NewStore(root)
	for attr, want := range map[string]struct{ body, kind string }{
		AttrInputMessagesRef:      {cc.InputMessages, "chat-input-messages"},
		AttrOutputMessagesRef:     {cc.OutputMessages, "chat-output-messages"},
		AttrSystemInstructionsRef: {cc.SystemInstructions, "chat-system-instructions"},
		AttrToolDefinitionsRef:    {cc.ToolDefinitions, "chat-tool-definitions"},
	} {
		uri, ok := span.Attrs[attr].(string)
		if !ok {
			t.Fatalf("ref 模式缺 %s（现有 attrs: %v）", attr, span.Attrs)
		}
		if !strings.HasPrefix(uri, "artifact://") {
			t.Errorf("%s = %q, want artifact:// 前缀", attr, uri)
		}
		if strings.Contains(uri, want.body) {
			t.Errorf("%s 的值里出现了明文正文: %q", attr, uri)
		}
		id := strings.TrimPrefix(uri, "artifact://")
		art, err := st.Load("", id)
		if err != nil {
			t.Fatalf("%s 指向的 artifact %s 读不出来: %v", attr, id, err)
		}
		if art.FullText != want.body {
			t.Errorf("artifact %s 的 full_text = %q, want %q", id, art.FullText, want.body)
		}
		if art.Agent != "telemetry" {
			t.Errorf("artifact %s 的 agent = %q, want telemetry", id, art.Agent)
		}
		if art.Task != want.kind {
			t.Errorf("artifact %s 的 task = %q, want %q", id, art.Task, want.kind)
		}
		if art.Summary == "" {
			t.Errorf("artifact %s 的 summary 为空", id)
		}
	}

	// 明文属性一个都不许出现。
	for _, k := range []string{AttrInputMessages, AttrOutputMessages, AttrSystemInstructions, AttrToolDefinitions} {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("ref 模式不该内联明文 %s（= %v）", k, v)
		}
	}
	span.End()

	if files := artifactFiles(t, root); len(files) != 4 {
		t.Errorf("artifact 文件数 = %d, want 4：%v", len(files), files)
	}
}

// TestAttachChatContentRefSkipsWhenArtifactDisabled：artifact kill-switch 打开 →
// 不落盘也不写悬空的 *_ref。
func TestAttachChatContentRefSkipsWhenArtifactDisabled(t *testing.T) {
	initTestTelemetryWithContent(t, "ref")
	root := useTestContentStore(t)
	t.Setenv("YAGENT_ARTIFACT_DISABLE", "1")

	_, span := StartChat(context.Background(), "gpt-x", "openai")
	AttachChatContent(span, testChatContent())
	for _, k := range contentAttrKeys() {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("artifact 被禁用时不该写 %s（= %v）", k, v)
		}
	}
	span.End()
	if files := artifactFiles(t, root); len(files) != 0 {
		t.Errorf("artifact 被禁用时不该落盘，却落了 %v", files)
	}
}

// TestAttachChatContentRefSkipsWhenStoreNil：store 为 nil 时静默跳过（不 panic）。
func TestAttachChatContentRefSkipsWhenStoreNil(t *testing.T) {
	initTestTelemetryWithContent(t, "ref")
	old := contentStore
	contentStore = func() *artifact.Store { return nil }
	t.Cleanup(func() { contentStore = old })

	_, span := StartChat(context.Background(), "gpt-x", "openai")
	AttachChatContent(span, testChatContent())
	for _, k := range contentAttrKeys() {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("store 为 nil 时不该写 %s（= %v）", k, v)
		}
	}
	span.End()
}

// TestAttachChatContentNilAndEndedSpan：nil span / 已 End 的 span / 非记录态 span 都不写属性、
// 不落盘、不 panic（遥测是旁路观测）。
func TestAttachChatContentNilAndEndedSpan(t *testing.T) {
	initTestTelemetryWithContent(t, "ref")
	root := useTestContentStore(t)

	AttachChatContent(nil, testChatContent()) // 不得 panic

	_, span := StartChat(context.Background(), "gpt-x", "openai")
	span.End()
	AttachChatContent(span, testChatContent())
	for _, k := range contentAttrKeys() {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("已 End 的 span 不该被写 %s（= %v）", k, v)
		}
	}
	if files := artifactFiles(t, root); len(files) != 0 {
		t.Errorf("已 End 的 span 不该触发 artifact 落盘，却落了 %v", files)
	}
}
