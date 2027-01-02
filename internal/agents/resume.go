package agents

// resume.go — classification of "how this turn ended" and recovery candidate scanning.
//
// After stopping on a sub-agent, the recovery side must answer three questions: can we continue, from which layer,
// and whether to tell the user that side effects may have stopped mid-way. The criteria for all three come from
// the **stop reason**, but previously there was only a free-text reason (executor.go's turn_aborted doesn't even
// fill StopReason), so callers could only guess via errors.Is(err, context.Canceled) — unable to distinguish
// "user-initiated stop" from "idle timeout", yet their correct replay strategies are exactly opposite:
// the former can be replayed as-is, the latter cannot (that step may have already recorded a failure result
// in the rollout; replaying would repeat side effects).
//
// The value vocabulary lives in memory (see rollout_types.go's StopKind*), because there are two writer packages
// (this package's executor, and director subpackage's planner) and director must not import this package.
// This package keeps a single classification implementation; director has a structurally identical one, and both
// are pinned by TestStopKindClassifiersAgree.

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"yagent/internal/agents/activity"
	"yagent/internal/memory"
	"yagent/internal/pause"
)

// Vocabulary aliases used by this package. Must be const aliases, not vars:
// if written as variables, "both sides have the same value" assertions would degrade to comparing two variables,
// and changing one side wouldn't break the other.
const (
	StopKindPaused             = memory.StopKindPaused
	StopKindCancelled          = memory.StopKindCancelled
	StopKindIdleTimeout        = memory.StopKindIdleTimeout
	StopKindTotalTimeout       = memory.StopKindTotalTimeout
	StopKindMaxSteps           = memory.StopKindMaxSteps
	StopKindLLMError           = memory.StopKindLLMError
	StopKindCircuitBreakerOpen = memory.StopKindCircuitBreakerOpen
	StopKindPanic              = memory.StopKindPanic
	StopKindUnaccounted        = memory.StopKindUnaccounted
	StopKindPlainTextReply     = memory.StopKindPlainText
	StopKindAgentExit          = memory.StopKindAgentExit
)

// isSuccessKind distinguishes "this turn completed normally" from "this turn was interrupted by something".
// The recovery side only cares about the latter, and the two categories imply completely different replay strategies,
// so they must be explicitly enumerated.
func isSuccessKind(kind string) bool {
	return kind == StopKindPlainTextReply || kind == StopKindAgentExit
}

// classifyStop translates a cancellation/timeout error into a stop reason.
//
// **ctx takes priority over err, cause takes priority over ctx.Err()** — this order is load-bearing:
// the cancellation path passes ctx.Err() (bare context.Canceled) from call sites, while activity's
// WithCancelCause-injected IdleTimeoutError / TotalTimeoutError only arrive on the cause channel.
// Writing "check err first" would misclassify all delegated timeouts as user cancellation — but user
// cancellation can be replayed as-is, timeout cannot (that step may have already recorded a failure
// result in the rollout; replaying would repeat side effects).
func classifyStop(err error, ctx context.Context) (string, error) {
	if ctx != nil {
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
			err = cause
		} else if err == nil {
			err = ctx.Err()
		}
	}
	if err == nil {
		return "", nil
	}
	var idleErr *activity.IdleTimeoutError
	var totalErr *activity.TotalTimeoutError
	var abandoned *pause.AbandonedError
	switch {
	case errors.As(err, &idleErr):
		return StopKindIdleTimeout, err
	case errors.As(err, &totalErr):
		return StopKindTotalTimeout, err
	case errors.Is(err, context.DeadlineExceeded):
		// Deadlines also exist outside delegation (single-tool defaultToolTimeout / single LLM llmTimeout).
		// Classifying as total is more useful than cancelled: neither should replay the same step as-is.
		// Ordered before abandoned: an AbandonedError wrapping a timeout — the real cause is timeout,
		// not "user stopped".
		return StopKindTotalTimeout, err
	case errors.As(err, &abandoned):
		// Must be ordered before cancelled: AbandonedError can errors.Is to context.Canceled,
		// if cancelled comes first this entire category would never appear.
		return StopKindPaused, err
	case errors.Is(err, context.Canceled):
		return StopKindCancelled, err
	default:
		return StopKindLLMError, err
	}
}

// stopKindTracker remembers this turn's end reason. Rules:
//   - Failure kinds override success kinds (recorded plain_text then panic, we say panic);
//   - Within the same kind, **first cause wins** (cancellation chains into subsequent failures;
//     letting later writers override would always record the last layer of noise, hiding the real cause).
type stopKindTracker struct {
	ctx     context.Context
	mu      sync.Mutex
	kind    string
	reason  string
	hasFail bool
}

