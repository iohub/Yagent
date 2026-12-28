package acp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/messaging"
)

// testPlanBlock 是一份合规的 <thought> 块内容。形状与 planner_llm.go 发出来的
// thinklink_entry.content 一致：**不带** <thought> 定界标签（抽块的时候已经剥掉了）。
const testPlanBlock = `goal: 把计划发给 IDE
step: 读完 SDK 类型
reason: 需要确认 plan_update 的确切字段
plan:
- [x] 核对 SDK 类型
- [>] 写 plan.go
- [ ] 补测试
`

// thoughtPlanEvent 造一条 Director 的 thinklink_entry（kind=thought_plan）事件，形状与
// internal/agents/director/planner_llm.go:275 的 Publish 一致：payload 里的 agent 是
// 首字母大写的 "Director"（给 TUI 显示用），真正的来源判据是 Source 字段。
func thoughtPlanEvent(source, content string) *messaging.MessageEvent {
	return messaging.NewMessageEvent("thinklink_entry", map[string]interface{}{
		"id":        "tl_1",
		"kind":      "thought_plan",
		"agent":     "Director",
		"content":   content,
		"timestamp": "2026-01-01T00:00:00Z",
		"step":      1,
	}, source)
}

// planTestSession 造一个只带计划状态的裸 Session：planNotification 除 s.mu 之外不碰
// 任何东西（发送在 HandleEvent 里走 agent.sessionUpdate），所以不需要 conn / Agent。
func planTestSession(capable bool) *Session {
	return &Session{id: "sess_plan", planCapable: capable, planID: sessionPlanID}
}

