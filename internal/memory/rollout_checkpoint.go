package memory

// rollout_checkpoint.go — the two computable parts of a checkpoint: message sequence fingerprint, workspace facts.
//
// These two things must be in memory because **writer and replay sides must use the same rules**: fingerprint mismatch means
// this rollout doesn't match the session at the time, and "doesn't match" sole criterion is both sides' algorithms being byte-for-byte identical.
// Rules placed in either package, the other side would have to copy — copied things always drift.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"yagent/internal/gitinfo"
	"yagent/internal/llm"
)

// digestPrefix is the fingerprint output length (first 16 chars of sha256 hex = 64 bit).
// Purpose is "same message sequence" equivalence criterion, not collision-resistant signature — 64 bit is enough for this purpose,
// while full 64 chars would make each checkpoint unnecessarily larger.
const digestPrefix = 16

// DigestMessages computes a fingerprint for a message sequence per fixed rules.
//
// Normalization rules (changing this equals changing rollout contract, must also update rollout_replay.go read side):
// Each message takes role|content|tool_call_id|reasoning|sorted "name(args)" tool call list,
// messages separated by \x00.
//
// Why include Reasoning: thinking is meant to be fed back to provider (AGENTS.md §2.3),
// Losing it means "same conversation" isn't really the same — fingerprint must detect this.
// Why not look at IsAnchored / TruncationMarker: those are in-process compression strategy markers,
// not persisted, replay side can't reproduce, including them would only create false degradation.
func DigestMessages(msgs []llm.Message) string {
	var b strings.Builder
	for i, m := range msgs {
		if i > 0 {
			b.WriteByte(0)
		}
		fmt.Fprintf(&b, "%s|%s|%s|%s|", m.Role, m.Content, m.ToolCallID, m.Reasoning)
		calls := make([]string, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			calls = append(calls, tc.Function.Name+"("+tc.Function.Arguments+")")
		}
		sort.Strings(calls)
		b.WriteString(strings.Join(calls, ","))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])[:digestPrefix]
}

// CollectWorkspace captures workspace facts at the moment of stop.
//
// ctx always derived via gitinfo's WithoutCancel: this probe runs on stop/cancel path,
// using the dead ctx directly to run git would give "clean" as wrong answer (§2 R6 — command never ran,
// yet recorded as no changes). Probe failure recorded in StatusError, so replay side can see "unknown here"
// instead of collapsing it to dirty=false.
func CollectWorkspace(ctx context.Context, dir string) WorkspaceState {
	ws := WorkspaceState{Cwd: dir}
	if dir == "" {
		return ws
	}
	info := gitinfo.Collect(ctx, dir)
	ws.GitSHA, ws.GitBranch, ws.GitOrigin = info.SHA, info.Branch, info.OriginURL

	dirty, files, truncated, err := gitinfo.Status(ctx, dir)
	switch {
	case err != nil:
		ws.StatusError = err.Error()
	default:
		ws.Dirty = dirty
		ws.DirtyFiles = files
		ws.DirtyFilesTruncated = truncated
	}
	return ws
}

// WorkspaceMatchesHead checks "whether current HEAD is the commit recorded in checkpoint".
// Replay side's criterion 5 (can't claim "I modified X" if workspace changed) uses it, instead of letting each call site compare strings.
//
// Both empty returns true: that's not "match", it's "no basis". Call site must record this in
// Degraded — a session with no git identity can still replay, but user has the right to know this check wasn't done.
func WorkspaceMatchesHead(ws WorkspaceState, currentSHA string) bool {
	if ws.GitSHA == "" && currentSHA == "" {
		return true
	}
	return ws.GitSHA != "" && ws.GitSHA == currentSHA
}

// FinalizeCheckpoint derives the two computable checkpoint fields from this rollout file itself
// (MessageCount / Digest), and reports any degradation that occurred during reconstruction.
//
// The fingerprint MUST be computed by the **read side**, not by the write side using
// in-memory messages: if the two sides' rules differ even slightly (compression rewriting
// in-memory history is common), replay would "not match" and mark a perfectly replayable
// session as corrupted. Having the write side call the same function as the replay side
// means a fingerprint mismatch can only mean one thing — the file was truly truncated,
// corrupted, or tampered with, which is exactly what this check is meant to catch.
//
// The replay starting Step is not set here: it is "completed step count", only the loop knows that.
func FinalizeCheckpoint(path string, base AgentCheckpoint) (AgentCheckpoint, []string) {
	replay, err := ReadRolloutForReplay(path, ReplayOptions{})
	if err != nil {
		base.MessageCount = 0
		base.Digest = ""
		return base, append([]string{"checkpoint digest unavailable: " + err.Error()},
			replayDegraded(replay)...)
	}
	base.MessageCount = len(replay.Messages)
	base.Digest = replay.Digest
	return base, replay.Degraded
}

