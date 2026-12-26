package tui

import (
	"context"
	"strings"
	"testing"

	"yagent/internal/http"
	"yagent/internal/steering"
)

// 运行中提交不再静默丢弃：文本必须真的进到任务 ctx 上那个 steering 邮箱里
// （执行侧在下一个 step 边界读它），而空闲态的提交路径一个字都不变。
//
// 断言落在邮箱内容 + 输入框 + 正文三处：只断"没报错"会让"什么都没发生"也算通过 ——
// 这正是这条路径改造前的表现。

// runningSteerModel 造一个"任务正在跑、ctx 上挂着真实邮箱"的现场。
func runningSteerModel(t *testing.T) (*model, *steering.Mailbox) {
	t.Helper()
	m := submitTestModel(t)
	ctx, cancel := http.NewTaskContext(0)
	t.Cleanup(cancel)
	m.taskRunning = true
	m.currentTask = &http.Task{ID: "t1", ProjectDir: m.projectDir, Context: ctx}
	mb := steering.From(ctx)
	if mb == nil {
		t.Fatal("夹具失效：NewTaskContext 的 ctx 上没有 steering 邮箱")
	}
	return m, mb
}

func TestSubmitWhileRunningPostsSteering(t *testing.T) {
	m, mb := runningSteerModel(t)
	m.input.SetValue("  别改代码，只做只读分析  ")

	if cmd := m.submitFromEditor(); cmd != nil {
		t.Fatalf("运行中提交返回了 cmd（%T）—— 它不该起新任务，只该投递 steering", cmd)
	}

	msgs := mb.Since(0)
	if len(msgs) != 1 {
		t.Fatalf("邮箱里的 steering 条数 = %d, 要 1", len(msgs))
	}
	if msgs[0].Text != "别改代码，只做只读分析" {
		t.Errorf("邮箱里的文本 = %q, 要 TrimSpace 之后的原文", msgs[0].Text)
	}
	if msgs[0].Source != "tui" {
		t.Errorf("Source = %q, 要 %q", msgs[0].Source, "tui")
	}
	if m.input.Value() != "" {
		t.Errorf("投递成功后输入框还剩 %q", m.input.Value())
	}
	if got := lastUserMessage(m); got != "别改代码，只做只读分析" {
		t.Errorf("正文里的那条 user_message = %q, 要投递的原文", got)
	}
	if !m.taskRunning {
		t.Error("投递 steering 不该把任务状态改成空闲")
	}
	if m.errMsg != "" {
		t.Errorf("errMsg = %q, 成功投递不该留错误", m.errMsg)
	}
	if m.infoMsg == "" {
		t.Error("没有给出'已排队 steering'的瞬时提示")
	}
}

// TestSubmitWhileRunningWithoutMailboxReportsError 钉住"不许假装投递成功"：
// 绕过 http.NewTaskContext 建出来的任务没有邮箱，必须报错并保住输入框里的文本
// （用户还要拿它改一改再发）。
func TestSubmitWhileRunningWithoutMailboxReportsError(t *testing.T) {
	m := submitTestModel(t)
	m.taskRunning = true
	m.currentTask = &http.Task{ID: "bare", ProjectDir: m.projectDir, Context: context.Background()}
	m.input.SetValue("这条投不出去")

	if cmd := m.submitFromEditor(); cmd != nil {
		t.Fatalf("没有邮箱时也产出了 cmd: %T", cmd)
	}
	if m.errMsg == "" {
		t.Fatal("ctx 上没有邮箱却静默通过了 —— 用户会以为转向已经生效")
	}
	if !strings.Contains(m.errMsg, "steering") {
		t.Errorf("errMsg = %q, 要说清是 steering 邮箱的问题", m.errMsg)
	}
	if m.input.Value() != "这条投不出去" {
		t.Errorf("投递失败后输入框被清空成了 %q —— 用户的话被吃掉了", m.input.Value())
	}
	if lastUserMessage(m) != "" {
		t.Error("投递失败不该往正文里写一条 user_message")
	}
}