func TestPlanEntriesMapping(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    []acpsdk.PlanEntry
	}{
		{
			name:    "三态映射与优先级：进行中→high，其余→medium",
			content: testPlanBlock,
			want: []acpsdk.PlanEntry{
				{Content: "核对 SDK 类型", Priority: acpsdk.PlanEntryPriorityMedium, Status: acpsdk.PlanEntryStatusCompleted},
				{Content: "写 plan.go", Priority: acpsdk.PlanEntryPriorityHigh, Status: acpsdk.PlanEntryStatusInProgress},
				{Content: "补测试", Priority: acpsdk.PlanEntryPriorityMedium, Status: acpsdk.PlanEntryStatusPending},
			},
		},
		{
			name:    "只有 goal/step 没有 plan 列表 → 没有条目",
			content: "goal: g\nstep: s\nreason: r\n",
			want:    nil,
		},
		{
			name:    "空内容 → 没有条目",
			content: "",
			want:    nil,
		},
		{
			name:    "空文本条目被丢掉（IDE 里会是一个没有内容的空行）",
			content: "plan:\n- [x] \n- [ ] 有内容\n",
			want: []acpsdk.PlanEntry{
				{Content: "有内容", Priority: acpsdk.PlanEntryPriorityMedium, Status: acpsdk.PlanEntryStatusPending},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := planEntries(tc.content)
			if len(got) != len(tc.want) {
				t.Fatalf("entries 数 = %d，期望 %d（%+v）", len(got), len(tc.want), got)
			}
			for i := range tc.want {
				// PlanEntry 带 Meta（map），结构体不可比较 —— 逐字段比。
				if got[i].Content != tc.want[i].Content ||
					got[i].Status != tc.want[i].Status ||
					got[i].Priority != tc.want[i].Priority {
					t.Errorf("entries[%d] = %+v，期望 %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestPlanNotificationFallsBackToStablePlan(t *testing.T) {
	s := planTestSession(false)
	update, ok := s.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock))
	if !ok {
		t.Fatalf("client 不支持 plan_update 时也该用稳定的 plan 变体发出来")
	}
	if got := updateKind(update); got != "plan" {
		t.Fatalf("update kind = %q，期望 plan（无能力时只能发稳定变体）", got)
	}
	if update.Plan == nil {
		t.Fatalf("plan 变体的 Entries 缺失：%+v", update)
	}
	if len(update.Plan.Entries) != 3 {
		t.Fatalf("entries 数 = %d，期望 3", len(update.Plan.Entries))
	}
	if update.Plan.Entries[1].Status != acpsdk.PlanEntryStatusInProgress {
		t.Errorf("进行中条目 status = %q，期望 in_progress", update.Plan.Entries[1].Status)
	}
	if update.Plan.Entries[1].Priority != acpsdk.PlanEntryPriorityHigh {
		t.Errorf("进行中条目 priority = %q，期望 high", update.Plan.Entries[1].Priority)
	}
}

func TestPlanNotificationPlanUpdateWhenCapable(t *testing.T) {
	s := planTestSession(true)
	update, ok := s.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock))
	if !ok {
		t.Fatalf("client 声明了 plan 能力时应当发 plan_update")
	}
	if got := updateKind(update); got != "plan_update" {
		t.Fatalf("update kind = %q，期望 plan_update", got)
	}
	pu := update.PlanUpdate
	if pu == nil {
		t.Fatalf("PlanUpdate 缺失：%+v", update)
	}
	items := pu.Plan.Items
	if items == nil {
		t.Fatalf("plan_update 必须走 items 变体（markdown 变体是给散装文本用的），实际 %+v", pu.Plan)
	}
	if pu.Plan.Markdown != nil {
		t.Errorf("不该同时带 markdown 变体")
	}
	if items.PlanId != acpsdk.PlanId(sessionPlanID) {
		t.Errorf("planId = %q，期望 %q", items.PlanId, sessionPlanID)
	}
	if items.Type != "items" {
		t.Errorf("content type = %q，期望 items", items.Type)
	}
	if len(items.Entries) != 3 {
		t.Fatalf("entries 数 = %d，期望 3", len(items.Entries))
	}
	if items.Entries[0].Status != acpsdk.PlanEntryStatusCompleted {
		t.Errorf("已完成条目 status = %q，期望 completed", items.Entries[0].Status)
	}
	if items.Entries[2].Status != acpsdk.PlanEntryStatusPending {
		t.Errorf("待处理条目 status = %q，期望 pending", items.Entries[2].Status)
	}
}

func TestPlanNotificationDedup(t *testing.T) {
	for _, capable := range []bool{false, true} {
		s := planTestSession(capable)
		evt := thoughtPlanEvent(directorAgentName, testPlanBlock)
		if _, ok := s.planNotification(evt); !ok {
			t.Fatalf("capable=%v: 第一份计划应当发出去", capable)
		}
		if _, ok := s.planNotification(evt); ok {
			t.Errorf("capable=%v: 同一份计划重复到达应当被去重", capable)
		}
		// 计划变了（一条从进行中变成已完成）→ 必须重新发
		changed := strings.Replace(testPlanBlock, "- [>] 写 plan.go", "- [x] 写 plan.go", 1)
		update, ok := s.planNotification(thoughtPlanEvent(directorAgentName, changed))
		if !ok {
			t.Fatalf("capable=%v: 计划变化后应当重新发", capable)
		}
		wantKind := "plan"
		if capable {
			wantKind = "plan_update"
		}
		if got := updateKind(update); got != wantKind {
			t.Errorf("capable=%v: update kind = %q，期望 %q", capable, got, wantKind)
		}
	}
}

func TestPlanNotificationPlanRemoved(t *testing.T) {
	s := planTestSession(true)
	if _, ok := s.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock)); !ok {
		t.Fatalf("先要发出去一份非空计划")
	}
	// 旧自由 markdown 块 / 只有 goal 的块：解析不出 plan 条目 → 客户端上那份要清掉
	update, ok := s.planNotification(thoughtPlanEvent(directorAgentName, "goal: g\nstep: s\nreason: r"))
	if !ok {
		t.Fatalf("计划消失时应当发 plan_removed")
	}
	if got := updateKind(update); got != "plan_removed" {
		t.Fatalf("update kind = %q，期望 plan_removed", got)
	}
	if update.PlanRemoved == nil || update.PlanRemoved.PlanId != acpsdk.PlanId(sessionPlanID) {
		t.Fatalf("plan_removed 的 planId = %+v，期望 %q", update.PlanRemoved, sessionPlanID)
	}
	// 已经清过了：再来一条空计划不该重复发
	if _, ok := s.planNotification(thoughtPlanEvent(directorAgentName, "goal: g")); ok {
		t.Errorf("同一个计划 emptied 第二次不该再发 plan_removed")
	}
	// 清空之后 planSent 复位：下一份新计划照发
	if _, ok := s.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock)); !ok {
		t.Errorf("plan_removed 之后应当能再发一份新计划")
	}
}

