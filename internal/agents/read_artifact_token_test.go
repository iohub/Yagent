package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/agents/director"
	"yagent/internal/config"
	"yagent/internal/tokenutil"
)

// 本文件守 read_artifact 的 token 分页（[artifact] read_max_tokens，默认 2000）：
// 两阶段（rune 启发式候选 → tokenutil 精确校准）、降级路径（按 rune 封顶）、
// 首行防不进展保证、长单行 start_col 续读、v1 老 artifact 降级读、ctx 取消。
// 旧 rune 行为（read_max_tokens=0）的回归用例仍在 read_artifact_tool_test.go，
// 那份文件里的分页断言一律显式钉在 legacy 档上。

// withReadMaxTokens 临时把 [artifact] read_max_tokens 设为 tokens（0 = 退回旧 rune 行为），
// 测试结束恢复原值。read_artifact 的预算走全局配置（与 [blackboard] 同构的全局事实源），
// 所以每个碰分页语义的用例都得显式声明自己跑在哪一档上。
func withReadMaxTokens(t *testing.T, tokens int) {
	t.Helper()
	prev := config.GlobalArtifact()
	t.Cleanup(func() {
		// presence 两个键都置真：prev 里的 SearchMaxTokens 即使是 0（显式关闭）也要原样恢复，
		// 不能被"没写这个键"的默认值覆盖。
		config.SetGlobalArtifact(prev, config.ArtifactPresence{Section: true, ReadMaxTokens: true, SearchMaxTokens: true})
	})
	cfg := prev
	cfg.ReadMaxTokens = tokens
	config.SetGlobalArtifact(cfg,
		config.ArtifactPresence{Section: true, ReadMaxTokens: true, SearchMaxTokens: true})
}

// tokenTestLines 生成 n 行伪随机 ASCII 文本（每行 width 个字母 + 行号前缀）。
// 为什么要伪随机而不是 strings.Repeat：重复串会被 BPE 大幅压缩，token 估算失真，
// 分页边界就不可复现了。
func tokenTestLines(n, width int, seed uint32) []string {
	x := seed
	lines := make([]string, 0, n)
	for i := 0; i < n; i++ {
		var b strings.Builder
		for j := 0; j < width; j++ {
			x = x*1664525 + 1013904223
			b.WriteByte(byte('a' + (x>>24)%26))
		}
		lines = append(lines, fmt.Sprintf("%d %s", i+1, b.String()))
	}
	return lines
}

// readArtifactBody 取出一页输出的正文段：去掉头部展示行与尾部 [more: 提示。
// token 预算管的是正文（头部/尾部提示行是预算外的余量），所以断言预算时量这一段；
// 长单行的 [continue ...] 提示在正文行内，算正文。
func readArtifactBody(page string) string {
	if i := strings.IndexByte(page, '\n'); i >= 0 {
		page = page[i+1:]
	}
	if i := strings.LastIndex(page, "[more: "); i >= 0 {
		page = page[:i]
	}
	return page
}

// artifactLineFragment 从"单行 artifact"的一页输出里取回本页展示的正文片段。
// 输出形态：头部一行 → 正文行 `%*d: <fragment>[... marker]`（单行 artifact 没有 [more:]）。
func artifactLineFragment(page string) (string, bool) {
	i := strings.IndexByte(page, '\n')
	if i < 0 {
		return "", false
	}
	body := page[i+1:]
	if j := strings.IndexByte(body, '\n'); j >= 0 {
		body = body[:j]
	}
	colon := strings.Index(body, ": ")
	if colon < 0 {
		return "", false
	}
	frag := body[colon+2:]
	if k := strings.Index(frag, " ... [line "); k >= 0 {
		frag = frag[:k]
	}
	return frag, true
}

