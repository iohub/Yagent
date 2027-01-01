package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

//

func decodeParams(t *testing.T, raw string) map[string]interface{} {
	t.Helper()
	var params map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		t.Fatalf("fixture 不是合法 JSON: %q (%v)", raw, err)
	}
	return params
}

func TestFlowControl_MissingReason_DistinctMessage(t *testing.T) {
	tool := NewFlowControlTool(t.TempDir())
	cases := map[string]map[string]interface{}{
		"空参数表":    {},
		"显式 null": decodeParams(t, `{"reason":null}`),
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := tool.ExecuteAgentExit(context.Background(), params); err == nil {
				t.Fatal("缺少 reason 却成功了")
			} else {
				msg := err.Error()
				if !strings.Contains(msg, "agent_exit") {
					t.Errorf("错误里看不到真实工具名: %q", msg)
				}
				if strings.Contains(msg, "executeFinish") {
					t.Errorf("旧方法名标签残留: %q", msg)
				}
				if !strings.Contains(msg, "missing") {
					t.Errorf("want 指向\"参数没给\", got %q", msg)
				}
				if strings.Contains(msg, "must be a string") {
					t.Errorf("键缺失被报成了类型错误: %q", msg)
				}
			}
		})
	}
}

func TestFlowControl_WrongType_DistinctMessage(t *testing.T) {
	params := decodeParams(t, `{"reason":123}`)
	if _, err := NewFlowControlTool(t.TempDir()).ExecuteAgentExit(context.Background(), params); err == nil {
		t.Fatal("reason 不是 string 却成功了")
	} else {
		msg := err.Error()
		if !strings.Contains(msg, "must be a string") {
			t.Errorf("want 指向类型错误, got %q", msg)
		}
		if !strings.Contains(msg, "float64") {
			t.Errorf("错误里没给出实际类型名: %q", msg)
		}
		if !strings.Contains(msg, "agent_exit") || strings.Contains(msg, "executeFinish") {
			t.Errorf("工具名标签不对: %q", msg)
		}
		if strings.Contains(msg, "missing") {
			t.Errorf("类型错误被报成了缺参数: %q", msg)
		}
	}
}

func TestFlowControl_ValidReason_Succeeds(t *testing.T) {
	got, err := NewFlowControlTool(t.TempDir()).ExecuteAgentExit(context.Background(), map[string]interface{}{"reason": "done"})
	if err != nil {
		t.Fatalf("got err = %v", err)
	}
	result, ok := got.(map[string]interface{})
	if !ok {
		t.Fatalf("返回值 = %T, want map", got)
	}
	if result["finished"] != true {
		t.Errorf(`result["finished"] = %v, want true`, result["finished"])
	}
	if result["reason"] != "done" {
		t.Errorf(`result["reason"] = %v, want "done"`, result["reason"])
	}
}

func TestAgentExit_HandoffAndBlueprint_EchoedUnchanged(t *testing.T) {
	handoff := map[string]interface{}{
		"conclusion": "fixed it",
		"facts":      []interface{}{map[string]interface{}{"claim": "a", "where": "f.go:1"}},
		"status":     "ok",
	}
	blueprint := []interface{}{
		map[string]interface{}{"section": "modules", "module": "internal/tools", "claim": "x"},
	}
	params := map[string]interface{}{"reason": "done", "handoff": handoff, "blueprint": blueprint}

	got, err := NewFlowControlTool(t.TempDir()).ExecuteAgentExit(context.Background(), params)
	if err != nil {
		t.Fatalf("got err = %v", err)
	}
	result := got.(map[string]interface{})
	if !reflect.DeepEqual(result["handoff"], handoff) {
		t.Errorf("handoff 被改写了: %v", result["handoff"])
	}
	if !reflect.DeepEqual(result["blueprint"], blueprint) {
		t.Errorf("blueprint 被改写了: %v", result["blueprint"])
	}
	if result["reason"] != "done" {
		t.Errorf("reason = %v", result["reason"])
	}

	empty, err := NewFlowControlTool(t.TempDir()).ExecuteAgentExit(context.Background(), map[string]interface{}{"reason": "done"})
	if err != nil {
		t.Fatalf("got err = %v", err)
	}
	if _, ok := empty.(map[string]interface{})["handoff"]; ok {
		t.Error("没给 handoff 却回显了空值")
	}
}

func TestAgentExit_NullArguments_ProduceDiagnosableMessage(t *testing.T) {
	a := NewAdapter("agent_exit", "exit fixture", NewFlowControlTool(t.TempDir()).ExecuteAgentExit)
	_, err := a.Call(context.Background(), "null")
	if err == nil {
		t.Fatal("arguments 是 null 却成功了")
	}
	msg := err.Error()
	if !strings.Contains(msg, "agent_exit") || !strings.Contains(msg, "missing") {
		t.Errorf("msg = %q, want 同时含真实工具名与 missing", msg)
	}
	if strings.Contains(msg, "must be a string") {
		t.Errorf("msg = %q, want 不把\"参数整个丢了\"报成类型错误", msg)
	}
}

func TestFlowControl_ReasonTooLong_Rejected(t *testing.T) {
	tool := NewFlowControlTool(t.TempDir())
	if _, err := tool.ExecuteAgentExit(context.Background(), map[string]interface{}{
		"reason": strings.Repeat("中", maxAgentExitReasonRunes),
	}); err != nil {
		t.Fatalf("恰好 %d rune 的 reason 被拒了: %v", maxAgentExitReasonRunes, err)
	}

	_, err := tool.ExecuteAgentExit(context.Background(), map[string]interface{}{
		"reason": strings.Repeat("中", maxAgentExitReasonRunes+1),
	})
	if err == nil {
		t.Fatal("超过上限的 reason 却成功了")
	}
	msg := err.Error()
	if !strings.Contains(msg, "agent_exit") {
		t.Errorf("错误里看不到真实工具名: %q", msg)
	}
	if !strings.Contains(msg, "assistant message") {
		t.Errorf("错误文案没说正文该放哪: %q", msg)
	}
	if strings.Contains(msg, "executeFinish") {
		t.Errorf("旧方法名标签残留: %q", msg)
	}
}

func TestAskUserForHelp_UsesRealToolName(t *testing.T) {
	if _, err := NewFlowControlTool(t.TempDir()).ExecuteAskUserForHelp(context.Background(), map[string]interface{}{}); err == nil {
		t.Fatal("缺 reason 却成功了")
	} else {
		msg := err.Error()
		if !strings.Contains(msg, "ask_user_for_help") || strings.Contains(msg, "executeAskUserForHelp") {
			t.Errorf("工具名标签不对: %q", msg)
		}
	}
}
