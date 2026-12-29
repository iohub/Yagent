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

// TestAttachChatContentOff：off 是显式降级档（默认已是 full），什么都不写。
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

// indexedKey 拼出断言用的扁平数组键（与实现同源，避免测试里手写 gen_ai.* 字面量）。
func indexedKey(prefix string, i int, suffix string) string {
	return prefix + strconv.Itoa(i) + suffix
}

// TestAttachChatContentIndexedKeys：full 模式写 prompt.N.role/.content 与
// completion.N.role/.content —— agx（agx-tui）读的就是这组扁平键。
// 钉三件事：下标成对对齐、prompt 空正文照样占位（不吃掉后面的下标）、
// completion 空正文整条跳过（不凭空多出一个空步）。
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
	// 空正文的 completion（下标 1）整条不写。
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

// TestAttachChatContentIndexedKeysHiddenInOffAndRef：扁平数组键与整段 JSON 属性同一档
// 隐私口径 —— off / ref 一个都不写（ref 只留 artifact 引用）。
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

// TestAttachToolCallFull：full 模式写工具调用三件套（agx 靠它们在同一个 span 里成对
// 渲染 tool_use + tool_result）。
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

// TestAttachToolCallSkipsEmptyFields：空值不写（空 result 会让查看器多渲染一个空的
// tool_result 步），id 只有空白也按空处理。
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

// TestAttachToolCallTruncates：超长正文按 rune 截断到 2000 并加后缀（不切坏 UTF-8）。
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
	// 截断同样适用于 arguments。
	if args, _ := span.Attrs[AttrToolCallArguments].(string); !strings.HasSuffix(args, toolCallTruncatedSuffix) {
		t.Errorf("超长 arguments 没加截断后缀")
	}
	// 没超限的正文原样落（不加后缀）。
	_, short := StartExecuteTool(context.Background(), "read_file")
	AttachToolCall(short, ToolCallContent{ID: "call_short", Result: "ok"})
	if got := short.Attrs[AttrToolCallResult]; got != "ok" {
		t.Errorf("未超限的 result = %v, want ok", got)
	}
	span.End()
	short.End()
}

// TestAttachToolCallSkippedUnlessFull：off / ref 不写工具参数与结果（它们是业务正文）。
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