func TestPlanNotificationEmptyPlanWithoutPriorPlan(t *testing.T) {
	s := planTestSession(true)
	if _, ok := s.planNotification(thoughtPlanEvent(directorAgentName, "goal: g")); ok {
		t.Errorf("从没给客户端发过计划时不该发 plan_removed（客户端手里本来就没有）")
	}
}

// TestPlanNotificationStableVariantClearsPlan：不支持 plan_removed 的 client 只能用
// 稳定 plan 变体的"全量替换"语义清空 —— 空 entries 数组，不是 null。
func TestPlanNotificationStableVariantClearsPlan(t *testing.T) {
	s := planTestSession(false)
	if _, ok := s.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock)); !ok {
		t.Fatalf("先要发出去一份非空计划")
	}
	update, ok := s.planNotification(thoughtPlanEvent(directorAgentName, "goal: g"))
	if !ok {
		t.Fatalf("计划消失时应当用稳定变体清空（无能力 client 收不了 plan_removed）")
	}
	if got := updateKind(update); got != "plan" {
		t.Fatalf("update kind = %q，期望 plan", got)
	}
	if update.Plan == nil || update.Plan.Entries == nil || len(update.Plan.Entries) != 0 {
		t.Fatalf("清空用的 entries 必须是非 nil 空数组，实际 %+v", update.Plan)
	}
	b, err := json.Marshal(update)
	if err != nil {
		t.Fatalf("marshal 失败: %v", err)
	}
	if !strings.Contains(string(b), `"entries":[]`) {
		t.Errorf("清空计划要序列化成 \"entries\":[]，实际 %s", b)
	}
}

func TestPlanNotificationIgnoresNonDirectorAndNonPlan(t *testing.T) {
	cases := []struct {
		name string
		evt  *messaging.MessageEvent
	}{
		{
			name: "子 Agent 的 thinklink_entry 忽略",
			evt: func() *messaging.MessageEvent {
				e := thoughtPlanEvent("Coding", testPlanBlock)
				e.Content.(map[string]interface{})["agent"] = "Coding"
				return e
			}(),
		},
		{
			name: "payload 的 agent 是大写 Director 也不算数，只看 Source",
			evt:  thoughtPlanEvent("Browser", testPlanBlock),
		},
		{
			name: "kind=user_input 不是计划",
			evt: messaging.NewMessageEvent("thinklink_entry", map[string]interface{}{
				"kind": "user_input", "agent": "Director", "content": testPlanBlock,
			}, directorAgentName),
		},
		{
			name: "无关事件类型忽略",
			evt: messaging.NewMessageEvent("thinking", map[string]interface{}{
				"content": testPlanBlock, "agent": directorAgentName,
			}, directorAgentName),
		},
		{
			name: "payload 不是 map 忽略",
			evt:  messaging.NewMessageEvent("thinklink_entry", testPlanBlock, directorAgentName),
		},
		{
			name: "nil 事件忽略",
			evt:  nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := planTestSession(true)
			if _, ok := s.planNotification(tc.evt); ok {
				t.Errorf("这条事件不该产生任何 plan 更新")
			}
			// 被忽略的事件不能污染状态：之后一份正常计划要能发出来
			if _, ok := s.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock)); !ok {
				t.Errorf("被忽略的事件不该影响随后的正常计划")
			}
		})
	}
}