func newStopKindTracker(ctx context.Context) *stopKindTracker {
	return &stopKindTracker{ctx: ctx}
}

// record logs one end reason. Exits with a known kind (panic / max_steps / the two successes)
// pass it directly; only places with a bare error pass "", letting classifyStop decide with ctx.
func (t *stopKindTracker) record(kind string, err error) {
	diagnostic := err
	if kind == "" {
		var classified error
		kind, classified = classifyStop(err, t.ctx)
		if classified != nil {
			diagnostic = classified
		}
	}
	if kind == "" {
		return
	}
	failing := !isSuccessKind(kind)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.kind == "" {
		t.kind = kind
		t.reason = reasonOf(diagnostic, kind)
		t.hasFail = failing
		return
	}
	if !t.hasFail && failing {
		t.kind = kind
		t.reason = reasonOf(diagnostic, kind)
		t.hasFail = true
	}
}

func reasonOf(err error, kind string) string {
	if err != nil {
		return err.Error()
	}
	return kind
}

// reasonText supplies the termination event. **The error used during classification** is the diagnostic text:
// activity's injected IdleTimeoutError carries "how long idle, what was the threshold, what was the last action",
// while the engine returns just four words "context canceled" on the cancellation path — the recovery side
// seeing the latter would think the user pressed stop, and this confusion is exactly what this change eliminates.
func (t *stopKindTracker) reasonText(fallback string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reason != "" {
		return t.reason
	}
	return fallback
}

// kind returns the recorded stop reason. Returns unaccounted if no exit has claimed it —
// that means someone added a new return path without claiming a reason, and this signal must be visible, not left empty.
func (t *stopKindTracker) kindOf() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.kind == "" {
		return StopKindUnaccounted
	}
	return t.kind
}

// ResumeCandidate is a resumable landing point.
type ResumeCandidate struct {
	RolloutPath  string
	AgentName    string
	Step         int
	MaxSteps     int
	StopKind     string
	StopReason   string
	BoardID      string
	Resumable    bool
	Unresumeable string
}

// ScanResumeCandidates scans rollout files in a directory, picking out sessions "with an abort record",
// order inherited from ListRolloutSessions (mtime newest first).
//
// Only turn_aborted is considered (the reader sets Aborted only upon seeing it), so task_complete sessions
// are naturally not in candidates. Resumable=false candidates are still returned: the user needs to know
// "there's an interrupted task here, but it cannot be replayed as-is, only handed off" — silently filtering
// it out is exactly what §13 forbids.
func ScanResumeCandidates(dir string) ([]ResumeCandidate, error) {
	sessions, err := memory.ListRolloutSessions(dir, 0)
	if err != nil {
		return nil, fmt.Errorf("resume: list rollout dir %s: %w", dir, err)
	}

	candidates := make([]ResumeCandidate, 0, len(sessions))
	for _, s := range sessions {
		_, info, rerr := memory.ReadRolloutMemory(s.Path, memory.DefaultRolloutReadOptions())
		// Files that can't read messages still return p.info: the termination event is a separate channel,
		// Aborted is more reliable than "has messages".
		if rerr != nil && !info.Aborted {
			continue
		}
		if !info.Aborted {
			continue
		}
		kind := info.StopReason
		if kind == "" {
			// Rollouts written before this change lack StopReason. Classify conservatively as "cancelled":
			// it at least lets the user try to continue, rather than ruling all existing sessions unrecoverable.
			kind = StopKindCancelled
		}
		agent := s.AgentName
		if agent == "" {
			agent = "director"
		}
		c := ResumeCandidate{
			RolloutPath: s.Path,
			AgentName:   agent,
			Step:        info.BestStep(),
			MaxSteps:    info.MaxSteps,
			StopKind:    kind,
			StopReason:  info.AbortReason,
			BoardID:     info.BoardID,
		}
		// The classification table exists in one place, in memory (the StopKind vocabulary lives there too).
		// The list does a tail read, the recovery side does a full read; both must give the same answer for
		// the same file — if each implements its own, drift shows up as "list says replayable, detail says not".
		//
		// Default non-replayable: only "user/system-initiated stop" allows replay as-is.
		// Writing it the other way (default allow) would let any future stop reason automatically gain replay
		// eligibility, and that is exactly the path of treating a failure as continuable and thus repeating side effects.
		state, why := memory.StopFactsOf(&info).State()
		c.Resumable = state == memory.ResumeReplayable
		c.Unresumeable = why
		candidates = append(candidates, c)
	}
	return candidates, nil
}
