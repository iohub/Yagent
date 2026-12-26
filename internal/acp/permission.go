// permission.go — ACP 的权限回路：把 yagent 的 user_help_needed 事件翻成
// session/request_permission 请求，再把用户在 IDE 里点的按钮翻回 user_help_response。
//
// 为什么必须异步：Consume 跑在 dispatcher 的 entryLoop goroutine 上（一条消费者一条），
// 在里面等用户点按钮会把这条消费者后面的事件全部堵住 —— 而 user_help_needed 走的是
// critical 旁路，堵它等于整个任务的交互回路停摆。所以 Consume 只负责起一条具名 goroutine。
//
// 为什么不能注册 TUIConsumer：它读 stdin 写 stdout，而 ACP 的 stdout 是 JSON-RPC 通道。
package acp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/messaging"
	"yagent/internal/supervise"
)

type permissionConsumer struct {
	session   *Session
	publisher *messaging.MessagePublisher
	taskCtx   context.Context
}

func newPermissionConsumer(s *Session, publisher *messaging.MessagePublisher, taskCtx context.Context) *permissionConsumer {
	return &permissionConsumer{session: s, publisher: publisher, taskCtx: taskCtx}
}

// Consume 实现 messaging.MessageConsumer：只认 user_help_needed，且**绝不阻塞**。
func (p *permissionConsumer) Consume(evt *messaging.MessageEvent) error {
	if evt == nil || string(evt.Type) != "user_help_needed" {
		return nil
	}
	content := contentMap(evt.Content)
	if content == nil {
		return nil
	}
	// 具名 goroutine（裸 go 全仓硬禁）。它挂在任务域上：轮次收尾 Drain 会等它退干净。
	supervise.From(p.taskCtx).Go("acp/permission", func(ctx context.Context) {
		p.answer(ctx, content)
	})
	return nil
}

// answer 在 IDE 里问一次，然后把结果投回 dispatcher（配对键 request_id）。
func (p *permissionConsumer) answer(ctx context.Context, content map[string]interface{}) {
	reqID := stringField(content, "request_id")
	question := stringField(content, "question")
	if question == "" {
		question = stringField(content, "reason")
	}

	options, ok := permissionOptions(content)
	if !ok {
		// 这一条在 ACP 里问不出来（input 流没有选项表，或者压根没给 options）：
		// 直接回 cancelled，工具侧的等待立刻返回，而不是挂到用户放弃整轮。
		p.publishResponse(reqID, "", true)
		return
	}

	conn := p.session.agent.connection()
	if conn == nil {
		p.publishResponse(reqID, "", true)
		return
	}

	// 这次 RequestPermission 不拿 sendMu：它阻塞到用户点按钮，拿进程级的锁会把
	// 所有会话的流式更新一起冻住。SDK 的 Connection 自己有一把写锁保证帧不交错。
	resp, err := conn.RequestPermission(ctx, acpsdk.RequestPermissionRequest{
		SessionId: p.session.id,
		ToolCall: acpsdk.ToolCallUpdate{
			ToolCallId: acpsdk.ToolCallId(permissionCallID(reqID)),
			Title:      acpsdk.PatchSet(question),
			Kind:       acpsdk.PatchSet(acpsdk.ToolKindOther),
			Status:     acpsdk.PatchSet(acpsdk.ToolCallStatusPending),
		},
		Options: acpOptions(options),
	})
	if err != nil {
		slog.Warn("acp: request_permission 失败", "session", string(p.session.id), "error", err)
		p.publishResponse(reqID, "", true)
		return
	}
	response, cancelled := permissionOutcome(resp.Outcome, options)
	p.publishResponse(reqID, response, cancelled)
}

// publishResponse 是回投的唯一出口。UserConfirmManager.Consume 认的正是这三个键
// （content 里的 request_id / response / cancelled），配对失败时它是静默的 ——
// 所以 request_id 必须原样带回去。
func (p *permissionConsumer) publishResponse(reqID, response string, cancelled bool) {
	if p.publisher == nil {
		return
	}
	_ = p.publisher.Publish("user_help_response", map[string]interface{}{
		"request_id": reqID,
		"response":   response,
		"cancelled":  cancelled,
	}, "User")
}

