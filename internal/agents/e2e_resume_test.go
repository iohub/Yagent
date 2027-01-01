package agents

import (
	"context"
	"strings"
	"testing"

	"yagent/internal/blackboard"
	"yagent/internal/llm"
	"yagent/internal/memory"
)

//
//
//

const (
	resumeProjectMarker  = "RESUME-PROJECT-CONTEXT-MARKER"
	resumeConclusionMark = "RESUME-FIRST-CONCLUSION"
)

func TestE2E_Resume_RestoresBoardAndMemory(t *testing.T) {
	workDir := t.TempDir()
	if err := writeFile(t, workDir, "AGENTS.md",
		"# 项目约定\n\n"+resumeProjectMarker+"：所有写操作必须走 delegate_coding。\n"); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	const (
		sessionID = "resume-session-1"
		task1     = "resume-task-1"
		task2     = "resume-task-2"
	)

	engine1 := newScripted(map[string][]scriptStep{
		"director": {toolCallStep("delegate_repo", map[string]interface{}{"task": "RESEARCH-TASK-1"})},
		"repo":     {fixed(exitWithHandoff("仓库结构已查清，入口在 main.go", resumeConclusionMark))},
	})
	director1 := newFullChainDirector(t, workDir, engine1)
	director1.SetBoardScope(sessionID, task1)

	mem1 := memory.NewConversationMemory(300)
	if _, err := director1.Run(memory.WithConversationMemory(context.Background(), mem1), "先查清仓库"); err != nil {
		t.Fatalf("第一轮 Director.Run: %v", err)
	}

	sessions, err := memory.ListRolloutSessions(memory.RolloutRootDir(), 0)
	if err != nil {
		t.Fatalf("ListRolloutSessions: %v", err)
	}
	var session *memory.RolloutSessionInfo
	for i := range sessions {
		if sessions[i].TaskID == task1 && (sessions[i].AgentName == "" || sessions[i].AgentName == "director") {
			session = &sessions[i]
			break
		}
	}
	if session == nil {
		var got []string
		for _, s := range sessions {
			got = append(got, s.TaskID+"/"+s.AgentName)
		}
		t.Fatalf("没找到 task %q 的 director rollout（找到：%s）", task1, strings.Join(got, ", "))
	}

	if want := blackboard.SanitizeBoardID(sessionID); session.BoardID != want {
		t.Errorf("session_meta.board_id = %q, want %q（丢了就只能重做已完成的调查）", session.BoardID, want)
	}
	if session.CWD == "" {
		t.Error("session_meta.cwd 为空，/resume 后项目目录会退化成当前目录")
	}

	restored, info, err := memory.ReadRolloutMemory(session.Path, memory.DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if restored == nil || len(restored.Snapshot()) == 0 {
		t.Fatal("重建出来的记忆是空的")
	}
	if dangling := len(info.DanglingToolCalls); dangling != 0 {
		t.Errorf("DanglingToolCalls = %d, want 0（重建出来的序列发不出去）", dangling)
	}
	if got := assertPairedToolMessages(t, restored.Snapshot()); got != "" {
		t.Errorf("重建出来的记忆里有孤儿工具消息: %s", got)
	}
	joined := joinContents(restored.Snapshot())
	if !strings.Contains(joined, "仓库结构已查清") {
		t.Errorf("重建的记忆丢了上一轮的委派回执: %s", truncateForFailure(joined))
	}
	if !strings.Contains(joined, "note: repo_agent/") {
		t.Errorf("回执里的 note: 引用没活过重建（便签的回读入口就此丢失）: %s", truncateForFailure(joined))
	}
	if !strings.Contains(joined, "先查清仓库") {
		t.Errorf("重建的记忆丢了用户输入: %s", truncateForFailure(joined))
	}

	engine2 := newScripted(map[string][]scriptStep{
		"director": {func(msgs []llm.Message, _ []llm.ToolDef) *llm.Response {
			text := messagesText(msgs)
			if !strings.Contains(text, resumeConclusionMark) {
				t.Errorf("续跑之后看不见上一轮的结论（便签板没接管）:\n%s", truncateForFailure(text))
			}
			if !strings.Contains(text, "先查清仓库") || !strings.Contains(text, "仓库结构已查清") {
				t.Errorf("续跑轮看不到上一轮的记忆（等于重开了一个新任务）:\n%s", truncateForFailure(text))
			}
			if strings.Contains(text, resumeProjectMarker) {
				t.Errorf("根知识文件又被预置进 Director 的上下文了:\n%s", truncateForFailure(text))
			}
			return textResponse("接手后继续")
		}},
	})
	director2 := newFullChainDirector(t, workDir, engine2)
	director2.SetBoardScope(sessionID, task2)
	director2.SetResumedTask(true)

	if _, err := director2.Run(memory.WithConversationMemory(context.Background(), restored), "继续"); err != nil {
		t.Fatalf("续跑轮 Director.Run: %v", err)
	}

	sessionsAfterResume, listErr := memory.ListRolloutSessions(memory.RolloutRootDir(), 0)
	if listErr != nil {
		t.Fatalf("ListRolloutSessions（续跑后）: %v", listErr)
	}
	ranResumeRound := false
	for i := range sessionsAfterResume {
		if sessionsAfterResume[i].TaskID == task2 {
			ranResumeRound = true
			break
		}
	}
	if !ranResumeRound {
		t.Errorf("续跑轮 task %q 没写下自己的 rollout（那一轮其实没跑起来）", task2)
	}

	engine3 := newScripted(map[string][]scriptStep{
		"director": {func(msgs []llm.Message, _ []llm.ToolDef) *llm.Response {
			text := messagesText(msgs)
			if strings.Contains(text, resumeConclusionMark) {
				t.Error("对照组（另一块板）也看见了结论 —— 上面那条「便签板接管」的断言因此是空断言")
			}
			if !strings.Contains(text, "先查清仓库") {
				t.Errorf("对照组丢了重建出来的记忆:\n%s", truncateForFailure(text))
			}
			return textResponse("对照组结束")
		}},
	})
	director3 := newFullChainDirector(t, workDir, engine3)
	director3.SetBoardScope("resume-session-fresh-board", "resume-task-3")
	director3.SetResumedTask(true)
	restoredAgain, _, err2 := memory.ReadRolloutMemory(session.Path, memory.DefaultRolloutReadOptions())
	if err2 != nil {
		t.Fatalf("对照组 ReadRolloutMemory: %v", err2)
	}
	if _, err := director3.Run(memory.WithConversationMemory(context.Background(), restoredAgain), "继续"); err != nil {
		t.Fatalf("对照组 Director.Run: %v", err)
	}
}

func assertPairedToolMessages(t *testing.T, msgs []memory.ChatMessage) string {
	t.Helper()
	pending := map[string]bool{}
	for _, m := range msgs {
		for _, tc := range m.ToolCalls {
			if tc.ID != "" {
				pending[tc.ID] = true
			}
		}
	}
	for _, m := range msgs {
		if m.Type != memory.MessageTypeTool || m.ToolCallID == nil {
			continue
		}
		if !pending[*m.ToolCallID] {
			return *m.ToolCallID
		}
	}
	return ""
}

func joinContents(msgs []memory.ChatMessage) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(string(m.Type))
		b.WriteByte(':')
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	return b.String()
}
