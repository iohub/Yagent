package agents

//

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yagent/internal/agents/activity"
	"yagent/internal/agents/director"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/pause"
)

func TestStopKindVocabularyIsTheRolloutContract(t *testing.T) {
	want := map[string]string{
		StopKindPaused:             "paused",
		StopKindCancelled:          "cancelled",
		StopKindIdleTimeout:        "idle_timeout",
		StopKindTotalTimeout:       "total_timeout",
		StopKindMaxSteps:           "max_steps",
		StopKindLLMError:           "llm_error",
		StopKindCircuitBreakerOpen: "circuit_breaker_open",
		StopKindPanic:              "panic",
		StopKindPlainTextReply:     "plain_text",
		StopKindAgentExit:          "agent_exit",
		StopKindUnaccounted:        "unaccounted",
	}
	for got, expected := range want {
		if got != expected {
			t.Errorf("stop kind = %q, want %q（这是 rollout 的 on-disk 契约）", got, expected)
		}
	}
}

func TestClassifyStop_PrefersTheCauseOverTheBareCancel(t *testing.T) {
	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	watched, cancelWatch := activity.WithIdleTimeout(base, activity.Options{
		IdleTimeout:   5 * time.Millisecond,
		CheckInterval: time.Millisecond,
	})
	defer cancelWatch()

	deadline := time.Now().Add(2 * time.Second)
	for watched.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if watched.Err() == nil {
		t.Fatal("夹具失效：activity 监视器没有触发")
	}
	var idleErr *activity.IdleTimeoutError
	if !errors.As(context.Cause(watched), &idleErr) {
		t.Fatalf("context.Cause = %T, want *activity.IdleTimeoutError", context.Cause(watched))
	}

	if got, _ := classifyStop(context.Canceled, watched); got != StopKindIdleTimeout {
		t.Errorf("classifyStop(裸取消, 超时ctx) = %q, want %q（cause 优先级断了）", got, StopKindIdleTimeout)
	}
	if got, _ := classifyStop(nil, watched); got != StopKindIdleTimeout {
		t.Errorf("classifyStop(nil, 超时ctx) = %q, want %q", got, StopKindIdleTimeout)
	}
}

func TestClassifyStop_Table(t *testing.T) {
	canceled, cancelCanceled := context.WithCancel(context.Background())
	cancelCanceled()
	defer cancelCanceled()

	expired, cancelExpired := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancelExpired()
	<-expired.Done()

	live := context.Background()

	cases := []struct {
		name string
		err  error
		ctx  context.Context
		want string
	}{
		{"活着的 ctx 且无错误", nil, live, ""},
		{"真实失败", errors.New("500 upstream"), live, StopKindLLMError},
		{"裸取消", context.Canceled, live, StopKindCancelled},
		{"取消掉的 ctx 且无错误", nil, canceled, StopKindCancelled},
		{"ctx 死了但错误是别的", errors.New("400 bad request"), canceled, StopKindLLMError},
		{"裸 deadline", context.DeadlineExceeded, live, StopKindTotalTimeout},
		{"过期的 ctx", nil, expired, StopKindTotalTimeout},
		{"包了一层的取消", fmt.Errorf("delegate failed: %w", context.Canceled), live, StopKindCancelled},
		{"包了一层的空闲超时", &wrapped{err: &activity.IdleTimeoutError{IdleFor: time.Minute}}, live, StopKindIdleTimeout},
		{"包了一层的总时长超限", &wrapped{err: &activity.TotalTimeoutError{Limit: time.Hour}}, live, StopKindTotalTimeout},
		{"nil ctx 不许 panic", errors.New("boom"), nil, StopKindLLMError},
		{
			"停在闸门上后被取消",
			&pause.AbandonedError{Reason: "/pause", Cause: context.Canceled},
			canceled,
			StopKindPaused,
		},
		{
			"闸门包着裸取消（ctx 还活着）",
			&pause.AbandonedError{Reason: "/pause", Cause: context.Canceled},
			live,
			StopKindPaused,
		},
		{
			"闸门包着空闲超时",
			&pause.AbandonedError{Cause: &activity.IdleTimeoutError{IdleFor: time.Minute, Threshold: time.Minute}},
			live,
			StopKindIdleTimeout,
		},
		{
			"闸门包着 deadline",
			&pause.AbandonedError{Cause: context.DeadlineExceeded},
			live,
			StopKindTotalTimeout,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := classifyStop(tc.err, tc.ctx)
			if got != tc.want {
				t.Errorf("classifyStop(%v, ctx) = %q, want %q", tc.err, got, tc.want)
			}
			theirs := director.StopKindOf(tc.err, tc.ctx)
			wantTheirs := tc.want
			if wantTheirs == "" {
				wantTheirs = StopKindUnaccounted
			}
			if theirs != wantTheirs {
				t.Errorf("两份实现漂移: agents=%q director=%q, want director=%q", got, theirs, wantTheirs)
			}
		})
	}
}

type wrapped struct{ err error }

func (w *wrapped) Error() string { return "wrapped: " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }

