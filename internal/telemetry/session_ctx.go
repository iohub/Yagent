package telemetry

// session_ctx.go — session_id 走 ctx 下传，供 trace 落盘按 session 分文件。
//
// 为什么走 ctx 而不是给 Start/End 加参数：Start(ctx, name, kind, opts...) 是全仓唯一的
// span 入口，业务侧（director / llm / 工具 / 子 Agent）拿到的都是同一条 ctx 链上的派生
// ctx —— 只要任务入口（internal/app 的 TaskRequest）把 session_id 放到 ctx 上，之后所有
// span（root invoke_agent、chat、execute_tool、子 invoke_agent）在 Start 时都能读到，
// 不需要改任何一层的签名（与 internal/memory/rollout_ctx.go 同构）。
//
// key 用非导出空 struct（照本包 spanKey{} 与 memory.rolloutSessionIDKey 的约定），避免
// 与其他包的 ctx key 冲突。

import "context"

type sessionIDKey struct{}

// WithSessionID 把 session_id 放到 ctx 上，供 tracer.Start 记录进 span（落盘时决定
// trace 文件名 <session_id>.jsonl）。
//
// sessionID 为空时原样返回 ctx（no-op：HTTP 这类没有会话的路径保持旧行为 —— trace 仍按
// 日期命名 <date>.jsonl）；ctx == nil 时也原样返回 nil（nil-safe：取值侧
// SessionIDFrom(nil) 返回空串）。
func WithSessionID(ctx context.Context, sessionID string) context.Context {
	if ctx == nil || sessionID == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionIDKey{}, sessionID)
}

// SessionIDFrom 取回 ctx 上的 session_id；ctx == nil 或未注入时返回空串。
// 空串是常态（未注入 session 的路径、单测里的裸 context.Background()），调用方按
// 「无 session」处理即可。
func SessionIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(sessionIDKey{}).(string)
	return id
}
