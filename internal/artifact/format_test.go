package artifact

// format_test.go — 落盘格式 v2（front-matter + 原文 body）的编解码、读取口与安全校验。
//
// 与 store_test.go 的分工：那边守 Save/Load 的既有契约（字段等价、权限、原子写、
// ID 白名单），这边守格式本身 —— v1 读兼容、v2 原文 round-trip、LoadMeta/WalkBody/
// TotalLines 三个新读取口、以及 projectID 白名单与 symlink 拒绝。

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

// seedV1Artifact 把一份 v1 老格式文件（整份 Artifact 的 JSON，full_text 在字段里）
// 直接写到 {root}/{projectID}/{id}.json，模拟磁盘上的存量数据。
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

// collectLines 用 WalkBody 收集正文的全部行。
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

// equalStrings 逐项比较两个字符串切片（nil 与空切片视为相等）。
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

// TestV1LegacyFileStillReadable 磁盘上的 v1 老文件在 v2 落地后仍能 Load/LoadMeta/WalkBody，
// 且不会被顺手改写（SchemaVersion 如实报 1）。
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

// TestUpdateSummaryUpgradesV1ToV2 对 v1 老文件 UpdateSummary：正文原文不丢，
// 文件自然升级成 v2（允许且可接受）。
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

// TestV2RoundTripByteExact v2 写入→读回逐字节等价：多行、中文、引号、<>& 与远超
// bufio 缓冲的超长单行都不得变形（尾换行也不增删）。
func TestV2RoundTripByteExact(t *testing.T) {
	s := mustDefaultStore(t)

	var b strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "第%d行: line \"quoted-%d\" <tag>&amp; it's fine\n", i, i)
	}
	longLine := strings.Repeat("超长单行", 60000) // 24 万 rune，远超 64KB 的 bufio 缓冲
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

	const wantLines = 301 // 300 条带换行的行 + 末尾那条超长单行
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

// TestV2FileBodyIsRawText 落盘文件里正文是原文：换行是真的换行（可以 ripgrep 跨行），
// 引号与 <>& 不做 JSON 转义；front-matter 里不再内联 full_text。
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
	// 每一行都独占一行：这是「ripgrep 能按行匹配到正文」的前提。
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

// TestLoadMetaV2ReturnsMetaOnly LoadMeta 只回元数据（FullText 恒空），其余字段与 Load 一致。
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

// TestLineCountAndWalkSemantics 行数口径与 len(strings.Split(fullText, "\n")) 一致
// （空正文算 1 行、以换行收尾多算一个末尾空行），WalkBody 的行序列逐项对齐。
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

// TestWalkBodyEarlyStop fn 返回 false 即刻停止：后续行不再回调。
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

// TestUpdateSummaryKeepsMultilineBodyV2 v2 下 UpdateSummary 后正文（含换行）逐字节不变，
// 落盘文件里依旧是原文。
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

// TestInvalidProjectIDsRejected 非法 projectID（穿越形态、路径分隔符、空白、白名单外字符、
// 超长）在所有入口一律被拒 —— projectID 与 id 一样是路径的一段，必须强校验。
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
	// "../x" 不能把任何东西写到 root 之外。
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.root), "x")); err == nil {
		t.Error("projectID 校验没挡住穿越：root 之外出现了目录 x")
	}
}

// TestSymlinkRejected 项目目录或 artifact 文件是 symlink（含悬空链接）时读写都拒。
func TestSymlinkRejected(t *testing.T) {
	s := mustDefaultStore(t)

	// 1) 项目目录是 symlink → 读写都拒，绝不跟着它走。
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

	// 2) 目标文件是 symlink → 读写都拒。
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

	// 3) 悬空 symlink 也不许被当成 not-found 放过去（否则行为取决于目标是否存在）。
	danglingID := "20260101-010203-0badf00d"
	if err := os.Symlink(filepath.Join(s.root, "p", "nowhere.json"),
		filepath.Join(s.root, "p", danglingID+".json")); err != nil {
		t.Fatalf("Symlink dangling: %v", err)
	}
	if _, err := s.Load("p", danglingID); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Load dangling symlink: err = %v, want refusing symlink", err)
	}
}