func replayDegraded(r *Replay) []string {
	if r == nil {
		return nil
	}
	return r.Degraded
}

// FinalizeCheckpoint writer version: drains the queue first, then reads back via this writer's own path.
//
// Why have this instead of letting the call site Flush + FinalizeCheckpoint(w.FilePath()):
// persistence is batched; forgetting the middle step yields a fingerprint "missing a few records"
// without any error — the replay side would silently mark a perfectly replayable session as
// corrupted and degrade to a handoff report (design draft §7.3). Combining both steps into one
// ensures no one can do only one step.
func (rw *RolloutWriter) FinalizeCheckpoint(base AgentCheckpoint) (AgentCheckpoint, []string) {
	if rw == nil {
		base.MessageCount = 0
		base.Digest = ""
		return base, []string{"checkpoint digest unavailable: no rollout writer"}
	}
	if err := rw.Flush(context.WithoutCancel(context.Background())); err != nil {
		slog.Warn("checkpoint: 排干 rollout 队列失败，指纹可能少算几条记录",
			"file", rw.FilePath(), "error", err)
		base.MessageCount = 0
		base.Digest = ""
		return base, []string{"checkpoint flush failed: " + err.Error()}
	}
	return FinalizeCheckpoint(rw.FilePath(), base)
}

// CheckpointInput is the minimal facts needed to write one checkpoint.
type CheckpointInput struct {
	AgentName string
	Model     string
	Tier      string
	StopKind  string
	Steps     int
	MaxSteps  int
	// CollectWorkspace controls whether to run git status. It is taken from config by the call site,
	// not read by memory itself: memory does not know config, and making it know config
	// would add a policy dependency to the persistence layer.
	CollectWorkspace bool
}

// WriteCheckpoint writes a stop coordinate to this rollout.
//
// The reason this is a function instead of each loop writing its own: the two packages that
// write checkpoints (internal/agents and internal/agents/director) cannot import each other,
// and any "copy-paste" approach would cause parent/child checkpoints to gradually diverge
// in field semantics, with divergence manifesting as one side's criterion never matching on replay.
//
// Fingerprint goes through FinalizeCheckpoint => computed by read side, reason documented there.
func WriteCheckpoint(ctx context.Context, rw *RolloutWriter, in CheckpointInput) {
	if rw == nil || !rw.Enabled() {
		return
	}
	cwd, _ := os.Getwd()
	cp := AgentCheckpoint{
		StopKind:     in.StopKind,
		AgentName:    in.AgentName,
		DelegationID: DelegationIDFrom(ctx),
		Step:         in.Steps,
		MaxSteps:     in.MaxSteps,
		Model:        in.Model,
		Tier:         in.Tier,
	}
	if in.CollectWorkspace {
		// gitinfo uses WithoutCancel internally to derive a budget: on this path ctx is often already canceled.
		cp.Workspace = CollectWorkspace(ctx, cwd)
	} else {
		cp.Workspace.Cwd = cwd
		cp.Workspace.StatusError = "workspace probe disabled by [resume].checkpoint_workspace"
	}

	// Fingerprint uses writer version: it drains the persistence queue then reads back (see method comment).
	// Placed here rather than at each call site because the two packages writing checkpoints
	// (agents and agents/director) cannot import each other, and "each remembers to flush"
	// will inevitably miss one.
	filled, degraded := rw.FinalizeCheckpoint(cp)
	if len(degraded) > 0 {
		slog.Debug("checkpoint: rebuilt with losses", "agent", in.AgentName, "degraded", degraded)
	}
	if err := rw.WriteAgentCheckpoint(filled); err != nil {
		// The checkpoint is the SOLE coordinate for "can we continue". Write failure must error:
		// silently, the replay side would reject a perfectly usable session as a stale file,
		// and no one would know why.
		slog.Error("checkpoint: failed to write agent_checkpoint",
			"agent", in.AgentName, "file", rw.FilePath(), "error", err)
	}
	// This side must also drain: returning while the coordinate is still queued equals
	// "the agreed stop point" possibly vanishing on the next crash — and crash is exactly
	// the one thing this mechanism guards against. The stop path runs once per session;
	// this extra flush is on no hot path.
	if err := rw.Flush(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("checkpoint: 排干检查点失败", "agent", in.AgentName, "file", rw.FilePath(), "error", err)
	}
}

// nowRFC3339 provides the checkpoint timestamp (unlike nowISO8601 which lacks a timezone
// suffix; checkpoint creation time must be comparable across machines, so it needs offset info).
func nowRFC3339() string {
	return time.Now().Format(time.RFC3339Nano)
}