func TestStopKindClassifiersAgree(t *testing.T) {
	idleCause := &activity.IdleTimeoutError{IdleFor: time.Minute, Threshold: time.Minute}
	totalCause := &activity.TotalTimeoutError{Limit: time.Hour}

	causeCtx := func(cause error) context.Context {
		ctx, cancel := context.WithCancelCause(context.Background())
		t.Cleanup(func() { cancel(nil) })
		cancel(cause)
		return ctx
	}

	inputs := []struct {
		name string
		err  error
		ctx  context.Context
	}{
		{"裸取消", context.Canceled, context.Background()},
		{"真实失败", errors.New("500"), context.Background()},
		{"deadline", context.DeadlineExceeded, context.Background()},
		{"什么都没有", nil, context.Background()},
		{"cause 是 idle 而 err 是裸取消", context.Canceled, causeCtx(idleCause)},
		{"cause 是 total 而 err 是裸取消", context.Canceled, causeCtx(totalCause)},
		{"cause 是 idle 且 err 为 nil", nil, causeCtx(idleCause)},
		{"cause 就是裸取消（用户按停止）", nil, causeCtx(context.Canceled)},
		{"停在闸门上后被取消", &pause.AbandonedError{Reason: "/pause", Cause: context.Canceled}, context.Background()},
		{"闸门包着空闲超时", &pause.AbandonedError{Cause: idleCause}, context.Background()},
	}
	for _, in := range inputs {
		t.Run(in.name, func(t *testing.T) {
			mine, _ := classifyStop(in.err, in.ctx)
			theirs := director.StopKindOf(in.err, in.ctx)
			if mine == "" {
				if theirs != StopKindUnaccounted {
					t.Fatalf("agents 说没信号时 director 必须说 unaccounted, got %q", theirs)
				}
				return
			}
			if mine != theirs {
				t.Errorf("分类漂移: agents=%q director=%q (err=%v)", mine, theirs, in.err)
			}
		})
	}
}

func TestStopKindTracker_KeepsTheDiagnosableReason(t *testing.T) {
	cause := &activity.IdleTimeoutError{IdleFor: 90 * time.Second, Threshold: 60 * time.Second}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cancel(cause)

	tracker := newStopKindTracker(ctx)
	tracker.record("", context.Canceled)

	if got := tracker.kindOf(); got != StopKindIdleTimeout {
		t.Errorf("kindOf = %q, want %q", got, StopKindIdleTimeout)
	}
	reason := tracker.reasonText("FALLBACK")
	if reason != cause.Error() {
		t.Errorf("reasonText = %q, want the IdleTimeoutError text %q", reason, cause.Error())
	}
	if reason == "context canceled" {
		t.Error("reason 退回了裸取消：恢复侧看不出这是超时而不是用户停止")
	}

	fresh := newStopKindTracker(context.Background())
	if got := fresh.reasonText("FALLBACK"); got != "FALLBACK" {
		t.Errorf("reasonText fallback = %q, want %q", got, "FALLBACK")
	}
}

func TestScanResumeCandidates_ClassifiesEveryStopKind(t *testing.T) {
	projectID := fmt.Sprintf("scan-stopkinds-%d", time.Now().UnixNano())
	dir := filepath.Join(memory.RolloutRootDir(), projectID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	kinds := []string{
		StopKindPaused, StopKindCancelled, StopKindIdleTimeout, StopKindTotalTimeout,
		StopKindMaxSteps, StopKindLLMError, StopKindCircuitBreakerOpen, StopKindPanic,
		StopKindPlainTextReply, StopKindAgentExit, StopKindUnaccounted, "brand_new_kind",
	}
	for i, kind := range kinds {
		name := fmt.Sprintf("scan-%02d", i)
		w, err := memory.NewRolloutWriter(name, "task-"+name, projectID)
		if err != nil || !w.Enabled() {
			t.Skipf("rollout writer unavailable: %v", err)
		}
		cwd, _ := os.Getwd()
		if err := w.WriteSessionMeta(memory.SessionMeta{ID: w.SessionID(), SessionID: w.SessionID(), Cwd: cwd}); err != nil {
			t.Fatalf("write session meta: %v", err)
		}
		items := memory.LLMMessageToResponseItems(llm.Message{Role: llm.RoleUser, Content: "task for " + kind}, w.NextMessageID())
		for _, item := range items {
			if err := w.WriteResponseItem(item); err != nil {
				t.Fatalf("write response item: %v", err)
			}
		}
		w.WriteRunAborted("stop reason "+kind, memory.RunState{Steps: 3, MaxSteps: 10, StopReason: kind})
		if err := w.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	}

	candidates, err := ScanResumeCandidates(dir)
	if err != nil {
		t.Fatalf("ScanResumeCandidates: %v", err)
	}
	if len(candidates) != len(kinds) {
		t.Fatalf("扫到 %d 个候选，写了 %d 个夹具（fixture 或扫描漂移）", len(candidates), len(kinds))
	}
	byKind := map[string]ResumeCandidate{}
	for _, c := range candidates {
		byKind[c.StopKind] = c
	}

	resumable := map[string]bool{StopKindCancelled: true, StopKindPaused: true}
	for _, kind := range kinds {
		c, ok := byKind[kind]
		if !ok {
			t.Errorf("kind %q 没被扫到", kind)
			continue
		}
		wantResumable := resumable[kind]
		if c.Resumable != wantResumable {
			t.Errorf("%q: Resumable = %v, want %v", kind, c.Resumable, wantResumable)
		}
		if wantResumable && c.Unresumeable != "" {
			t.Errorf("%q: 可继续的候选不该带不可继续说明: %q", kind, c.Unresumeable)
		}
		if !wantResumable && c.Unresumeable == "" {
			t.Errorf("%q: 不可继续却给不出原因——用户只会看到一个没有解释的拒绝", kind)
		}
		if kind == "brand_new_kind" && c.Unresumeable != "unknown stop reason brand_new_kind" {
			t.Errorf("词表外的值必须原样报出来，got %q", c.Unresumeable)
		}
		if c.Step != 3 || c.MaxSteps != 10 {
			t.Errorf("%q: step 账目 = %d/%d, want 3/10", kind, c.Step, c.MaxSteps)
		}
	}
}