// TestReadArtifactTokenBudgetEnglish 英文正文按 token 预算分页：每页正文的
// tokenutil.EstimateTokens ≤ 预算（不读超），且给出 [more:] 续读坐标（也没读空）。
func TestReadArtifactTokenBudgetEnglish(t *testing.T) {
	withReadMaxTokens(t, 200)
	ref := saveTestArtifact(t, strings.Join(tokenTestLines(120, 120, 11), "\n"))

	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	body := readArtifactBody(out)
	if got := tokenutil.EstimateTokens(body); got > 200 {
		t.Errorf("正文 EstimateTokens = %d，超出 read_max_tokens=200", got)
	}
	if body == "" {
		t.Error("正文为空：预算再小也要输出首行")
	}
	if !strings.Contains(out, "[more: ") {
		t.Errorf("120 行英文远超预算，首屏应给出 [more:] 提示:\n%s", truncateForLog(out))
	}
}

// TestReadArtifactTokenBudgetChinese 中文正文按 token 预算分页（tiktoken 下中文约 1 token/rune，
// 降级路径下按 300 rune 封顶 —— 两种环境都必须守住 EstimateTokens(body) ≤ 300）。
func TestReadArtifactTokenBudgetChinese(t *testing.T) {
	withReadMaxTokens(t, 300)
	lines := make([]string, 150)
	for i := range lines {
		lines[i] = fmt.Sprintf("第%d行：这是一段用来测试 token 预算的中文正文内容，含数字 %d。", i+1, i*7)
	}
	ref := saveTestArtifact(t, strings.Join(lines, "\n"))

	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	body := readArtifactBody(out)
	if got := tokenutil.EstimateTokens(body); got > 300 {
		t.Errorf("中文正文 EstimateTokens = %d，超出 read_max_tokens=300", got)
	}
	if body == "" {
		t.Error("中文正文为空：预算再小也要输出首行")
	}
	if !strings.Contains(out, "[more: ") {
		t.Errorf("150 行中文远超预算，首屏应给出 [more:] 提示:\n%s", truncateForLog(out))
	}
}

// TestReadArtifactTokenBudgetMixed 中英混合 + JSON 行：每页正文守预算，且照续读坐标翻下一页
// 也守预算（校准不是只管第一页）。
func TestReadArtifactTokenBudgetMixed(t *testing.T) {
	withReadMaxTokens(t, 250)
	var lines []string
	for i := 0; i < 80; i++ {
		switch i % 3 {
		case 0:
			lines = append(lines, fmt.Sprintf("行 %d: mixed content with english words and 中文", i+1))
		case 1:
			lines = append(lines, fmt.Sprintf("{\"index\":%d,\"path\":\"/tmp/文件-%d.txt\",\"ok\":true}", i, i))
		default:
			lines = append(lines, tokenTestLines(1, 40, uint32(i+1))[0])
		}
	}
	ref := saveTestArtifact(t, strings.Join(lines, "\n"))

	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	if got := tokenutil.EstimateTokens(readArtifactBody(out)); got > 250 {
		t.Errorf("第一页正文 EstimateTokens = %d，超出 read_max_tokens=250", got)
	}
	next := readArtifactNextParams(ref.ID, out)
	if next == nil {
		t.Fatalf("80 行混合文本远超预算，却没有任何续读坐标:\n%s", truncateForLog(out))
	}
	out2 := callReadArtifact(t, next)
	if got := tokenutil.EstimateTokens(readArtifactBody(out2)); got > 250 {
		t.Errorf("第二页正文 EstimateTokens = %d，超出 read_max_tokens=250", got)
	}
}

// TestReadArtifactEveryPageWithinBudget 每一页正文都不超预算，且翻页必然收敛。
func TestReadArtifactEveryPageWithinBudget(t *testing.T) {
	withReadMaxTokens(t, 150)
	ref := saveTestArtifact(t, strings.Join(tokenTestLines(80, 90, 41), "\n"))

	params := map[string]interface{}{"id": ref.ID}
	pages := 0
	for params != nil {
		if pages > 100 {
			t.Fatalf("翻了 100 页还没读完（续读坐标在打转）: %v", params)
		}
		out := callReadArtifact(t, params)
		if got := tokenutil.EstimateTokens(readArtifactBody(out)); got > 150 {
			t.Errorf("第 %d 页正文 EstimateTokens = %d > 150", pages+1, got)
		}
		pages++
		params = readArtifactNextParams(ref.ID, out)
	}
	if pages < 2 {
		t.Errorf("80 行 × 90 字符远超 150 token 预算，竟然 %d 页读完 —— 分页没生效", pages)
	}
}

