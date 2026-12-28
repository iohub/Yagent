// plan.go — thinklink 的 <thought> 块计划 → ACP 结构化 plan 通知。
//
// 数据源是 Director 每步发布的 thinklink_entry（kind=thought_plan、Source=director，
// 内容就是模型写的那段 <thought> 原文）。解析复用 thinklink.ParseThoughtPlan：TUI /
// plasma lint / 压缩器都用它，这里不再另写一套正则 —— 格式演进只改一处。
//
// 两条发送路径（由 Initialize 协商出来的能力决定）：
//   - client 在 Initialize 里声明了 clientCapabilities.plan → plan_update（带 planId，
//     同一 id 反复全量替换）+ plan_removed（计划被清空时）。两个都还是 SDK 的
//     UNSTABLE 变体，只发给声明过支持的 client。
//   - 否则 → 稳定的 plan 变体（acpsdk.UpdatePlan，全量 entries 数组；协议本身
//     的语义就是"客户端用这一份替换整个计划"）。
//
// 计划是**会话级**状态（跨步、跨轮演进），"上次发了什么"记在 Session 上；
// 事件发送仍走 Agent.sessionUpdate —— 这个文件不碰 conn。
package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/messaging"
	"yagent/internal/thinklink"
)

// sessionPlanID 是本适配器给"这个会话那一份计划"的固定 id。
//
// 固定而不是随机：plan_update / plan_removed 都是按 id 全量替换/删除，同一会话反复发
// 同一个 id 才是在更新那一份计划；每次换新 id 会在 IDE 里堆出一串孤儿计划，旧的那份
// 永远停在过时的状态上。
const sessionPlanID = "yagent-plan"

// planContentFromEvent 判定一条总线事件是不是"Director 的一份计划"，并取出 thought_plan
// 的原文（解析失败/空串交给调用方按空计划处理）。
//
// 判据只认 evt.Source == "director"，**不看** payload 里的 agent 字段：Director 发布
// thinklink_entry 时 payload["agent"] 是 "Director"（首字母大写，给 TUI 显示用），只有
// Source 才是统一的来源标识（director/planner_llm.go、planner_run.go 的 Publish 第三参）。
//
// 子 Agent（Coding / Repo / DevOps / Browser …）也发 thinklink_entry
// （internal/agents/executor.go），但 ACP 里只有一个 plan 展示位 —— 把子 Agent 的计划
// 塞进去会让 IDE 的计划面板在 Director 与子 Agent 之间来回跳，所以一并丢弃。
func planContentFromEvent(evt *messaging.MessageEvent) (string, bool) {
	if evt == nil || string(evt.Type) != "thinklink_entry" {
		return "", false
	}
	if evt.Source != directorAgentName {
		return "", false
	}
	m := contentMap(evt.Content)
	if m == nil {
		return "", false
	}
	// kind 用 thinklink 自己的 String() 而不是字面量 "thought_plan"：这条字符串是
	// 事件协议的一部分，改了这里也要跟着改，写死会静默漏发。
	if stringField(m, "kind") != thinklink.KindThoughtPlan.String() {
		return "", false // user_input 之类的条目不是计划
	}
	return stringField(m, "content"), true
}

// planEntryStatus 把 thinklink 的三态标记映射到 ACP 的 PlanEntryStatus —— 一一对应、
// 没有歧义：[ ] → pending、[>] → in_progress、[x] → completed。认不出来的状态退回
// pending（宁可显示成"还没做"，也不能谎报成已完成）。
func planEntryStatus(s thinklink.PlanStatus) acpsdk.PlanEntryStatus {
	switch s {
	case thinklink.PlanCurrent:
		return acpsdk.PlanEntryStatusInProgress
	case thinklink.PlanDone:
		return acpsdk.PlanEntryStatusCompleted
	default:
		return acpsdk.PlanEntryStatusPending
	}
}

// planEntryPriority 是"哪一条最要紧"的判据。yagent 的 <thought> 格式里没有优先级
// 字段，唯一的结构化信号是状态：所以"进行中"那一条（格式约定一个块内至多一条）
// 标 high，其余一律 medium。不猜 low —— 待办与已完成在一份计划里同等重要，降权
// 只会让 IDE 把还没做的条目排到看不见的地方。
func planEntryPriority(s thinklink.PlanStatus) acpsdk.PlanEntryPriority {
	if s == thinklink.PlanCurrent {
		return acpsdk.PlanEntryPriorityHigh
	}
	return acpsdk.PlanEntryPriorityMedium
}

