package agents

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"yagent/internal/agents/director"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tools"
)

// 委派的「拿到并发槽之后」这一段（P1-B）：
//   - delegate_started / delegate_finished 两条生命周期事件（+ rollout event_msg）
//   - 执行期每 30s 一条 status_update(phase=delegate_running)，且结束后必须停下来
//
// 为什么要有这些：排队期已经有 delegate_queue 心跳，而拿到槽位之后到子 Agent 自己发出
// 第一条 model_info 之间**一条事件都没有** —— 现场那次 725 秒 rollout 空档就是这么来的。
// 心跳与事件都直接构造 directorToolRunner 来测（参数解析、槽位、超时、panic 都在它身上），
// 这样不必起整台 Director。

func shrinkDelegateRunningHeartbeat(t *testing.T, d time.Duration) {
	t.Helper()
	old := delegateRunningHeartbeatInterval
	delegateRunningHeartbeatInterval = d
	t.Cleanup(func() { delegateRunningHeartbeatInterval = old })
}

// delegateRunningStatuses 只挑 status_update 里 phase=delegate_running 的那些。
// 同一个事件名下还有 phase=delegate_queue，按 phase 分派才分得清"在等槽"与"在跑"。
func delegateRunningStatuses(pub *recordingPublisher) []recordedEvent {
	var out []recordedEvent
	for _, ev := range pub.byType(llm.StatusUpdateEventType) {
		if ev.content["phase"] == llm.DelegateRunningProgressPhase {
			out = append(out, ev)
		}
	}
	return out
}

// delegateLifecycleRunner 造一台只够跑一次 delegate_* 调用的 runner（槽位、超时都够用）。
func delegateLifecycleRunner(pub *recordingPublisher, adapter *tools.Adapter) *directorToolRunner {
	agent := &DirectorAgent{
		BaseAgent:              BaseAgent{Publisher: pub},
		surface:                tools.NewSurfaceFromAdapters("test-agent", adapter),
		maxParallelDelegations: 2,
		// 看门狗给足：这里要测的是事件与心跳，不是超时。
		delegateIdleTimeout: 10 * time.Second,
	}
	return newDirectorToolRunner(agent, &director.RunState{MaxSteps: 2})
}

