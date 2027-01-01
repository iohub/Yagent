package artifact

//

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

const testV1ID = "20260101-010203-aabbccdd"

func seedV1Artifact(t *testing.T, s *Store, projectID, id, fullText string) {
	t.Helper()
	v1 := map[string]any{
		"schema_version": 1,
		"id":             id,
		"agent":          "repo_agent",
		"task":           "老任务",
		"project_id":     projectID,
		"summary":        "旧摘要",
		"full_text":      fullText,
		"char_count":     utf8.RuneCountInString(fullText),
		"created_at":     "2026-01-01T00:00:00Z",
	}
	data, err := json.MarshalIndent(v1, "", "  ")
	if err != nil {
		t.Fatalf("marshal v1 artifact: %v", err)
	}
	dir := filepath.Join(s.root, projectID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func collectLines(t *testing.T, s *Store, projectID, id string) []string {
	t.Helper()
	var lines []string
	if err := s.WalkBody(projectID, id, func(_ int, line string) bool {
		lines = append(lines, line)
		return true
	}); err != nil {
		t.Fatalf("WalkBody failed: %v", err)
	}
	return lines
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestV1LegacyFileStillReadable(t *testing.T) {
	s := mustDefaultStore(t)
	const fullText = "第一行\n第二行 <b>&</b> \"quoted\"\n第三行"
	seedV1Artifact(t, s, "p", testV1ID, fullText)

	art, err := s.Load("p", testV1ID)
	if err != nil {
		t.Fatalf("Load v1 failed: %v", err)
	}
	if art.FullText != fullText {
		t.Errorf("v1 FullText = %q, want %q", art.FullText, fullText)
	}
	if art.SchemaVersion != 1 {
		t.Errorf("SchemaVersion = %d, want 1（读不改写磁盘格式）", art.SchemaVersion)
	}
	if want := utf8.RuneCountInString(fullText); art.CharCount != want {
		t.Errorf("CharCount = %d, want %d", art.CharCount, want)
	}
	if art.Agent != "repo_agent" || art.Summary != "旧摘要" || art.CreatedAt != "2026-01-01T00:00:00Z" {
		t.Errorf("v1 元数据丢了: %+v", art)
	}
	if art.LineCount != 3 {
		t.Errorf("v1 LineCount = %d, want 3（缺失时按正文统计）", art.LineCount)
	}

	meta, err := s.LoadMeta("p", testV1ID)
	if err != nil {
		t.Fatalf("LoadMeta v1 failed: %v", err)
	}
	if meta.FullText != "" {
		t.Errorf("LoadMeta 的 FullText 应为空，got %q", meta.FullText)
	}
	if meta.Summary != "旧摘要" || meta.CharCount != art.CharCount || meta.LineCount != 3 {
		t.Errorf("LoadMeta v1 元数据不符: %+v", meta)
	}

	if got, want := collectLines(t, s, "p", testV1ID), strings.Split(fullText, "\n"); !equalStrings(got, want) {
		t.Errorf("WalkBody(v1) = %q, want %q", got, want)
	}
	if n, err := s.TotalLines("p", testV1ID); err != nil || n != 3 {
		t.Errorf("TotalLines(v1) = %d, %v; want 3, nil", n, err)
	}
}

func TestUpdateSummaryUpgradesV1ToV2(t *testing.T) {
	s := mustDefaultStore(t)
	const fullText = "第一行\n第二行\n"
	seedV1Artifact(t, s, "p", testV1ID, fullText)

	if err := s.UpdateSummary("p", testV1ID, "新摘要"); err != nil {
		t.Fatalf("UpdateSummary failed: %v", err)
	}
	art, err := s.Load("p", testV1ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if art.Summary != "新摘要" {
		t.Errorf("Summary = %q, want 新摘要", art.Summary)
	}
	if art.FullText != fullText {
		t.Errorf("FullText 丢了: got %q, want %q", art.FullText, fullText)
	}
	if art.SchemaVersion != schemaVersion {
		t.Errorf("SchemaVersion = %d, want %d（写回即升级）", art.SchemaVersion, schemaVersion)
	}

	raw, err := os.ReadFile(filepath.Join(s.root, "p", testV1ID+".json"))
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !strings.HasPrefix(string(raw), frontMatterStart) {
		t.Errorf("升级后应以 v2 front-matter 开头: %q", string(raw[:min(len(raw), 20)]))
	}
	if !strings.Contains(string(raw), fullText) {
		t.Errorf("升级后的落盘文件里正文原文丢了:\n%s", raw)
	}
}

func TestV2RoundTripByteExact(t *testing.T) {
	s := mustDefaultStore(t)

	var b strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "第%d行: line \"quoted-%d\" <tag>&amp; it's fine\n", i, i)
	}
	longLine := strings.Repeat("超长单行", 60000)

	b.WriteString(longLine)
	fullText := b.String()

	ref, err := s.Save("p", "coding", "大文本", "摘要", fullText)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	art, err := s.Load("p", ref.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if art.FullText != fullText {
		t.Errorf("FullText 不一致（字节数 got=%d want=%d）", len(art.FullText), len(fullText))
	}
	if want := utf8.RuneCountInString(fullText); art.CharCount != want || ref.CharCount != want {
		t.Errorf("CharCount = %d/%d, want %d", art.CharCount, ref.CharCount, want)
	}

	const wantLines = 301

	if art.LineCount != wantLines {
		t.Errorf("LineCount = %d, want %d", art.LineCount, wantLines)
	}
	if n, err := s.TotalLines("p", ref.ID); err != nil || n != wantLines {
		t.Errorf("TotalLines = %d, %v; want %d, nil", n, err, wantLines)
	}

	got, want := collectLines(t, s, "p", ref.ID), strings.Split(fullText, "\n")
	if len(got) != len(want) {
		t.Fatalf("WalkBody 行数 = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("WalkBody 第 %d 行不一致（rune 数 got=%d want=%d）",
				i+1, utf8.RuneCountInString(got[i]), utf8.RuneCountInString(want[i]))
		}
	}
}

func TestV2FileBodyIsRawText(t *testing.T) {
	s := mustDefaultStore(t)
	const fullText = "第一行\n第二行 target-needle 中文\n<tag>&\"quoted\"\n"
	ref, err := s.Save("p", "a", "t", "摘要", fullText)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(s.root, "p", ref.ID+".json"))
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	content := string(raw)
	if !strings.HasPrefix(content, frontMatterStart) {
		t.Fatalf("v2 文件应以 %q 开头，got %q", frontMatterStart, content[:min(len(content), 20)])
	}
	if !strings.Contains(content, fullText) {
		t.Errorf("落盘正文不是原文:\n%s", content)
	}
	if strings.Contains(content, `第一行\n第二行`) {
		t.Error("正文换行被转义成了字面 \\n —— v2 没生效")
	}
	for _, line := range strings.Split(fullText, "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(content, "\n"+line+"\n") {
			t.Errorf("落盘文件里找不到独占一行的 %q", line)
		}
	}

	fm, _, err := splitFrontMatter(raw)
	if err != nil {
		t.Fatalf("splitFrontMatter failed: %v", err)
	}
	if strings.Contains(string(fm), "full_text") {
		t.Errorf("front-matter 不该含 full_text 字段:\n%s", fm)
	}
	if !strings.Contains(string(fm), `"schema_version": 2`) {
		t.Errorf("front-matter 缺 schema_version: 2:\n%s", fm)
	}
	if !strings.Contains(string(fm), `"line_count": 4`) {
		t.Errorf("front-matter 缺 line_count: 4:\n%s", fm)
	}
}

