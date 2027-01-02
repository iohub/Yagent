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

// FinalizeCheckpoint 从这份 rollout 文件本身补齐检查点里可派生的两个字段
// （MessageCount / Digest），并把重建过程中的降级事实一并回报。
//
// 指纹必须由**读侧**算，而不是由写侧拿内存里的 messages 算：两边只要规则差一点
// （压缩改写过内存里的历史是常态），恢复时就会"对不上"，把一个本来能重放的会话
// 判成损坏。让写入端调用与重放端同一个函数，指纹不一致就只剩一种可能 ——
// 文件真的被截断、损坏或动过了，那正是这个校验要抓的东西。
//
// 重放起点 Step 不在这里改：它是"已完成步数"，只有循环自己知道。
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

// FinalizeCheckpoint 的 writer 版本：先排干队列，再按这个 writer 自己的路径读回。
//
// 为什么要有它而不是让调用点自己 Flush + FinalizeCheckpoint(w.FilePath())：
// 落盘是批量的，忘了中间那一步就会拿到一份"少了几条记录"的指纹，而它不会报错 ——
// 恢复侧只把本来能重放的会话判成损坏、静默降级成交接报告（设计稿 §7.3）。
// 把两步合成一步，就没人能只做一步。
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

// CheckpointInput 是写一条检查点所需的最小事实。
type CheckpointInput struct {
	AgentName string
	Model     string
	Tier      string
	StopKind  string
	Steps     int
	MaxSteps  int
	// CollectWorkspace 控制要不要跑 git status。它由调用点从配置里取，
	// 而不是 memory 自己读配置：memory 不认识 config，反过来让它认识配置
	// 就等于给持久化层加了一个策略依赖。
	CollectWorkspace bool
}

// WriteCheckpoint 往这份 rollout 落一条停止坐标。
//
// 之所以是函数而不是每个循环各写一遍：写检查点的两个包（internal/agents 与
// internal/agents/director）不能互相 import，任何"抄一份"的做法都会让父子两份
// 检查点在字段语义上慢慢分叉，而分叉的表现是恢复时其中一边判据永远不成立。
//
// 指纹走 FinalizeCheckpoint ⇒ 由读侧算，理由写在那儿。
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
		// gitinfo 内部用 WithoutCancel 派生预算：这条路径上 ctx 常常已经取消。
		cp.Workspace = CollectWorkspace(ctx, cwd)
	} else {
		cp.Workspace.Cwd = cwd
		cp.Workspace.StatusError = "workspace probe disabled by [resume].checkpoint_workspace"
	}

	// 指纹走 writer 版本：它先排干落盘队列再读回（见方法注释）。放在这一层而不是各调用点，
	// 是因为写检查点的两个包（agents 与 agents/director）不能互相 import，
	// "各自记得 flush"一定会漏一个。
	filled, degraded := rw.FinalizeCheckpoint(cp)
	if len(degraded) > 0 {
		slog.Debug("checkpoint: rebuilt with losses", "agent", in.AgentName, "degraded", degraded)
	}
	if err := rw.WriteAgentCheckpoint(filled); err != nil {
		// 检查点是"能不能继续"的唯一坐标。写失败必须报错：静默的话恢复侧会把一份
		// 本来可用的会话当成存量文件拒绝重放，而没人知道为什么。
		slog.Error("checkpoint: failed to write agent_checkpoint",
			"agent", in.AgentName, "file", rw.FilePath(), "error", err)
	}
	// 这一侧也要排干：坐标本身还压在队列里就返回，等于"说好了要停住的地方"
	// 可能在下一次崩溃时不见 —— 而崩溃恰恰是这套机制唯一在防的事。
	// 停路径每个会话只走一次，多这一趟 flush 不在任何热路径上。
	if err := rw.Flush(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("checkpoint: 排干检查点失败", "agent", in.AgentName, "file", rw.FilePath(), "error", err)
	}
}

// nowRFC3339 给检查点的时间戳用（与 nowISO8601 不同：那一版没有时区后缀，
// 而检查点的创建时间要被跨机器比较，必须有偏移信息）。
func nowRFC3339() string {
	return time.Now().Format(time.RFC3339Nano)
}