// permissionOption 是一条 ACP 权限选项，外加"用户选它时回给 yagent 的 response"。
// 两者分开存：optionId 是协议里给客户端的稳定标识（allow / allow_session / option-0），
// 而 response 是 yagent 自己的词表（allow / allow_session / deny / 选项原文）。
type permissionOption struct {
	id       string
	name     string
	kind     acpsdk.PermissionOptionKind
	response string
}

func (o permissionOption) acp() acpsdk.PermissionOption {
	return acpsdk.PermissionOption{
		OptionId: acpsdk.PermissionOptionId(o.id),
		Name:     o.name,
		Kind:     o.kind,
	}
}

func acpOptions(opts []permissionOption) []acpsdk.PermissionOption {
	out := make([]acpsdk.PermissionOption, 0, len(opts))
	for _, o := range opts {
		out = append(out, o.acp())
	}
	return out
}

// confirmOptions 是 WorkspaceGuard 授权流（content 带 tool_name）的三档。
// response 的取值对上 tools/workspace_guard.go 的判据：allow 放行一次、
// allow_session 记进本会话允许表、deny 走 IsAffirmativeAnswer 的拒绝分支。
func confirmOptions() []permissionOption {
	return []permissionOption{
		{id: "allow", name: "Allow once", kind: acpsdk.PermissionOptionKindAllowOnce, response: "allow"},
		{id: "allow_session", name: "Allow for session", kind: acpsdk.PermissionOptionKindAllowAlways, response: "allow_session"},
		rejectOption,
	}
}

// rejectOption 是每条提问流的兜底出口：没有它，"什么都不同意"就没有选项可选。
var rejectOption = permissionOption{
	id:       "reject",
	name:     "Reject",
	kind:     acpsdk.PermissionOptionKindRejectOnce,
	response: "deny",
}

// permissionOptions 从 user_help_needed 的 content 造出选项表。
// 第二个返回 false = 这一条在 ACP 里问不出来，调用方直接回 cancelled。
//
// 两条流共用这一个入口，判据是 content 里有没有 tool_name（WorkspaceGuard 的授权流）：
//   - 授权流：固定三档（confirmOptions）。
//   - ask_user_for_help：options 逐条翻成 allow_once，再补一条 reject；
//     response 是选项原文（flow_control.go 把 user_response 原样交回模型）。
//     interaction_type=="input" 没有选项表 —— IDE 的权限对话框没有输入框，只能回 cancelled。
func permissionOptions(content map[string]interface{}) ([]permissionOption, bool) {
	if stringField(content, "tool_name") != "" {
		return confirmOptions(), true
	}
	if stringField(content, "interaction_type") == "input" {
		return nil, false
	}
	choices := parseOptionList(content["options"])
	if len(choices) == 0 {
		return nil, false
	}
	opts := make([]permissionOption, 0, len(choices)+1)
	for i, choice := range choices {
		opts = append(opts, permissionOption{
			id:       fmt.Sprintf("option-%d", i),
			name:     choice,
			kind:     acpsdk.PermissionOptionKindAllowOnce,
			response: choice,
		})
	}
	return append(opts, rejectOption), true
}

// parseOptionList 兼容三种形状：[]string（RequestUserHelp 发的）、[]interface{}
// （JSON 反序列化回来的）、以及 "allow / deny" 这样的斜杠串（旧格式）。
func parseOptionList(v interface{}) []string {
	var raw []string
	switch val := v.(type) {
	case []string:
		raw = val
	case []interface{}:
		for _, item := range val {
			if s, ok := item.(string); ok {
				raw = append(raw, s)
			}
		}
	case string:
		raw = strings.Split(val, "/")
	default:
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// permissionOutcome 把客户端的选择映射回 yagent 的词表（纯函数）。
// Selected 落在表外（客户端回了我们没给过的 optionId）按拒绝处理：不猜它的意思。
func permissionOutcome(outcome acpsdk.RequestPermissionOutcome, opts []permissionOption) (response string, cancelled bool) {
	if outcome.Selected != nil {
		selected := string(outcome.Selected.OptionId)
		for _, o := range opts {
			if o.id == selected {
				return o.response, false
			}
		}
		return rejectOption.response, false
	}
	return "", true
}

// permissionCallID 给这次 RequestPermission 造一个 toolCallId：协议要求带一个，
// 而它不是真的工具调用。由 request_id 派生，客户端侧前后对得上同一件事。
func permissionCallID(reqID string) string {
	if reqID == "" {
		return "acp-permission"
	}
	return "acp-permission-" + reqID
}
