package acp

import (
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
)

func TestPermissionOptionsConfirmFlow(t *testing.T) {
	content := map[string]interface{}{
		"question":   "⚠️ **授权请求** — 工具 `create_file`",
		"options":    "allow / deny",
		"request_id": "req-1",
		"tool_name":  "create_file",
		"reason":     "路径在工作区外",
	}
	opts, ok := permissionOptions(content)
	if !ok {
		t.Fatalf("带 tool_name 的授权流应当给出选项表")
	}
	if len(opts) != 3 {
		t.Fatalf("授权流应当是三档，实际 %d 档：%+v", len(opts), opts)
	}
	want := []struct {
		id       string
		name     string
		kind     acpsdk.PermissionOptionKind
		response string
	}{
		{"allow", "Allow once", acpsdk.PermissionOptionKindAllowOnce, "allow"},
		{"allow_session", "Allow for session", acpsdk.PermissionOptionKindAllowAlways, "allow_session"},
		{"reject", "Reject", acpsdk.PermissionOptionKindRejectOnce, "deny"},
	}
	for i, w := range want {
		got := opts[i]
		if got.id != w.id || got.name != w.name || got.kind != w.kind || got.response != w.response {
			t.Errorf("第 %d 档 = %+v，期望 %+v", i, got, w)
		}
	}
	// 转成协议类型后 optionId 不能丢（客户端回的正是它）
	converted := acpOptions(opts)
	if len(converted) != 3 {
		t.Fatalf("acpOptions 应当一一对应，实际 %d 条", len(converted))
	}
	if converted[1].OptionId != "allow_session" || converted[1].Kind != acpsdk.PermissionOptionKindAllowAlways {
		t.Errorf("第二档转换结果 = %+v", converted[1])
	}
}

func TestPermissionOptionsHelpFlow(t *testing.T) {
	cases := []struct {
		name     string
		content  map[string]interface{}
		wantOK   bool
		wantIDs  []string
		wantResp []string
	}{
		{
			name: "select 选项表转 allow_once + reject",
			content: map[string]interface{}{
				"question":         "用哪个方案？",
				"interaction_type": "select",
				"options":          []string{"方案 A", "方案 B"},
				"request_id":       "req-2",
			},
			wantOK:   true,
			wantIDs:  []string{"option-0", "option-1", "reject"},
			wantResp: []string{"方案 A", "方案 B", "deny"},
		},
		{
			name: "options 是 []interface{}（JSON 反序列化形状）",
			content: map[string]interface{}{
				"interaction_type": "select",
				"options":          []interface{}{"yes", "no"},
			},
			wantOK:   true,
			wantIDs:  []string{"option-0", "option-1", "reject"},
			wantResp: []string{"yes", "no", "deny"},
		},
		{
			name: "options 是斜杠串（旧格式）",
			content: map[string]interface{}{
				"interaction_type": "confirm",
				"options":          "允许 / 拒绝",
			},
			wantOK:   true,
			wantIDs:  []string{"option-0", "option-1", "reject"},
			wantResp: []string{"允许", "拒绝", "deny"},
		},
		{
			name: "input 流问不出来",
			content: map[string]interface{}{
				"interaction_type": "input",
				"options":          []string{"唯一选项"},
			},
			wantOK: false,
		},
		{
			name: "没有 options 问不出来",
			content: map[string]interface{}{
				"interaction_type": "select",
			},
			wantOK: false,
		},
		{
			name: "options 解析后为空问不出来",
			content: map[string]interface{}{
				"interaction_type": "select",
				"options":          " / ",
			},
			wantOK: false,
		},
		{
			name:    "空 content 问不出来",
			content: map[string]interface{}{},
			wantOK:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, ok := permissionOptions(tc.content)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v，期望 %v（opts=%+v）", ok, tc.wantOK, opts)
			}
			if !ok {
				return
			}
			if len(opts) != len(tc.wantIDs) {
				t.Fatalf("选项数 = %d，期望 %d：%+v", len(opts), len(tc.wantIDs), opts)
			}
			for i, o := range opts {
				if o.id != tc.wantIDs[i] {
					t.Errorf("第 %d 档 id = %q，期望 %q", i, o.id, tc.wantIDs[i])
				}
				if o.response != tc.wantResp[i] {
					t.Errorf("第 %d 档 response = %q，期望 %q", i, o.response, tc.wantResp[i])
				}
			}
		})
	}
}