// 两个事件都要发，payload 关键字段要齐：started 的入参侧（delegation_id/agent/tool/args_bytes）
// 与 finished 的出参侧（耗时、结果字节数、failed）。
func TestDelegateStartedAndFinishedEvents(t *testing.T) {
	const argsJSON = `{"task":"do something"}`

	t.Run("success", func(t *testing.T) {
		adapter := tools.NewAdapter("delegate_alpha", "mock delegate",
			func(context.Context, map[string]interface{}) (interface{}, error) {
				// 睡一下：duration_ms 是毫秒粒度，瞬时返回的子 Agent 会算出 0，
				// 而"耗时 > 0"正是这条用例要钉的事实。
				time.Sleep(3 * time.Millisecond)
				return "sub-agent deliverable", nil
			})
		pub := &recordingPublisher{}
		runner := delegateLifecycleRunner(pub, adapter)

		res, err := runner.Call(context.Background(), "delegate_alpha", argsJSON, "call_del_ok")
		if err != nil {
			t.Fatalf("Call err = %v, want nil", err)
		}
		if res == "" {
			t.Fatal("工具结果为空，下面的 result_bytes 断言就没有意义了")
		}

		started := pub.byType(llm.DelegateStartedEventType)
		if len(started) != 1 {
			t.Fatalf("delegate_started = %d 条, want 1（拿到槽位后必须且只发一条）", len(started))
		}
		ev := started[0]
		if ev.from != "director" {
			t.Errorf("started from = %q, want director", ev.from)
		}
		if ev.content["delegation_id"] != "call_del_ok" {
			t.Errorf("started delegation_id = %v, want call_del_ok", ev.content["delegation_id"])
		}
		if ev.content["agent"] != "alpha" {
			t.Errorf("started agent = %v, want alpha（去掉 delegate_ 前缀的目标 Agent 名）", ev.content["agent"])
		}
		if ev.content["tool"] != "delegate_alpha" {
			t.Errorf("started tool = %v, want delegate_alpha", ev.content["tool"])
		}
		if got, ok := ev.content["args_bytes"].(int); !ok || got != len(argsJSON) {
			t.Errorf("started args_bytes = %v(%T), want %d(int)", ev.content["args_bytes"], ev.content["args_bytes"], len(argsJSON))
		}

		finished := pub.byType(llm.DelegateFinishedEventType)
		if len(finished) != 1 {
			t.Fatalf("delegate_finished = %d 条, want 1", len(finished))
		}
		fin := finished[0]
		if fin.from != "director" {
			t.Errorf("finished from = %q, want director", fin.from)
		}
		if fin.content["delegation_id"] != "call_del_ok" || fin.content["agent"] != "alpha" || fin.content["tool"] != "delegate_alpha" {
			t.Errorf("finished 的坐标没与 started 对齐: %v", fin.content)
		}
		if d, ok := fin.content["duration_ms"].(int64); !ok || d <= 0 {
			t.Errorf("finished duration_ms = %v(%T), want >0 的 int64", fin.content["duration_ms"], fin.content["duration_ms"])
		}
		if got, ok := fin.content["result_bytes"].(int); !ok || got != len(res) {
			t.Errorf("finished result_bytes = %v(%T), want %d(int)", fin.content["result_bytes"], fin.content["result_bytes"], len(res))
		}
		if fin.content["failed"] != false {
			t.Errorf("finished failed = %v, want false", fin.content["failed"])
		}
		if fin.content["outcome"] != llm.DelegateOutcomeSuccess {
			t.Errorf("finished outcome = %v, want %q", fin.content["outcome"], llm.DelegateOutcomeSuccess)
		}
		// 桩适配器没有 outcome（没有子 Agent 的 AgentResult）→ 必须如实写"未知"，不能编。
		if fin.content["stop_kind"] != llm.DelegateStopKindUnknown {
			t.Errorf("finished stop_kind = %v, want %q（拿不到就得如实标注）", fin.content["stop_kind"], llm.DelegateStopKindUnknown)
		}
		if fin.content["agent_exit"] != false {
			t.Errorf("finished agent_exit = %v, want false（stop_kind 未知时不许声称是 agent_exit）", fin.content["agent_exit"])
		}
	})

	t.Run("error", func(t *testing.T) {
		adapter := tools.NewAdapter("delegate_alpha", "mock delegate",
			func(context.Context, map[string]interface{}) (interface{}, error) {
				time.Sleep(3 * time.Millisecond) // 同上：让 duration_ms 有毫秒可量
				return nil, context.DeadlineExceeded
			})
		pub := &recordingPublisher{}
		runner := delegateLifecycleRunner(pub, adapter)

		_, err := runner.Call(context.Background(), "delegate_alpha", argsJSON, "call_del_err")
		if err == nil {
			t.Fatal("工具体报错，Call 却成功了")
		}

		finished := pub.byType(llm.DelegateFinishedEventType)
		if len(finished) != 1 {
			t.Fatalf("报错路径 delegate_finished = %d 条, want 1（否则时间线上那一行永远是「在跑」）", len(finished))
		}
		fin := finished[0]
		if fin.content["failed"] != true {
			t.Errorf("finished failed = %v, want true", fin.content["failed"])
		}
		if fin.content["outcome"] != llm.DelegateOutcomeError {
			t.Errorf("finished outcome = %v, want %q", fin.content["outcome"], llm.DelegateOutcomeError)
		}
		if d, ok := fin.content["duration_ms"].(int64); !ok || d <= 0 {
			t.Errorf("finished duration_ms = %v(%T), want >0 的 int64", fin.content["duration_ms"], fin.content["duration_ms"])
		}
		if len(pub.byType(llm.DelegateStartedEventType)) != 1 {
			t.Errorf("报错路径也该有且只有一条 delegate_started")
		}
	})
}