// TestReadArtifactTokenLongLineContinuation 超长单行在 token 预算下按 rune 窗口切片续读：
// 各页片段拼起来必须与原文逐字符相等（不重复、不丢失），且确实分了多页。
func TestReadArtifactTokenLongLineContinuation(t *testing.T) {
	withReadMaxTokens(t, 200)
	long := strings.Repeat("0123456789abcdefghij", 600) // 12000 runes，单行
	ref := saveTestArtifact(t, long)

	var got strings.Builder
	params := map[string]interface{}{"id": ref.ID}
	pages := 0
	for params != nil {
		if pages >= 200 {
			t.Fatalf("单行续读翻了 200 页还没读完（start_col 没前进）")
		}
		out := callReadArtifact(t, params)
		frag, ok := artifactLineFragment(out)
		if !ok {
			t.Fatalf("第 %d 页没能解析出正文行:\n%s", pages+1, truncateForLog(out))
		}
		got.WriteString(frag)
		pages++
		params = readArtifactNextParams(ref.ID, out)
	}
	if got.String() != long {
		t.Errorf("续读拼接 != 原文：got %d runes, want %d runes",
			len([]rune(got.String())), len([]rune(long)))
	}
	if pages < 2 {
		t.Errorf("12000 rune 的单行在 200 token 预算下只用 %d 页读完 —— 分页没生效", pages)
	}
}

// TestReadArtifactTinyBudgetStillProgresses 预算小到 1 token 也必须输出首行并给出前进一格的坐标：
// 否则模型会在同一个 start_line/start_col 上无限打转。
func TestReadArtifactTinyBudgetStillProgresses(t *testing.T) {
	withReadMaxTokens(t, 1)
	ref := saveTestArtifact(t, "hello world this is line one\nsecond line\nthird line")

	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	if !strings.Contains(out, "showing 1-1") {
		t.Errorf("1 token 预算下首行仍必须输出（showing 1-1）:\n%s", out)
	}
	if !strings.Contains(out, "[continue with start_line=1 start_col=2]") {
		t.Errorf("1 token 预算下必须给出前进一格（start_col=2）的续读坐标:\n%s", out)
	}
}

// TestReadArtifactLegacyRuneModeStillAvailable read_max_tokens=0 退回旧 rune 预算：
// 同一份 60 行 × ~300 rune 的正文，legacy 一次读完（< 24000 rune），token 模式要分页。
func TestReadArtifactLegacyRuneModeStillAvailable(t *testing.T) {
	ref := saveTestArtifact(t, strings.Join(tokenTestLines(60, 300, 23), "\n"))

	withReadMaxTokens(t, 0)
	legacy := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	if !strings.HasPrefix(legacy, fmt.Sprintf("artifact %s | agent: coding | 60 lines | showing 1-60", ref.ID)) {
		t.Errorf("legacy 模式应一次读完 60 行:\n%s", truncateForLog(legacy))
	}
	if strings.Contains(legacy, "[more: ") {
		t.Errorf("legacy 模式不该分页（60×~300 rune < 24000 rune 预算）:\n%s", truncateForLog(legacy))
	}

	withReadMaxTokens(t, 2000)
	modern := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	if !strings.Contains(modern, "[more: ") {
		t.Errorf("token 模式（2000）应把这 ~18000 rune 的正文分页:\n%s", truncateForLog(modern))
	}
}

