package tui

import (
	"testing"
)

func TestSessionIDIsPerTabAndFollowsTabSwitch(t *testing.T) {
	m := tabTestModel(t, 100, 30)

	first := m.newSessionTab(1, "first")
	second := m.newSessionTab(2, "second")
	if first.sessionID == "" || second.sessionID == "" {
		t.Fatal("newSessionTab must assign a sessionID")
	}
	if first.sessionID == second.sessionID {
		t.Errorf("two tabs share board %q — 跨话题的旧结论会串进索引", first.sessionID)
	}

	m.sessionTabs = []*sessionTab{first, second}
	m.activeSessionIdx = 1
	m.sessionID = second.sessionID

	m.switchSessionTab(0)
	if m.sessionID != first.sessionID {
		t.Errorf("after switching to tab 0: m.sessionID = %q, want %q", m.sessionID, first.sessionID)
	}
	m.switchSessionTab(1)
	if m.sessionID != second.sessionID {
		t.Errorf("after switching to tab 1: m.sessionID = %q, want %q", m.sessionID, second.sessionID)
	}
	m.switchSessionTab(0)
	if m.sessionID != first.sessionID {
		t.Errorf("switching back lost the board: %q, want %q", m.sessionID, first.sessionID)
	}
}

func TestClearCurrentSessionRotatesBoard(t *testing.T) {
	m := tabTestModel(t, 100, 30)
	m.ensureSessionID()
	before := m.sessionID
	if before == "" {
		t.Fatal("ensureSessionID produced an empty id")
	}
	m.ensureSessionID()
	if m.sessionID != before {
		t.Errorf("ensureSessionID is not idempotent: %q → %q", before, m.sessionID)
	}

	m.clearCurrentSession()
	if m.sessionID == "" {
		t.Error("clearCurrentSession left sessionID empty")
	}
	if m.sessionID == before {
		t.Error("clearCurrentSession must rotate to a fresh board")
	}
}

func TestAdoptRestoredBoard(t *testing.T) {
	m := newTestModel()

	m.adoptRestoredBoard("board-from-rollout", "task-uuid")
	if m.sessionID != "board-from-rollout" {
		t.Errorf("sessionID = %q, want the recorded board_id", m.sessionID)
	}

	m.adoptRestoredBoard("", "task-uuid")
	if m.sessionID != "task-uuid" {
		t.Errorf("sessionID = %q, want the taskID fallback", m.sessionID)
	}
}