// TestSubmitWhileRunningEmptyInputIsNoop 空输入仍然是空操作（与改造前一致）。
func TestSubmitWhileRunningEmptyInputIsNoop(t *testing.T) {
	m, mb := runningSteerModel(t)
	m.input.SetValue("   ")

	if cmd := m.submitFromEditor(); cmd != nil {
		t.Fatalf("空输入产出了 cmd: %T", cmd)
	}
	if got := len(mb.Since(0)); got != 0 {
		t.Errorf("空输入往邮箱里塞了 %d 条", got)
	}
	if m.errMsg != "" {
		t.Errorf("空输入不该报错: %q", m.errMsg)
	}
}

// TestSteerInjectedEventDoesNotAppendTranscriptRow 钉住 steer_injected 的 TUI 处理：
// 指令原文在提交那一刻就写过一次（postSteer），执行侧回送的注入事件不得再落一行日志；
// 也不许掉进 formatEventAsEntry 的 default 分支，把 map 打成 "● steer_injected map[...]"。
func TestSteerInjectedEventDoesNotAppendTranscriptRow(t *testing.T) {
	m := chromeTestModel(t, 100, 30)
	before := len(m.logEntries)

	feedEvent(m, buildEvent("steer_injected", "coding", map[string]interface{}{
		"agent": "coding",
		"text":  "只读分析",
	}))

	if len(m.logEntries) != before {
		t.Fatalf("steer_injected 往正文里落了 %d 条日志（应当在提交那一刻就写过一次）",
			len(m.logEntries)-before)
	}
	if m.infoMsg == "" {
		t.Error("steer_injected 没有给出任何可见反馈")
	}
	if !strings.Contains(m.infoMsg, "coding") {
		t.Errorf("infoMsg = %q, 要指出注入到了哪个 Agent", m.infoMsg)
	}
}

// statusBarHas 检查状态栏右段里有没有含 want 的一段（右段才是运行期能挂徽章的地方）。
func statusBarHas(m *model, want string) bool {
	for _, seg := range m.airlineRightSegments() {
		if strings.Contains(seg.text, want) {
			return true
		}
	}
	return false
}

// TestPendingSteeringShowsInStatusBar 钉住待生效计数：投递后状态栏右段出现它，
// 收到注入回执后消失，且重复回执不会把计数压成负数（一条指令可能被 Director 与
// 子 Agent 各回执一次）。
func TestPendingSteeringShowsInStatusBar(t *testing.T) {
	m, _ := runningSteerModel(t)
	m.input.SetValue("改成只读分析")

	if cmd := m.submitFromEditor(); cmd != nil {
		t.Fatalf("运行中提交返回了 cmd: %T", cmd)
	}
	if m.pendingSteerCount != 1 {
		t.Fatalf("待生效计数 = %d, 要 1", m.pendingSteerCount)
	}
	if !statusBarHas(m, "STEER 1") {
		t.Error("状态栏右段没有出现待生效的 steering 段")
	}

	feedEvent(m, buildEvent("steer_injected", "director", map[string]interface{}{
		"agent": "director",
		"text":  "改成只读分析",
	}))
	if m.pendingSteerCount != 0 {
		t.Fatalf("收到回执后计数 = %d, 要 0", m.pendingSteerCount)
	}
	if statusBarHas(m, "STEER") {
		t.Error("回执到了，状态栏仍挂着待生效的 steering 段")
	}

	// 第二条回执（同一条指令被子 Agent 也注入了一次）不许把计数压成负数。
	feedEvent(m, buildEvent("steer_injected", "coding", map[string]interface{}{
		"agent": "coding",
		"text":  "改成只读分析",
	}))
	if m.pendingSteerCount != 0 {
		t.Errorf("多来的回执把计数变成了 %d", m.pendingSteerCount)
	}
}