// planEntries 把 thought_plan 的原文解析成 ACP 的完整 entries 数组。
//
// 返回空（len==0）表示"这一块里没有可用的计划条目"：旧自由 markdown 块、只有
// goal/step 没有 plan 列表的块、以及空文本条目都归到这里 —— 由调用方决定是否要
// 把客户端上那份计划清掉。
func planEntries(content string) []acpsdk.PlanEntry {
	tp := thinklink.ParseThoughtPlan(content)
	if len(tp.Plan) == 0 {
		return nil
	}
	entries := make([]acpsdk.PlanEntry, 0, len(tp.Plan))
	for _, it := range tp.Plan {
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue // 空文本条目在 IDE 里是一个没有内容的空行，直接丢
		}
		entries = append(entries, acpsdk.PlanEntry{
			Content:  text,
			Priority: planEntryPriority(it.Status),
			Status:   planEntryStatus(it.Status),
		})
	}
	return entries
}

// planDigest 是对 entries 的稳定摘要（content / status / priority 用 NUL 分隔后 sha256）。
//
// 用它而不是"存上一份 entries 再逐字段比"：摘要只要一个字符串字段，且 SDK 的
// PlanEntry 以后加字段（比如别的 Meta）也不会影响去重判据 —— 去重只关心"IDE 上
// 看到的计划变没变"。NUL 分隔是为了不让相邻字段的拼接产生歧义。
func planDigest(entries []acpsdk.PlanEntry) string {
	h := sha256.New()
	for _, e := range entries {
		h.Write([]byte(e.Content))
		h.Write([]byte{0})
		h.Write([]byte(e.Status))
		h.Write([]byte{0})
		h.Write([]byte(e.Priority))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// planIDValue 返回本会话的 plan 标识（plan_update / plan_removed 都指向它）。
// 空值兜底成默认 id：测试里裸构造的 Session 没走 newSession。
func (s *Session) planIDValue() acpsdk.PlanId {
	id := s.planID
	if id == "" {
		id = sessionPlanID
	}
	return acpsdk.PlanId(id)
}

// planNotification 是"这条 thinklink_entry 事件要不要发一条 plan 通知"的全部判据。
//
// 它读写 Session 上的计划状态，所以不是纯函数；但除了 s.mu 之外不碰任何东西
// （IO 由 HandleEvent 在释放锁之后走 agent.sessionUpdate），因此 plan_test.go 里
// 拿一个裸 Session 就能表驱动钉住。
//
// 返回 ok=false 表示这条事件不产生任何出站更新（不是计划事件、内容没变、或者没有
// 可清空的计划）。
func (s *Session) planNotification(evt *messaging.MessageEvent) (acpsdk.SessionUpdate, bool) {
	content, ok := planContentFromEvent(evt)
	if !ok {
		return acpsdk.SessionUpdate{}, false
	}
	entries := planEntries(content)

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(entries) == 0 {
		// 这一块里没有可用的计划条目（旧自由 markdown / 只有 goal/step）：把客户端
		// 上那份清掉。之前从没发过就什么都不发 —— 客户端手里本来就没有计划，发一条
		// 删除通知只会让它困惑。
		if !s.planSent {
			return acpsdk.SessionUpdate{}, false
		}
		s.planSent = false
		s.planDigest = ""
		if s.planCapable {
			// plan_removed 是 UNSTABLE 变体，只发给在 Initialize 里声明过
			// clientCapabilities.plan 的 client。
			return acpsdk.SessionUpdate{PlanRemoved: &acpsdk.SessionUpdatePlanRemoved{
				PlanId: s.planIDValue(),
			}}, true
		}
		// 降级路径：稳定 plan 变体的语义是"客户端用这一份全量替换"，空数组即清空。
		// 传空 slice 而不是 nil —— nil 会序列化成 "entries":null，不是 schema 要的数组。
		return acpsdk.UpdatePlan([]acpsdk.PlanEntry{}...), true
	}

	digest := planDigest(entries)
	if s.planSent && digest == s.planDigest {
		// Director 每一步都会把同一份 <thought> 块再发一遍（计划常常没变），
		// 不去重就是 IDE 里刷屏。
		return acpsdk.SessionUpdate{}, false
	}
	s.planSent = true
	s.planDigest = digest

	if s.planCapable {
		return acpsdk.SessionUpdate{PlanUpdate: &acpsdk.SessionPlanUpdate{
			Plan: acpsdk.NewPlanUpdateContentItems(s.planIDValue(), entries),
		}}, true
	}
	return acpsdk.UpdatePlan(entries...), true
}

// handleThinklinkEntry 是 thinklink_entry 事件在 ACP 侧的入口（HandleEvent 分流过来）。
//
// 与 ai_chunk 一样进不了纯函数 eventToUpdate：计划的判据要读会话级状态（发过没有、
// 上次发的是什么、client 支持哪种变体）。状态在 planNotification 里更新（锁内），
// 发送在锁外走 Agent.sessionUpdate —— 全程不持有 s.mu 去碰 conn。
func (s *Session) handleThinklinkEntry(evt *messaging.MessageEvent) {
	update, ok := s.planNotification(evt)
	if !ok {
		return
	}
	if err := s.agent.sessionUpdate(s, update); err != nil {
		slog.Warn("acp: plan session/update 发送失败", "session", string(s.id), "error", err)
	}
}
