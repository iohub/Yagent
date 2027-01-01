package genai

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"yagent/internal/artifact"
	"yagent/internal/telemetry"
)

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

func useTestContentStore(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	st := artifact.NewStore(root)
	old := contentStore
	contentStore = func() *artifact.Store { return st }
	t.Cleanup(func() { contentStore = old })
	return root
}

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

func artifactFiles(t *testing.T, root string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "*", "*.json"))
	if err != nil {
		t.Fatalf("glob %s: %v", root, err)
	}
	return files
}

func TestAttachChatContentOff(t *testing.T) {
	initTestTelemetryWithContent(t, "off")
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

func TestAttachChatContentNilAndEndedSpan(t *testing.T) {
	initTestTelemetryWithContent(t, "ref")
	root := useTestContentStore(t)

	AttachChatContent(nil, testChatContent())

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

func indexedKey(prefix string, i int, suffix string) string {
	return prefix + strconv.Itoa(i) + suffix
}

func TestAttachChatContentIndexedKeys(t *testing.T) {
	initTestTelemetryWithContent(t, "full")

	_, span := StartChat(context.Background(), "gpt-x", "openai")
	AttachChatContent(span, ChatContent{
		PromptRoles:        []string{"system", "user", "tool"},
		PromptContents:     []string{"you are terse", "hello", ""},
		CompletionRoles:    []string{"assistant", "assistant", "assistant"},
		CompletionContents: []string{"hi", "   ", "second reply"},
	})

	for k, want := range map[string]string{
		indexedKey(AttrPromptPrefix, 0, AttrRoleSuffix):        "system",
		indexedKey(AttrPromptPrefix, 0, AttrContentSuffix):     "you are terse",
		indexedKey(AttrPromptPrefix, 1, AttrRoleSuffix):        "user",
		indexedKey(AttrPromptPrefix, 1, AttrContentSuffix):     "hello",
		indexedKey(AttrPromptPrefix, 2, AttrRoleSuffix):        "tool",
		indexedKey(AttrPromptPrefix, 2, AttrContentSuffix):     "",
		indexedKey(AttrCompletionPrefix, 0, AttrRoleSuffix):    "assistant",
		indexedKey(AttrCompletionPrefix, 0, AttrContentSuffix): "hi",
		indexedKey(AttrCompletionPrefix, 2, AttrRoleSuffix):    "assistant",
		indexedKey(AttrCompletionPrefix, 2, AttrContentSuffix): "second reply",
	} {
		got, ok := span.Attrs[k]
		if !ok {
			t.Errorf("full 模式缺 %s（现有 attrs: %v）", k, span.Attrs)
			continue
		}
		if got != want {
			t.Errorf("%s = %v, want %q", k, got, want)
		}
	}
	for _, k := range []string{
		indexedKey(AttrCompletionPrefix, 1, AttrRoleSuffix),
		indexedKey(AttrCompletionPrefix, 1, AttrContentSuffix),
	} {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("空正文的 completion 不该写 %s（= %v）", k, v)
		}
	}
	span.End()
}

func TestAttachChatContentIndexedKeysHiddenInOffAndRef(t *testing.T) {
	cc := ChatContent{
		PromptRoles:        []string{"user"},
		PromptContents:     []string{"hello"},
		CompletionRoles:    []string{"assistant"},
		CompletionContents: []string{"hi"},
	}
	for _, mode := range []string{"off", "ref"} {
		t.Run(mode, func(t *testing.T) {
			initTestTelemetryWithContent(t, mode)
			useTestContentStore(t)

			_, span := StartChat(context.Background(), "gpt-x", "openai")
			AttachChatContent(span, cc)
			for _, k := range []string{
				indexedKey(AttrPromptPrefix, 0, AttrRoleSuffix),
				indexedKey(AttrPromptPrefix, 0, AttrContentSuffix),
				indexedKey(AttrCompletionPrefix, 0, AttrRoleSuffix),
				indexedKey(AttrCompletionPrefix, 0, AttrContentSuffix),
			} {
				if v, ok := span.Attrs[k]; ok {
					t.Errorf("%s 模式不该写 %s（= %v）：正文只在 full 模式内联", mode, k, v)
				}
			}
			span.End()
		})
	}
}

func TestAttachToolCallFull(t *testing.T) {
	initTestTelemetryWithContent(t, "full")

	_, span := StartExecuteTool(context.Background(), "read_file")
	AttachToolCall(span, ToolCallContent{
		ID:        "call_1",
		Arguments: `{"target_file":"main.go"}`,
		Result:    "package main",
	})
	for k, want := range map[string]string{
		AttrToolCallID:        "call_1",
		AttrToolCallArguments: `{"target_file":"main.go"}`,
		AttrToolCallResult:    "package main",
	} {
		if got := span.Attrs[k]; got != want {
			t.Errorf("%s = %v, want %q", k, got, want)
		}
	}
	span.End()
}

func TestAttachToolCallSkipsEmptyFields(t *testing.T) {
	initTestTelemetryWithContent(t, "full")

	_, span := StartExecuteTool(context.Background(), "read_file")
	AttachToolCall(span, ToolCallContent{ID: "  ", Arguments: "", Result: ""})
	for _, k := range []string{AttrToolCallID, AttrToolCallArguments, AttrToolCallResult} {
		if v, ok := span.Attrs[k]; ok {
			t.Errorf("空字段不该写 %s（= %v）", k, v)
		}
	}
	span.End()
}

func TestAttachToolCallTruncates(t *testing.T) {
	initTestTelemetryWithContent(t, "full")

	long := strings.Repeat("中", toolCallContentMaxRunes+500)
	_, span := StartExecuteTool(context.Background(), "run_bash")
	AttachToolCall(span, ToolCallContent{ID: "call_long", Arguments: long, Result: long})

	got, _ := span.Attrs[AttrToolCallResult].(string)
	if !strings.HasSuffix(got, toolCallTruncatedSuffix) {
		t.Errorf("超长 result 没加截断后缀: %q…", got[max(0, len(got)-20):])
	}
	if n := utf8.RuneCountInString(strings.TrimSuffix(got, toolCallTruncatedSuffix)); n != toolCallContentMaxRunes {
		t.Errorf("截断后正文 = %d 个 rune, want %d", n, toolCallContentMaxRunes)
	}
	if !utf8.ValidString(got) {
		t.Error("截断切坏了 UTF-8")
	}
	if args, _ := span.Attrs[AttrToolCallArguments].(string); !strings.HasSuffix(args, toolCallTruncatedSuffix) {
		t.Errorf("超长 arguments 没加截断后缀")
	}
	_, short := StartExecuteTool(context.Background(), "read_file")
	AttachToolCall(short, ToolCallContent{ID: "call_short", Result: "ok"})
	if got := short.Attrs[AttrToolCallResult]; got != "ok" {
		t.Errorf("未超限的 result = %v, want ok", got)
	}
	span.End()
	short.End()
}

func TestAttachToolCallSkippedUnlessFull(t *testing.T) {
	for _, mode := range []string{"off", "ref"} {
		t.Run(mode, func(t *testing.T) {
			initTestTelemetryWithContent(t, mode)
			_, span := StartExecuteTool(context.Background(), "read_file")
			AttachToolCall(span, ToolCallContent{ID: "call_1", Arguments: `{"a":1}`, Result: "body"})
			for _, k := range []string{AttrToolCallID, AttrToolCallArguments, AttrToolCallResult} {
				if v, ok := span.Attrs[k]; ok {
					t.Errorf("%s 模式不该写 %s（= %v）", mode, k, v)
				}
			}
			span.End()
		})
	}
}