func TestLoadMetaV2ReturnsMetaOnly(t *testing.T) {
	s := mustDefaultStore(t)
	const fullText = "one\ntwo\nthree"
	ref, err := s.Save("p", "coding", "任务", "摘要", fullText)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	meta, err := s.LoadMeta("p", ref.ID)
	if err != nil {
		t.Fatalf("LoadMeta failed: %v", err)
	}
	if meta.FullText != "" {
		t.Errorf("LoadMeta.FullText = %q, want empty", meta.FullText)
	}
	full, err := s.Load("p", ref.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if meta.ID != full.ID || meta.Agent != full.Agent || meta.Task != full.Task ||
		meta.ProjectID != full.ProjectID || meta.Summary != full.Summary ||
		meta.CharCount != full.CharCount || meta.LineCount != full.LineCount ||
		meta.CreatedAt != full.CreatedAt || meta.SchemaVersion != full.SchemaVersion {
		t.Errorf("LoadMeta 与 Load 的元数据不一致:\n meta=%+v\n full=%+v", meta, full)
	}
}

func TestLineCountAndWalkSemantics(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantLine int
	}{
		{"空正文", "", 1},
		{"单行无换行", "a", 1},
		{"单行带换行", "a\n", 2},
		{"两行无尾换行", "a\nb", 2},
		{"两行带尾换行", "a\nb\n", 3},
		{"中文多行", "第一行\n第二行\n\n第四行", 4},
	}
	s := mustDefaultStore(t)
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ref, err := s.Save("p", "a", fmt.Sprintf("t%d", i), "", tc.body)
			if err != nil {
				t.Fatalf("Save failed: %v", err)
			}
			art, err := s.Load("p", ref.ID)
			if err != nil {
				t.Fatalf("Load failed: %v", err)
			}
			if art.FullText != tc.body {
				t.Errorf("FullText = %q, want %q", art.FullText, tc.body)
			}
			if art.LineCount != tc.wantLine {
				t.Errorf("LineCount = %d, want %d", art.LineCount, tc.wantLine)
			}
			meta, err := s.LoadMeta("p", ref.ID)
			if err != nil {
				t.Fatalf("LoadMeta failed: %v", err)
			}
			if meta.LineCount != tc.wantLine {
				t.Errorf("LoadMeta.LineCount = %d, want %d", meta.LineCount, tc.wantLine)
			}
			if n, err := s.TotalLines("p", ref.ID); err != nil || n != tc.wantLine {
				t.Errorf("TotalLines = %d, %v; want %d, nil", n, err, tc.wantLine)
			}
			if got, want := collectLines(t, s, "p", ref.ID), strings.Split(tc.body, "\n"); !equalStrings(got, want) {
				t.Errorf("WalkBody = %q, want %q", got, want)
			}
		})
	}
}