func TestPermissionOutcomeMapping(t *testing.T) {
	confirm := confirmOptions()
	help, ok := permissionOptions(map[string]interface{}{
		"interaction_type": "select",
		"options":          []string{"方案 A", "方案 B"},
	})
	if !ok {
		t.Fatalf("夹具前提不成立：help 流应当有选项表")
	}

	cases := []struct {
		name          string
		outcome       acpsdk.RequestPermissionOutcome
		opts          []permissionOption
		wantResponse  string
		wantCancelled bool
	}{
		{
			name:         "选 allow",
			outcome:      acpsdk.NewRequestPermissionOutcomeSelected("allow"),
			opts:         confirm,
			wantResponse: "allow",
		},
		{
			name:         "选 allow_session",
			outcome:      acpsdk.NewRequestPermissionOutcomeSelected("allow_session"),
			opts:         confirm,
			wantResponse: "allow_session",
		},
		{
			name:         "选 reject 回 deny",
			outcome:      acpsdk.NewRequestPermissionOutcomeSelected("reject"),
			opts:         confirm,
			wantResponse: "deny",
		},
		{
			name:         "提问流选第二项回选项原文",
			outcome:      acpsdk.NewRequestPermissionOutcomeSelected("option-1"),
			opts:         help,
			wantResponse: "方案 B",
		},
		{
			name:         "表外的 optionId 按拒绝处理",
			outcome:      acpsdk.NewRequestPermissionOutcomeSelected("whatever"),
			opts:         confirm,
			wantResponse: "deny",
		},
		{
			name:          "客户端回 cancelled",
			outcome:       acpsdk.NewRequestPermissionOutcomeCancelled(),
			opts:          confirm,
			wantResponse:  "",
			wantCancelled: true,
		},
		{
			name:          "零值 outcome 也是 cancelled",
			outcome:       acpsdk.RequestPermissionOutcome{},
			opts:          confirm,
			wantResponse:  "",
			wantCancelled: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response, cancelled := permissionOutcome(tc.outcome, tc.opts)
			if cancelled != tc.wantCancelled {
				t.Errorf("cancelled = %v，期望 %v", cancelled, tc.wantCancelled)
			}
			if response != tc.wantResponse {
				t.Errorf("response = %q，期望 %q", response, tc.wantResponse)
			}
		})
	}
}

func TestPermissionCallID(t *testing.T) {
	if got := permissionCallID("req-9"); got != "acp-permission-req-9" {
		t.Errorf("permissionCallID(req-9) = %q", got)
	}
	if got := permissionCallID(""); got != "acp-permission" {
		t.Errorf("空 request_id 时 toolCallId = %q，期望 acp-permission", got)
	}
}

func TestParseOptionList(t *testing.T) {
	cases := []struct {
		name string
		in   interface{}
		want []string
	}{
		{"[]string", []string{"a", "b"}, []string{"a", "b"}},
		{"[]interface{}", []interface{}{"a", 1, "b"}, []string{"a", "b"}},
		{"斜杠串", "a / b / ", []string{"a", "b"}},
		{"单串", "only", []string{"only"}},
		{"nil", nil, nil},
		{"其它类型", 42, nil},
		{"全空白", " / ", nil},
	}
	for _, tc := range cases {
		got := parseOptionList(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("%s: 解析结果 = %v，期望 %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: [%d] = %q，期望 %q", tc.name, i, got[i], tc.want[i])
			}
		}
	}
}