// 执行期心跳：跑着的时候按间隔发 status_update(phase=delegate_running)，结束之后**不再发**。
// 后半条是重点 —— 泄漏的 ticker 会让时间线上那一行永远不结束。
func TestDelegateRunningHeartbeat(t *testing.T) {
	shrinkDelegateRunningHeartbeat(t, 15*time.Millisecond)
	// 同一条事件名下还有 delegate_queue 心跳，这里不该出现它（没排队）。
	shrinkDelegateQueueHeartbeat(t, 5*time.Millisecond)

	release := make(chan struct{})
	adapter := tools.NewAdapter("delegate_alpha", "mock delegate",
		func(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return "ok", nil
		})
	pub := &recordingPublisher{}
	runner := delegateLifecycleRunner(pub, adapter)

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := runner.Call(context.Background(), "delegate_alpha", `{}`, "call_del_hb"); err != nil {
			t.Errorf("Call err = %v", err)
		}
	}()

	// 等心跳跳够两条：判据用"收到几条"而不是墙钟，"跳够了没"由用例自己决定何时放行。
	deadline := time.Now().Add(3 * time.Second)
	for len(delegateRunningStatuses(pub)) < 2 {
		if time.Now().After(deadline) {
			close(release)
			<-done
			t.Fatalf("执行期只发了 %d 条 status_update(phase=delegate_running), want ≥2", len(delegateRunningStatuses(pub)))
		}
		time.Sleep(2 * time.Millisecond)
	}
	close(release)
	<-done

	statuses := delegateRunningStatuses(pub)
	if len(statuses) < 2 {
		t.Fatalf("执行期心跳 = %d 条, want ≥2", len(statuses))
	}
	ev := statuses[0]
	if ev.from != "director" {
		t.Errorf("心跳 from = %q, want director", ev.from)
	}
	if ev.content["agent"] != "alpha" {
		t.Errorf("心跳 agent = %v, want alpha", ev.content["agent"])
	}
	if ev.content["tool"] != "delegate_alpha" {
		t.Errorf("心跳 tool = %v, want delegate_alpha", ev.content["tool"])
	}
	if _, ok := ev.content["running_ms"].(int64); !ok {
		t.Errorf("心跳 running_ms 类型 = %T, want int64", ev.content["running_ms"])
	}
	if got := pub.byType(llm.StatusUpdateEventType); len(got) != len(statuses) {
		t.Errorf("没排队却出现了别的 phase 的 status_update: %d 条 vs running %d 条", len(got), len(statuses))
	}

	// 结束之后不许再发。
	before := len(delegateRunningStatuses(pub))
	time.Sleep(60 * time.Millisecond) // 4× 间隔
	if after := len(delegateRunningStatuses(pub)); after != before {
		t.Errorf("委派结束后心跳还在发：%d → %d 条（停不下来的 ticker 会让时间线永远不结束）", before, after)
	}
}

// panic 展开路径同样要有 delegate_finished（outcome=panic）且心跳必须停掉。
func TestDelegatePanicEmitsFinishedAndStopsHeartbeat(t *testing.T) {
	shrinkDelegateRunningHeartbeat(t, 5*time.Millisecond)

	adapter := tools.NewAdapter("delegate_alpha", "mock delegate",
		func(context.Context, map[string]interface{}) (interface{}, error) {
			panic("boom")
		})
	pub := &recordingPublisher{}
	runner := delegateLifecycleRunner(pub, adapter)

	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Error("工具 panic 被 Call 吞掉了（上层 planner 靠 recover 记账，不许在这里消失）")
			}
		}()
		_, _ = runner.Call(context.Background(), "delegate_alpha", `{}`, "call_del_panic")
	}()

	finished := pub.byType(llm.DelegateFinishedEventType)
	if len(finished) != 1 {
		t.Fatalf("panic 路径 delegate_finished = %d 条, want 1", len(finished))
	}
	if finished[0].content["outcome"] != llm.DelegateOutcomePanic {
		t.Errorf("outcome = %v, want %q", finished[0].content["outcome"], llm.DelegateOutcomePanic)
	}
	if finished[0].content["failed"] != true {
		t.Errorf("failed = %v, want true（panic 不是成功）", finished[0].content["failed"])
	}

	before := len(delegateRunningStatuses(pub))
	time.Sleep(50 * time.Millisecond)
	if after := len(delegateRunningStatuses(pub)); after != before {
		t.Errorf("panic 之后心跳还在发：%d → %d 条（defer 没停住心跳）", before, after)
	}
}