func TestWalkBodyEarlyStop(t *testing.T) {
	s := mustDefaultStore(t)
	ref, err := s.Save("p", "a", "t", "", "l1\nl2\nl3\nl4\nl5")
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	var seen []string
	if err := s.WalkBody("p", ref.ID, func(lineNo int, line string) bool {
		seen = append(seen, fmt.Sprintf("%d:%s", lineNo, line))
		return lineNo < 3
	}); err != nil {
		t.Fatalf("WalkBody failed: %v", err)
	}
	if want := []string{"1:l1", "2:l2", "3:l3"}; !equalStrings(seen, want) {
		t.Errorf("seen = %q, want %q（lineNo=3 返回 false 后必须停）", seen, want)
	}
}

func TestUpdateSummaryKeepsMultilineBodyV2(t *testing.T) {
	s := mustDefaultStore(t)
	const fullText = "第一行\n第二行\n\n第四行\n"
	ref, err := s.Save("p", "repo_agent", "task1", "旧摘要", fullText)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if err := s.UpdateSummary("p", ref.ID, "新摘要"); err != nil {
		t.Fatalf("UpdateSummary failed: %v", err)
	}
	art, err := s.Load("p", ref.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if art.FullText != fullText {
		t.Errorf("FullText = %q, want %q", art.FullText, fullText)
	}
	if art.Summary != "新摘要" {
		t.Errorf("Summary = %q, want 新摘要", art.Summary)
	}
	if art.LineCount != 5 {
		t.Errorf("LineCount = %d, want 5", art.LineCount)
	}
	raw, err := os.ReadFile(filepath.Join(s.root, "p", ref.ID+".json"))
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !strings.Contains(string(raw), fullText) {
		t.Errorf("写回后正文原文丢了:\n%s", raw)
	}
}

func TestInvalidProjectIDsRejected(t *testing.T) {
	s := mustDefaultStore(t)
	invalid := []string{
		"../x", "..", ".", "a/b", `a\b`, "/abs",
		"a b", "proj-1", "proj.1", "中文项目", "p\x00q",
		strings.Repeat("a", 129),
	}
	guard := func(op string, err error) {
		if err == nil {
			t.Errorf("%s: 非法 projectID 应被拒，却成功了", op)
			return
		}
		if !strings.Contains(err.Error(), "invalid project id") {
			t.Errorf("%s: error = %v, want 'invalid project id'", op, err)
		}
	}
	for _, pid := range invalid {
		_, err := s.Save(pid, "a", "t", "", "x")
		guard("Save("+pid+")", err)
		_, err = s.Load(pid, testV1ID)
		guard("Load("+pid+")", err)
		_, err = s.LoadMeta(pid, testV1ID)
		guard("LoadMeta("+pid+")", err)
		err = s.WalkBody(pid, testV1ID, func(int, string) bool { return true })
		guard("WalkBody("+pid+")", err)
		err = s.UpdateSummary(pid, testV1ID, "s")
		guard("UpdateSummary("+pid+")", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.root), "x")); err == nil {
		t.Error("projectID 校验没挡住穿越：root 之外出现了目录 x")
	}
}

