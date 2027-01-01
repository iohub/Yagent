package compression

import (
	"context"
	"errors"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/tokenutil"
)

func hugePrefixMessages() []llm.Message {
	msgs := make([]llm.Message, 0, 14)
	body := strings.Repeat("x", 120)
	for i := 0; i < 12; i++ {
		msgs = append(msgs, llm.Message{Role: llm.RoleTool, ToolName: "read_file", Content: body, ToolCallID: "id"})
	}
	msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: "new"})
	msgs = append(msgs, llm.Message{Role: llm.RoleTool, ToolName: "run_bash", Content: "fresh output", ToolCallID: "id2"})
	return msgs
}

func TestPrefixTotalUsesMeasurement(t *testing.T) {
	msgs := hugePrefixMessages()
	sent := 2

	base := int64(500000)

	got := Prefix{Tokens: base, Len: sent}.Total(msgs)
	want := int(base) + EstimateMessagesTokens(msgs[sent:])
	if got != want {
		t.Errorf("Total = %d, want 计量 %d + 未计量部分 %d = %d",
			got, base, EstimateMessagesTokens(msgs[sent:]), want)
	}

	shuffled := hugePrefixMessages()
	shuffled[0].Content = strings.Repeat("y", 200)
	shuffled[1].Content = strings.Repeat("z", 60000)
	if got2 := (Prefix{Tokens: base, Len: sent}).Total(shuffled); got2 != got {
		t.Errorf("改动已计量段的内容后 Total 从 %d 变 %d, want 不变（那段还在被本地重算）", got, got2)
	}
}

func TestPrefixTotalFallsBack(t *testing.T) {
	msgs := hugePrefixMessages()
	local := EstimateMessagesTokens(msgs)

	cases := []struct {
		name   string
		prefix Prefix
	}{
		{"没有计量（Tokens=0）", Prefix{}},
		{"网关报了 0（Tokens=0 但 Len 有值）", Prefix{Tokens: 0, Len: 2}},
		{"还没跑过任何一步（Len=0）", Prefix{Tokens: 5000, Len: 0}},
		{"列表被压缩重写变短了（Len 越界）", Prefix{Tokens: 5000, Len: len(msgs) + 1}},
		{"负数计量", Prefix{Tokens: -5, Len: 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.prefix.Total(msgs); got != local {
				t.Errorf("Total = %d, want 回落全量本地估算 %d", got, local)
			}
		})
	}

	for _, tc := range cases {
		if tc.prefix.usable(msgs) {
			t.Errorf("%s：usable=true 但 Total 走的是回落分支", tc.name)
		}
	}
	if !(Prefix{Tokens: 10, Len: 1}).usable(msgs) {
		t.Error("可用计量被判成不可用")
	}
}

func TestPrefixTotalCountsReasoningAndArgs(t *testing.T) {
	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "counted already"},
		{Role: llm.RoleAssistant, Content: "fresh",
			Reasoning: strings.Repeat("thought ", 50),
			ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.FunctionCall{Name: "read_file", Arguments: strings.Repeat(`{"p":"a"}`, 40)}}}},
	}
	got := Prefix{Tokens: 1000, Len: 1}.Total(msgs)
	want := 1000 + tokenutil.EstimateTokens("fresh") +
		tokenutil.EstimateTokens(msgs[1].Reasoning) +
		tokenutil.EstimateTokens(msgs[1].ToolCalls[0].Function.Arguments)
	if got != want {
		t.Errorf("Total = %d, want %d（Reasoning 或 ToolCalls 参数没算进未计量部分）", got, want)
	}
}

