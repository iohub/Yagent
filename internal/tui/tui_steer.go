package tui

// tui_steer.go — 运行中提交 = 投递 steering。
//
// 任务跑着的时候输入框一直可以打字（见 tui_tasks.go 的 submitFromEditor 头注），此前
// 敲下去按提交是**静默丢弃**的：用户以为改了向，其实什么都没有发生。现在同样这个动作
// 走 internal/steering：把文本 Post 到任务 ctx 上的邮箱，执行侧（Director 的 planner 主循环
// 与子 Agent 的 RunAgentLoop）在下一个 step 边界把它注入成一条 user 消息。
//
// 邮箱只挂在 http.NewTaskContext 建的 ctx 上（与暂停闸门同一个装配点）。绕过它建出来的
// 任务没有邮箱 —— 那种情况下必须给出可见的错误，不能假装投递成功。

import (
	"time"

	"yagent/internal/messaging"
	"yagent/internal/steering"
)

// postSteer 把运行中提交的文本投递给当前任务的 steering 邮箱。
//
// currentTask 为空（任务状态与任务对象短暂不同步）按现状安静返回；ctx 上没有邮箱与
// Post 拒绝（空/超长）都要在输入区留下原因。成功后清空输入框、把这条指令写进正文
// （复用 user_message 的盒子渲染：它本来就是用户说的一句话，别为它新造一种渲染），
// 并失效状态栏缓存 —— 状态栏右段以后若要显示待生效条数，靠的就是这里那次失效。
func (m *model) postSteer(taskDesc string) {
	if m.currentTask == nil {
		return
	}
	mb := steering.From(m.currentTask.Context)
	if mb == nil {
		m.errMsg = "当前任务不支持实时转向（任务 ctx 上没有 steering 邮箱）"
		return
	}
	if _, err := mb.Post(taskDesc, "tui"); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.input.SetValue("")
	m.pendingSteerCount++
	m.invalidateFooterCache()
	m.logEntries = append(m.logEntries, logEntry{
		timestamp: time.Now(),
		eventType: "user_message",
		content:   taskDesc,
	})
	m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	m.setInfoMsg("已排队 steering，将在下一个 step 生效")
}

// noteSteerInjected 处理执行侧回送的 steer_injected 事件。
//
// 不落日志行：指令原文在提交那一刻就已经在正文里了（postSteer），再落一条等于把同一句话
// 显示两遍；而完全不处理它会落到 formatEventAsEntry 的 default 分支，把 map 打成
// "● steer_injected map[agent:… text:…]" 的噪音。所以只更新瞬时提示行，并把待生效
// 计数减一（下限 0 —— 一条指令可能被 Director 与子 Agent 各回执一次）。
// HTTP / 其它客户端投递的指令也经这条事件让用户看见"已经生效到哪个 Agent"。
func (m *model) noteSteerInjected(ev *messaging.MessageEvent) {
	if m.pendingSteerCount > 0 {
		m.pendingSteerCount--
	}
	agent := ""
	if contentMap, ok := ev.Content.(map[string]interface{}); ok {
		agent = stringFromEventMap(contentMap, "agent")
	}
	if agent == "" {
		agent = ev.From
	}
	if agent == "" {
		m.setInfoMsg("steering 已注入")
		return
	}
	m.setInfoMsg("steering 已注入 " + agent)
}