// TestReadArtifactFallbackCapsByRunes tokenutil 降级（len/4 对中文约 4 倍低估）时不信任
// EstimateTokens，改按 read_max_tokens 个 rune 的保守上限截断。
func TestReadArtifactFallbackCapsByRunes(t *testing.T) {
	orig := artifactFallbackProbe
	artifactFallbackProbe = func() bool { return true }
	t.Cleanup(func() { artifactFallbackProbe = orig })

	withReadMaxTokens(t, 200)
	ref := saveTestArtifact(t, strings.Join(tokenTestLines(40, 100, 5), "\n"))

	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	body := readArtifactBody(out)
	if got := len([]rune(body)); got > 200 {
		t.Errorf("降级路径应按 read_max_tokens 个 rune 封顶：正文 %d runes > 200", got)
	}
	if !strings.Contains(out, "[more: ") {
		t.Errorf("降级路径也应分页（40 行远超 200 rune）:\n%s", truncateForLog(out))
	}
	if got := tokenutil.EstimateTokens(body); got > 200 {
		t.Errorf("降级路径的保守上限失效：EstimateTokens(body) = %d > 200", got)
	}
}

// TestReadArtifactV1ArtifactStillPages v1 老 artifact（整份 JSON，WalkBody 走降级路径）
// 仍能按 token 预算正确分页并取回最后一行。
func TestReadArtifactV1ArtifactStillPages(t *testing.T) {
	withReadMaxTokens(t, 500)
	root := t.TempDir()
	t.Setenv("YAGENT_ARTIFACT_ROOT", root)

	const id = "20250101-000000-deadbeef"
	projectID := director.ComputeProjectID(currentProjectPath())
	dir := filepath.Join(root, projectID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lines := make([]string, 300)
	for i := range lines {
		lines[i] = fmt.Sprintf("v1 line %d %s", i+1, tokenTestLines(1, 40, uint32(i+1))[0])
	}
	fullText := strings.Join(lines, "\n")
	v1 := map[string]interface{}{
		"schema_version": 1,
		"id":             id,
		"agent":          "coding",
		"task":           "legacy",
		"project_id":     projectID,
		"summary":        "",
		"full_text":      fullText,
		"char_count":     len([]rune(fullText)),
		"created_at":     "2025-01-01T00:00:00Z",
	}
	raw, err := json.Marshal(v1)
	if err != nil {
		t.Fatalf("marshal v1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600); err != nil {
		t.Fatalf("write v1: %v", err)
	}

	all := readArtifactAll(t, id)
	if !strings.HasPrefix(all, fmt.Sprintf("artifact %s | agent: coding | 300 lines", id)) {
		t.Errorf("v1 artifact 头部不对:\n%s", truncateForLog(all))
	}
	if !strings.Contains(all, "v1 line 300 ") {
		t.Errorf("v1 artifact 翻页没取回最后一行:\n%s", truncateForLog(all))
	}
}

// TestReadArtifactEmptyAndBlankLines 空正文（算 1 行空行）与含空行的多行文本：
// 不 panic、行号正确、末页不输出 [more:]。
func TestReadArtifactEmptyAndBlankLines(t *testing.T) {
	withReadMaxTokens(t, 2000)

	emptyRef := saveTestArtifact(t, "")
	out := callReadArtifact(t, map[string]interface{}{"id": emptyRef.ID})
	if !strings.HasPrefix(out, fmt.Sprintf("artifact %s | agent: coding | 1 lines | showing 1-1", emptyRef.ID)) {
		t.Errorf("空正文头部不对:\n%s", out)
	}
	if strings.Contains(out, "[more:") || strings.Contains(out, "[continue") {
		t.Errorf("空正文不该有续读提示:\n%s", out)
	}

	ref := saveTestArtifact(t, "alpha\n\n\nomega")
	out2 := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	if !strings.HasPrefix(out2, fmt.Sprintf("artifact %s | agent: coding | 4 lines | showing 1-4", ref.ID)) {
		t.Errorf("含空行文本头部不对:\n%s", out2)
	}
	for _, want := range []string{"1: alpha\n", "2: \n", "3: \n", "4: omega\n"} {
		if !strings.Contains(out2, want) {
			t.Errorf("缺行 %q:\n%s", want, out2)
		}
	}
	if strings.Contains(out2, "[more:") {
		t.Errorf("末页不该输出 [more:]:\n%s", out2)
	}
}

// TestReadArtifactTokenModeHonoursMaxLines 显式 max_lines 是额外的行数上限：
// 预算富余时它照样生效（与 token 预算取更小者）。
func TestReadArtifactTokenModeHonoursMaxLines(t *testing.T) {
	withReadMaxTokens(t, 20000)
	ref := saveTestArtifact(t, multLines(30))

	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID, "max_lines": float64(5)})
	if !strings.HasPrefix(out, fmt.Sprintf("artifact %s | agent: coding | 30 lines | showing 1-5", ref.ID)) {
		t.Errorf("max_lines 没生效:\n%s", out)
	}
	if !strings.Contains(out, "[more: 25 lines left; continue with start_line=6]") {
		t.Errorf("缺 more 提示:\n%s", out)
	}
}