func TestPrefixRefresh(t *testing.T) {
	usage := &llm.TokenUsage{TotalInputTokens: 4000}
	withUsage := &llm.Response{Usage: usage}
	failCases := []struct {
		name string
		err  error
	}{
		{"调用失败保留旧基数", errors.New("http 500")},
		{"ctx 超时也保留旧基数", context.DeadlineExceeded},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			old := Prefix{Tokens: 4000, Len: 3}
			if got := old.Refresh(withUsage, tc.err, 9); got != old {
				t.Errorf("Refresh = %+v, want 原样保留 %+v", got, old)
			}
		})
	}

	for _, tc := range []struct {
		name string
		resp *llm.Response
	}{
		{"网关没报 usage", &llm.Response{}},
		{"报了 0", &llm.Response{Usage: &llm.TokenUsage{TotalInputTokens: 0}}},
		{"resp 为 nil", nil},
	} {
		t.Run("作废："+tc.name, func(t *testing.T) {
			if got := (Prefix{Tokens: 4000, Len: 3}).Refresh(tc.resp, nil, 9); got != (Prefix{}) {
				t.Errorf("Refresh = %+v, want 作废（回落到本地估算）", got)
			}
		})
	}

	if got := (Prefix{Tokens: 4000, Len: 3, LastInput: 4000}).Refresh(&llm.Response{}, nil, 9); got != (Prefix{LastInput: 4000}) {
		t.Errorf("Refresh = %+v, want 只保留 LastInput floor（Tokens/Len 置零）", got)
	}
	old := Prefix{Tokens: 4000, Len: 3, LastInput: 4000}
	if got := old.Refresh(withUsage, errors.New("http 500"), 9); got != old {
		t.Errorf("Refresh = %+v, want 原样保留 %+v", got, old)
	}

	if got := (Prefix{Tokens: 1, Len: 1}).Refresh(withUsage, nil, 9); got != (Prefix{Tokens: 4000, Len: 9, LastInput: 4000}) {
		t.Errorf("Refresh = %+v, want {Tokens:4000, Len:9, LastInput:4000}", got)
	}
}

func TestPrefixLastInputFloor(t *testing.T) {
	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "system"},
		{Role: llm.RoleUser, Content: "task"},
	}
	local := EstimateMessagesTokens(msgs)

	floor := Prefix{LastInput: 200000}
	if floor.Total(msgs) != local {
		t.Errorf("Total 语义被改了：= %d, want 本地估算 %d（floor 只进判定）", floor.Total(msgs), local)
	}
	if floor.Effective(msgs) != 200000 {
		t.Errorf("Effective = %d, want floor 200000", floor.Effective(msgs))
	}
	if !OverThreshold(msgs, floor, 180000) {
		t.Error("OverThreshold(floor 200000, 阈值 180000) = false，floor 没生效（超阈被本地估算放行）")
	}
	if OverThreshold(msgs, Prefix{}, 180000) {
		t.Error("没有 floor 时不该超阈（夹具的本地估算必须远小于阈值）")
	}
	usable := Prefix{Tokens: 300000, Len: 1, LastInput: 200000}
	if usable.Effective(msgs) != usable.Total(msgs) {
		t.Errorf("Effective = %d, want Total %d（floor 比 Total 小时不参与）", usable.Effective(msgs), usable.Total(msgs))
	}
}

func TestTruncateGateUsesMeasurement(t *testing.T) {
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "system"},
		{Role: llm.RoleUser, Content: "task"},
	}
	big := strings.Repeat("x", 4000)

	messages = append(messages,
		llm.Message{Role: llm.RoleAssistant, Content: "call"},
		llm.Message{Role: llm.RoleTool, ToolName: "read_file", Content: big, ToolCallID: "c1"})

	localOnly := EstimateMessagesTokens(messages)
	threshold := localOnly + 100
	if (Prefix{}).Total(messages) > threshold {
		t.Fatalf("夹具本地口径 = %d, want ≤ 阈值 %d（本地口径都不超的话，两个口径就没差别了）", localOnly, threshold)
	}
	if (Prefix{Tokens: 5000, Len: 2}).Total(messages) <= threshold {
		t.Fatalf("计量口径 = %d, want > 阈值 %d（5000 的基数没能把判定顶过去）",
			(Prefix{Tokens: 5000, Len: 2}).Total(messages), threshold)
	}

	if _, stats := TruncateToolResultsToBudget(messages, Prefix{}, threshold, 8); stats != nil {
		t.Errorf("无计量时不该触发第一档，却拿到 stats %+v", stats)
	}

	_, stats := TruncateToolResultsToBudget(messages, Prefix{Tokens: 5000, Len: 2}, threshold, 8)
	if stats == nil {
		t.Fatal("有计量时第一档没被触发 —— 入口判定没走计量口径")
	}
	if stats.OriginalTokens != localOnly {
		t.Errorf("stats.OriginalTokens = %d, want 本地口径 %d（provider 基数混进了面板数字）",
			stats.OriginalTokens, localOnly)
	}
	if stats.TruncatedCount == 0 {
		t.Error("触发了却一条都没截")
	}
}