// delegate_total_timeout 的配置面 → 运行值三态解析（与 internal/config 的 validate 配对）。
func TestResolveDelegateTotalTimeout(t *testing.T) {
	if config.DefaultDelegateTotalTimeout != 20*time.Minute {
		t.Fatalf("DefaultDelegateTotalTimeout = %v, want 20m", config.DefaultDelegateTotalTimeout)
	}
	cases := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"没配(0) → 默认 20m", 0, config.DefaultDelegateTotalTimeout},
		{"显式正数 → 用配置值", 7 * time.Minute, 7 * time.Minute},
		{"显式禁用（负值）→ 运行侧折成 0 = 不限", -time.Minute, 0},
	}
	for _, tc := range cases {
		if got := resolveDelegateTotalTimeout(tc.in); got != tc.want {
			t.Errorf("%s: resolveDelegateTotalTimeout(%v) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
	}
}

// 键要从配置一路走到 Director 的字段。这一条钉的是 NewDirectorAgent 里那句赋值 ——
// 漏掉它的表现不是崩溃，是"默认 20m 根本没生效（永远不限）"。
func TestDirectorAgentTakesDelegateTotalTimeoutFromConfig(t *testing.T) {
	gctx := newTestGlobalCtx(t.TempDir())

	for _, arm := range []struct {
		name       string
		configured time.Duration
		want       time.Duration
	}{
		{"没配(0) → 默认 20m", 0, config.DefaultDelegateTotalTimeout},
		{"显式 7m → 用配置值", 7 * time.Minute, 7 * time.Minute},
		{"显式负值 → 禁用（运行侧 0 = 不限）", -time.Minute, 0},
	} {
		t.Run(arm.name, func(t *testing.T) {
			cfg := config.Config{}
			cfg.Agent.DelegateTotalTimeout = arm.configured
			a := newDirectorAgentForTest(gctx, &mockEngine{}, nil, nil, nil, nil, nil, nil, 10, nil, 3, cfg, nil)
			if got := a.delegateTotalTimeout; got != arm.want {
				t.Errorf("配置 %v → director.delegateTotalTimeout = %v, want %v", arm.configured, got, arm.want)
			}
		})
	}
}

// agent_exit 这个布尔位只能来自真实的 StopKind。llm 包不能 import memory（memory 依赖 llm），
// 所以那边写的是字面量副本 —— 这一条就是钉住两份字面量没有漂走的那道守卫。
func TestDelegateFinishedPayloadAgentExitComesFromStopKind(t *testing.T) {
	if got := llm.DelegateFinishedPayload("alpha", "delegate_alpha", "c1", time.Second, 10, llm.DelegateOutcomeSuccess, memory.StopKindAgentExit); got["agent_exit"] != true {
		t.Errorf("stop_kind=%q 时 agent_exit = %v, want true（字面量与 memory.StopKindAgentExit 漂走了？）",
			memory.StopKindAgentExit, got["agent_exit"])
	}
	for _, kind := range []string{memory.StopKindPlainText, memory.StopKindUnaccounted, ""} {
		got := llm.DelegateFinishedPayload("alpha", "delegate_alpha", "c1", time.Second, 10, llm.DelegateOutcomeSuccess, kind)
		if got["agent_exit"] != false {
			t.Errorf("stop_kind=%q 时 agent_exit = %v, want false", kind, got["agent_exit"])
		}
		if kind == "" && got["stop_kind"] != llm.DelegateStopKindUnknown {
			t.Errorf("空 stop_kind 没有被折成 %q: %v", llm.DelegateStopKindUnknown, got["stop_kind"])
		}
	}
}

// rollout 落盘：有 writer 时同样的两条事件要写进 rollout 文件（这是"事后查得到"那一半；
// 现场失败的正是它 —— 725 秒里文件是真空白）。
func TestDelegateLifecycleWritesRolloutEvents(t *testing.T) {
	adapter := tools.NewAdapter("delegate_alpha", "mock delegate",
		func(context.Context, map[string]interface{}) (interface{}, error) { return "ok", nil })
	pub := &recordingPublisher{}
	runner := delegateLifecycleRunner(pub, adapter)

	writer, err := memory.NewRolloutWriter("director", "task-rollout", "proj-rollout")
	if err != nil {
		t.Fatalf("NewRolloutWriter: %v", err)
	}
	runner.rollout = writer

	if _, err := runner.Call(context.Background(), "delegate_alpha", `{}`, "call_del_rollout"); err != nil {
		t.Fatalf("Call err = %v", err)
	}
	path := writer.FilePath()
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Close 之后才能整读：写侧的 bufio 已刷盘。
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 rollout 文件: %v", err)
	}
	raw := string(rawBytes)
	for _, want := range []string{`"type":"delegate_started"`, `"type":"delegate_finished"`, `call_del_rollout`} {
		if !strings.Contains(raw, want) {
			t.Errorf("rollout 文件缺 %s:\n%s", want, raw)
		}
	}
}