// TestReadArtifactHonoursContextCancel ctx 被取消时尽早结束，并以文本写明原因。
func TestReadArtifactHonoursContextCancel(t *testing.T) {
	withReadMaxTokens(t, 2000)
	ref := saveTestArtifact(t, strings.Join(tokenTestLines(800, 100, 3), "\n"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := executeReadArtifact(ctx, map[string]interface{}{"id": ref.ID})
	if err != nil {
		t.Fatalf("handler 不应返回 Go error: %v", err)
	}
	s, _ := out.(string)
	if !strings.Contains(s, "canceled") {
		t.Errorf("ctx 取消没有被反映到输出里: %q", truncateForLog(s))
	}
}

// TestFitRenderedLines 行边界二分的三档行为：全装下 / 砍到部分 / 首行自身超预算返回 1。
// 同时钉住降级度量的口径（rune 数而非 len/4）。
func TestFitRenderedLines(t *testing.T) {
	runeMeasure := artifactPageMeasure(true)
	lines := []string{"aaaa\n", "bbbb\n", "cccc\n"} // 每行 5 rune

	if got := artifactPageMeasure(true)("中文abc"); got != 5 {
		t.Errorf("降级度量应是 rune 数（5），got %d", got)
	}
	if got := fitRenderedLines(runeMeasure, lines, 100); got != 3 {
		t.Errorf("预算富余应保留全部 3 行，got %d", got)
	}
	if got := fitRenderedLines(runeMeasure, lines, 12); got != 2 {
		t.Errorf("预算 12 rune 应保留 2 行（10 rune），got %d", got)
	}
	if got := fitRenderedLines(runeMeasure, lines, 3); got != 1 {
		t.Errorf("首行自身超预算也应保留 1 行（首行保证），got %d", got)
	}
	if got := fitRenderedLines(runeMeasure, nil, 10); got != 0 {
		t.Errorf("空候选应返回 0，got %d", got)
	}
}

// TestResolveReadArtifactBudget read_max_tokens 的三档语义：0 = 旧 rune 行为、
// 正数 = token 预算、负数 = 显式错误（连一个 rune 都容不下，不能静默返回空正文）。
func TestResolveReadArtifactBudget(t *testing.T) {
	if b, legacy, err := resolveReadArtifactBudget(0); err != nil || !legacy || b != 0 {
		t.Errorf("0 应解释为旧 rune 行为：budget=%d legacy=%v err=%v", b, legacy, err)
	}
	if b, legacy, err := resolveReadArtifactBudget(2000); err != nil || legacy || b != 2000 {
		t.Errorf("2000 应解释为 token 预算：budget=%d legacy=%v err=%v", b, legacy, err)
	}
	if _, _, err := resolveReadArtifactBudget(-1); err == nil {
		t.Error("负预算必须报错（不能静默返回空正文）")
	}
}