func TestSymlinkRejected(t *testing.T) {
	s := mustDefaultStore(t)

	if err := os.Symlink(t.TempDir(), filepath.Join(s.root, "linked")); err != nil {
		t.Fatalf("Symlink dir: %v", err)
	}
	if _, err := s.Save("linked", "a", "t", "", "x"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Save into symlink dir: err = %v, want refusing symlink", err)
	}
	if _, err := s.Load("linked", testV1ID); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Load from symlink dir: err = %v, want refusing symlink", err)
	}
	if _, err := s.LoadMeta("linked", testV1ID); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("LoadMeta from symlink dir: err = %v, want refusing symlink", err)
	}
	if err := s.WalkBody("linked", testV1ID, func(int, string) bool { return true }); err == nil ||
		!strings.Contains(err.Error(), "symlink") {
		t.Errorf("WalkBody from symlink dir: err = %v, want refusing symlink", err)
	}

	ref, err := s.Save("p", "a", "t", "", "真实文件里的正文")
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	linkID := "20260101-010203-deadbeef"
	if err := os.Symlink(filepath.Join(s.root, "p", ref.ID+".json"),
		filepath.Join(s.root, "p", linkID+".json")); err != nil {
		t.Fatalf("Symlink file: %v", err)
	}
	if _, err := s.Load("p", linkID); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Load symlinked file: err = %v, want refusing symlink", err)
	}
	if _, err := s.LoadMeta("p", linkID); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("LoadMeta symlinked file: err = %v, want refusing symlink", err)
	}
	if err := s.WalkBody("p", linkID, func(int, string) bool { return true }); err == nil ||
		!strings.Contains(err.Error(), "symlink") {
		t.Errorf("WalkBody symlinked file: err = %v, want refusing symlink", err)
	}
	if err := s.UpdateSummary("p", linkID, "s"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("UpdateSummary symlinked file: err = %v, want refusing symlink", err)
	}

	danglingID := "20260101-010203-0badf00d"
	if err := os.Symlink(filepath.Join(s.root, "p", "nowhere.json"),
		filepath.Join(s.root, "p", danglingID+".json")); err != nil {
		t.Fatalf("Symlink dangling: %v", err)
	}
	if _, err := s.Load("p", danglingID); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Load dangling symlink: err = %v, want refusing symlink", err)
	}
}
