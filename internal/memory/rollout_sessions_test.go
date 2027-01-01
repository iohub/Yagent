package memory

//

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSessionFixture(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func sessionFileLines(sessionID, cwd, model, userText string) []string {
	return []string{
		rrLine(rrTs1, "session_meta", rrMeta(sessionID, cwd, "main")),
		rrLine(rrTs2, "turn_context", rrTurnCtx(model, cwd)),
		rrLine(rrTs3, "response_item", rrUserItem("u1", userText)),
		rrLine(rrTs4, "response_item", rrAssistantItem("a1", "answer")),
	}
}

func TestListRolloutSessions(t *testing.T) {
	root := t.TempDir()

	writeSessionFixture(t, filepath.Join(root, "projA", "20250601_100000_sid_oldest.jsonl"),
		sessionFileLines("sess-a-old", "/repo/old", "model-old", "oldest question"))
	writeSessionFixture(t, filepath.Join(root, "projA", "20250601_110000_sid_mid.jsonl"),
		sessionFileLines("sess-a-mid", "/repo/mid", "model-mid", "mid question"))
	writeSessionFixture(t, filepath.Join(root, "projA", "20250601_130000_sid_newest.jsonl"),
		sessionFileLines("sess-a-new", "/repo/new", "model-new", "newest question"))
	writeSessionFixture(t, filepath.Join(root, "projA", "notes.txt"),
		[]string{rrLine(rrTs1, "session_meta", rrMeta("not-jsonl", "/x", ""))})

	writeSessionFixture(t, filepath.Join(root, "projA", "deep", "20250601_140000_sid_toolong.jsonl"),
		sessionFileLines("sess-deep", "/repo/deep", "m", "too deep"))

	writeSessionFixture(t, filepath.Join(root, "projB", "20250601_120000_sid_bproj.jsonl"),
		sessionFileLines("sess-b", "/repo/b", "model-b", "b question"))

	base := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	chtimes := []struct {
		path string
		sec  int64
	}{
		{filepath.Join(root, "projA", "20250601_100000_sid_oldest.jsonl"), 1000},
		{filepath.Join(root, "projA", "20250601_110000_sid_mid.jsonl"), 1010},
		{filepath.Join(root, "projA", "20250601_130000_sid_newest.jsonl"), 1020},
		{filepath.Join(root, "projB", "20250601_120000_sid_bproj.jsonl"), 1015},
		{filepath.Join(root, "projA", "notes.txt"), 1025},
	}
	for _, ct := range chtimes {
		if err := os.Chtimes(ct.path, base.Add(time.Duration(ct.sec)*time.Second), base.Add(time.Duration(ct.sec)*time.Second)); err != nil {
			t.Fatalf("chtimes %s: %v", ct.path, err)
		}
	}

	sessions, err := ListRolloutSessions(root, 0)
	if err != nil {
		t.Fatalf("ListRolloutSessions: %v", err)
	}
	if len(sessions) != 4 {
		t.Fatalf("sessions = %d, want 4", len(sessions))
	}
	wantOrder := []string{
		"sess-a-new", // 1020
		"sess-b",     // 1015
		"sess-a-mid", // 1010
		"sess-a-old", // 1000
	}
	for i, s := range sessions {
		if s.SessionID != wantOrder[i] {
			t.Fatalf("sessions[%d].SessionID = %q, want %q", i, s.SessionID, wantOrder[i])
		}
	}
	newest := sessions[0]
	if newest.ProjectID != "projA" || newest.Model != "model-new" || newest.CWD != "/repo/new" ||
		newest.GitBranch != "main" || newest.Preview != "newest question" {
		t.Fatalf("newest = %+v", newest)
	}
	if newest.StartedAt.IsZero() || !newest.StartedAt.Equal(time.Date(2025, 6, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("newest.StartedAt = %v, want rollout meta ts", newest.StartedAt)
	}
	if newest.SizeBytes <= 0 {
		t.Fatalf("newest.SizeBytes = %d", newest.SizeBytes)
	}
	if sessions[1].ProjectID != "projB" {
		t.Fatalf("sessions[1].ProjectID = %q, want projB", sessions[1].ProjectID)
	}

	two, err := ListRolloutSessions(root, 2)
	if err != nil {
		t.Fatalf("ListRolloutSessions(limit=2): %v", err)
	}
	if len(two) != 2 || two[0].SessionID != "sess-a-new" || two[1].SessionID != "sess-b" {
		t.Fatalf("limited = %+v", two)
	}

	if _, err := ListRolloutSessions(filepath.Join(root, "no-such-dir"), 0); err == nil {
		t.Fatalf("missing root must error")
	}
}

func TestListRolloutSessions_PreviewTruncation(t *testing.T) {
	root := t.TempDir()
	longText := strings.Repeat("长", 150) // 150 rune
	writeSessionFixture(t, filepath.Join(root, "projP", "s.jsonl"),
		sessionFileLines("sess-p", "/r", "m", longText))

	sessions, err := ListRolloutSessions(root, 1)
	if err != nil {
		t.Fatalf("ListRolloutSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d", len(sessions))
	}
	if got := len([]rune(sessions[0].Preview)); got != 100 {
		t.Fatalf("preview rune count = %d, want 100", got)
	}
	if sessions[0].Preview != strings.Repeat("长", 100) {
		t.Fatalf("preview content mismatch: %q", sessions[0].Preview)
	}
}

func TestListRolloutSessions_FilenameFallback(t *testing.T) {
	root := t.TempDir()

	writeSessionFixture(t, filepath.Join(root, "projF", "20250601_120000_20250601_115500_feedc0de_reviewer.jsonl"),
		[]string{rrLine(rrTs3, "response_item", rrUserItem("u1", "fallback preview"))})
	writeSessionFixture(t, filepath.Join(root, "projF", "weird-session-name.jsonl"),
		[]string{rrLine(rrTs3, "response_item", rrUserItem("u1", "weird"))})
	writeSessionFixture(t, filepath.Join(root, "projF", "20250601_120000_20250601_115511_feedc123.jsonl"),
		[]string{"not json at all", "{{{", ""})

	sessions, err := ListRolloutSessions(root, 0)
	if err != nil {
		t.Fatalf("ListRolloutSessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %d, want 2 (corrupt no-message file filtered): %+v", len(sessions), sessions)
	}
	for _, s := range sessions {
		if strings.HasSuffix(s.Path, "feedc123.jsonl") {
			t.Errorf("corrupt file should be filtered out: %s", s.Path)
		}
	}
	byFile := map[string]RolloutSessionInfo{}
	for _, s := range sessions {
		byFile[filepath.Base(s.Path)] = s
	}

	coder := byFile["20250601_120000_20250601_115500_feedc0de_reviewer.jsonl"]
	if coder.SessionID != "20250601_115500_feedc0de" || coder.AgentName != "reviewer" {
		t.Fatalf("fallback parse = %q / %q", coder.SessionID, coder.AgentName)
	}
	if coder.ProjectID != "projF" {
		t.Fatalf("fallback projectID = %q", coder.ProjectID)
	}
	weird := byFile["weird-session-name.jsonl"]
	if weird.SessionID != "weird-session-name" {
		t.Fatalf("weird sessionID = %q", weird.SessionID)
	}
	if weird.Preview != "weird" {
		t.Fatalf("weird preview = %q", weird.Preview)
	}
	if !weird.StartedAt.Equal(time.Date(2025, 6, 1, 10, 0, 2, 0, time.UTC)) {
		t.Fatalf("weird StartedAt = %v", weird.StartedAt)
	}
}

func TestParseRolloutFilename(t *testing.T) {
	cases := []struct {
		stem        string
		wantSession string
		wantAgent   string
	}{
		{"20250601_120000_20250601_115500_abc12345", "20250601_115500_abc12345", ""},
		{"20250601_120000_20250601_115500_abc12345_coder", "20250601_115500_abc12345", "coder"},
		{"20250601_120000_20250601_115500_abc12345_sub_agent_x", "20250601_115500_abc12345", "sub_agent_x"},
		{"20250601_120000_onlysid", "onlysid", ""},
		{"plain", "plain", ""},
	}
	for _, c := range cases {
		gotSession, gotAgent := parseRolloutFilename(c.stem)
		if gotSession != c.wantSession || gotAgent != c.wantAgent {
			t.Fatalf("parseRolloutFilename(%q) = %q/%q, want %q/%q", c.stem, gotSession, gotAgent, c.wantSession, c.wantAgent)
		}
	}
}

func TestListRolloutSessions_UnreadableAndTieBreak(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受权限限制，跳过不可读路径用例")
	}
	root := t.TempDir()

	sameTime := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"a_first.jsonl", "b_second.jsonl"} {
		writeSessionFixture(t, filepath.Join(root, "projT", name),
			sessionFileLines("sess-"+name, "/r", "m", name))
		if err := os.Chtimes(filepath.Join(root, "projT", name), sameTime, sameTime); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}

	unreadable := filepath.Join(root, "projT", "z_locked.jsonl")
	writeSessionFixture(t, unreadable, sessionFileLines("sess-z", "/r", "m", "locked"))
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	defer os.Chmod(unreadable, 0o644)

	sessions, err := ListRolloutSessions(root, 0)
	if err != nil {
		t.Fatalf("unreadable files must not fail listing: %v", err)
	}
	if len(sessions) < 2 {
		t.Fatalf("sessions = %d, want >= 2 readable", len(sessions))
	}
	if sessions[0].Path > sessions[1].Path {
		t.Fatalf("tie-break must be path ascending: %q > %q", sessions[0].Path, sessions[1].Path)
	}
}
