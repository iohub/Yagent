// runner.go — ACP 与 yagent 执行体之间唯一的接缝。
//
// 为什么要这条接缝：一轮对话在真进程里要装配 dispatcher、注册消费者、换全局
// publisher、收尾排干；这些在单测里全都不要 —— 测试拿假 Runner 直接往
// Session.HandleEvent 里灌合成事件，就能验完"事件 → session/update"与取消。
package acp

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"yagent/internal/app"
	messaging "yagent/internal/messaging"
	"yagent/internal/supervise"
)

// Runner 跑一轮对话，返回 director 的最终正文（可能为空：正文都经事件流走了）。
type Runner interface {
	Run(ctx context.Context, s *Session, text string) (string, error)
}

// NewAppRunner 把 app.Yagent 包成 ACP 的 Runner。cmd_acp.go 用它装配真进程。
func NewAppRunner(yagent *app.Yagent) Runner {
	return &appRunner{yagent: yagent}
}

type appRunner struct {
	yagent *app.Yagent
}

func (r *appRunner) Run(ctx context.Context, s *Session, text string) (result string, err error) {
	// 每轮一个调度器，容量只有一处定义（根 AGENTS.md 坑 35）。必须用默认构造：
	// 手写 NewMessageDispatcher(100) 就是那个"默认 1000 从来没生效过"的坑。
	dispatcher := messaging.NewDefaultMessageDispatcher()

	// 收尾照抄 internal/http/task_executor.go:43-50：先停调度器（否则消费 goroutine 还会
	// 往 conn 上写），把丢了什么说出来，再排干任务域 —— 不等的话权限回路那条 goroutine
	// 会带着已经结束的轮次继续往 dispatcher 里投响应。
	defer func() {
		dispatcher.Shutdown()
		dispatcher.WarnDropped("acp/turn")
		if leaked := supervise.From(ctx).Drain(5 * time.Second); len(leaked) > 0 {
			slog.Warn("acp 本轮收尾仍有任务级 goroutine 在跑", "leases", supervise.LeaseNames(leaked))
		}
	}()

	publisher := messaging.NewMessagePublisher(dispatcher)

	// 本轮的消费者都自己注册（IntegrateMessaging 只负责换 publisher 的 dispatcher 与
	// 注册 UserConfirmManager）。绝不要在这里注册 TUIConsumer：它读 stdin 写 stdout，
	// 那会直接把 ACP 的 JSON-RPC 通道吃掉。
	dispatcher.RegisterConsumer(s) // 事件 → session/update
	dispatcher.RegisterConsumer(newPermissionConsumer(s, publisher, ctx))

	// 三件套必须调：没有它 publisher 还指着上一轮的 dispatcher（或 nil），事件一条也出不来。
	r.yagent.IntegrateMessaging(dispatcher)

	taskID := fmt.Sprintf("acp-%s-%d", s.id, time.Now().UnixMilli())
	req := app.NewTaskRequest(ctx, taskID).
		WithSessionID(string(s.id)).
		WithProjectDir(s.cwd).
		WithUserMessage(text).
		WithMemory(s.mem)
	return r.yagent.ProcessConversation(req)
}