func TestPlanNotificationSerialization(t *testing.T) {
	marshal := func(t *testing.T, u acpsdk.SessionUpdate) string {
		t.Helper()
		b, err := json.Marshal(u)
		if err != nil {
			t.Fatalf("marshal 失败: %v", err)
		}
		return string(b)
	}

	// plan_update：discriminator + planId + items 三样都要落到 JSON 上
	s := planTestSession(true)
	update, ok := s.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock))
	if !ok {
		t.Fatalf("应当发出一条 plan_update")
	}
	body := marshal(t, update)
	for _, want := range []string{
		`"sessionUpdate":"plan_update"`,
		`"planId":"yagent-plan"`,
		`"type":"items"`,
		`"status":"in_progress"`,
		`"priority":"high"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("plan_update 的 JSON 缺 %s，实际 %s", want, body)
		}
	}

	// plan_removed
	removed, ok := s.planNotification(thoughtPlanEvent(directorAgentName, ""))
	if !ok {
		t.Fatalf("空计划应当发 plan_removed")
	}
	body = marshal(t, removed)
	for _, want := range []string{`"sessionUpdate":"plan_removed"`, `"planId":"yagent-plan"`} {
		if !strings.Contains(body, want) {
			t.Errorf("plan_removed 的 JSON 缺 %s，实际 %s", want, body)
		}
	}

	// 稳定的 plan 变体
	s2 := planTestSession(false)
	stable, ok := s2.planNotification(thoughtPlanEvent(directorAgentName, testPlanBlock))
	if !ok {
		t.Fatalf("应当发出一条 plan")
	}
	body = marshal(t, stable)
	for _, want := range []string{`"sessionUpdate":"plan"`, `"entries":[`} {
		if !strings.Contains(body, want) {
			t.Errorf("plan 的 JSON 缺 %s，实际 %s", want, body)
		}
	}
}

// TestHandleEventThinklinkEntryOverProtocol 走完整协议：Initialize（带/不带 plan 能力）
// → session/new → Session.HandleEvent(thinklink_entry) → client 收到对应的 plan 变体，
// 重复事件被去重、子 Agent 的计划被丢。这是"分流点接上了 + 能力传播到会话"的端到端证据。
func TestHandleEventThinklinkEntryOverProtocol(t *testing.T) {
	cases := []struct {
		name     string
		caps     acpsdk.ClientCapabilities
		wantKind string
	}{
		{
			name:     "client 声明 plan 能力 → plan_update",
			caps:     acpsdk.ClientCapabilities{Plan: &acpsdk.PlanCapabilities{}},
			wantKind: "plan_update",
		},
		{
			name:     "client 未声明 plan 能力 → 降级用稳定的 plan",
			caps:     acpsdk.ClientCapabilities{},
			wantKind: "plan",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 事件在 runner 里喂进去：session/update 是 JSON-RPC 通知，client 的读循环
			// 异步处理，只有 Prompt 的往返才能当同步点（响应回来时，先写的通知已经
			// 按序落地）。直接调 HandleEvent 之后立刻读 client.updates 会读到 0 条。
			evt := thoughtPlanEvent(directorAgentName, testPlanBlock)
			h := newTestHarness(t, fakeRunner{fn: func(_ context.Context, s *Session, _ string) (string, error) {
				s.HandleEvent(evt)
				s.HandleEvent(evt)                                       // 同一份计划：去重
				s.HandleEvent(thoughtPlanEvent("Coding", testPlanBlock)) // 子 Agent：忽略
				return "", nil
			}})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			if _, err := h.conn.Initialize(ctx, acpsdk.InitializeRequest{
				ProtocolVersion:    1,
				ClientCapabilities: tc.caps,
			}); err != nil {
				t.Fatalf("Initialize 失败: %v", err)
			}
			sid := h.newSessionOverProtocol(t, ctx)
			s := h.agent.session(sid)
			if s == nil {
				t.Fatalf("会话 %q 不在会话表里", sid)
			}
			if got := s.planCapable; got != (tc.wantKind == "plan_update") {
				t.Fatalf("会话的 planCapable = %v，期望由 Initialize 的 clientCapabilities.plan 决定", got)
			}

			if _, err := h.conn.Prompt(ctx, acpsdk.PromptRequest{
				SessionId: sid,
				Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock("go")},
			}); err != nil {
				t.Fatalf("Prompt 失败: %v", err)
			}

			updates := h.client.lastUpdates()
			if len(updates) != 1 {
				t.Fatalf("client 收到 %d 条更新，期望 1 条（去重 + 子 Agent 丢弃）", len(updates))
			}
			if got := updateKind(updates[0]); got != tc.wantKind {
				t.Fatalf("update kind = %q，期望 %q", got, tc.wantKind)
			}
			if tc.wantKind == "plan_update" {
				if updates[0].PlanUpdate == nil || updates[0].PlanUpdate.Plan.Items == nil {
					t.Fatalf("plan_update 缺 items 变体：%+v", updates[0])
				}
				if got := updates[0].PlanUpdate.Plan.Items.PlanId; got != acpsdk.PlanId(sessionPlanID) {
					t.Errorf("planId = %q，期望 %q", got, sessionPlanID)
				}
			}
		})
	}
}
