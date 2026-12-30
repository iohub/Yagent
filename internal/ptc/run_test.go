package ptc

import (
	"context"
	"strings"
	"testing"
)

// 本文件是 run.go 六个高层函数的直接单测。
//
// 之前只有 CheckSource 有测试：WriteScript / EditScript / ReadScript / RunScript 全包着
// flock + 加固路径 + 校验缓存 + 子进程协议，一条都没被单独验过 —— 谁把 base_sha256 的
// 比对顺序写反、谁把 ReadScript 的行号去掉，都不会有测试变红。
//
// 两个纪律：
//   - 每个用例先 testRoot(t) 把脚本根挪到 t.TempDir()（真实 /tmp/ptc 不允许被测试写）；
//   - testRoot 改的是包内 var rootDir，所以本包用例一律不 t.Parallel。

// runTestScript 能过 L0–L5，且会回调两次 read_file 再 emit 聚合结果：
// 两次调用既是「脚本真的能回调工具」的证明，也是 stats.tool_calls 的取值来源。
const runTestScript = `from ptc import emit, read_file

def main() -> None:
    a = read_file(target_file="alpha.txt", max_lines=3)
    b = read_file(target_file="beta.txt", max_lines=3)
    emit({"lines": a["lines"] + b["lines"], "tools": 2})
`

// runBadScript 的字段名不在 read_file 的 output schema 里（没有 warnings），
// 用来钉住「静态校验不过的脚本一个字节都不许执行」。
const runBadScript = `from ptc import emit, read_file

def main() -> None:
    r = read_file(target_file="alpha.txt", max_lines=3)
    emit({"lines": r["warnings"]})
`

// TestWriteScriptRejectsOverwriteWithoutFlag 钉住 ptc_write 的两段语义：
// 已存在且 overwrite=false → Exists（引导改用 ptc_edit，而不是悄悄覆盖）；
// overwrite=true → 写入并换出新的 sha256。
func TestWriteScriptRejectsOverwriteWithoutFlag(t *testing.T) {
	testRoot(t)
	requireRunner(t)
	m, lim := testManifest(), DefaultLimits()

	first, err := WriteScript(testProject, "inventory", runTestScript, false, lim, m)
	if err != nil {
		t.Fatalf("首次 WriteScript：%v", err)
	}
	if !first.OK || len(first.SHA256) != 64 {
		t.Fatalf("首次写入回执不对：%+v", first)
	}
	if !first.Check.OK {
		t.Errorf("合法脚本的 check 应当 ok：%+v", first.Check.Diagnostics)
	}
	if first.Lines != countLines(runTestScript) {
		t.Errorf("Lines = %d, want %d", first.Lines, countLines(runTestScript))
	}

	if _, err := WriteScript(testProject, "inventory", runTestScript, false, lim, m); CodeOf(err) != CodeExists {
		t.Fatalf("重复写入的 code = %q（err=%v）, want %q", CodeOf(err), err, CodeExists)
	}

	second, err := WriteScript(testProject, "inventory", runTestScript+"\n# v2\n", true, lim, m)
	if err != nil {
		t.Fatalf("overwrite=true 的 WriteScript：%v", err)
	}
	if second.SHA256 == first.SHA256 {
		t.Error("换了源文却还是同一个 sha256")
	}
}

// TestEditScriptStaleBaseIsRejected 钉住 base_sha256 的乐观锁：拿旧 sha 改必须是 Stale，
// 而且文件一个字节都不许动（宁可让模型先 ptc_read，也不能拿旧内容改错地方）。
func TestEditScriptStaleBaseIsRejected(t *testing.T) {
	testRoot(t)
	requireRunner(t)
	m, lim := testManifest(), DefaultLimits()

	wrote, err := WriteScript(testProject, "inventory", runTestScript, false, lim, m)
	if err != nil {
		t.Fatalf("WriteScript：%v", err)
	}
	before, err := ReadScript(testProject, "inventory", 0, 0)
	if err != nil {
		t.Fatalf("ReadScript：%v", err)
	}

	edits := []Edit{{Find: `"tools": 2`, Replace: `"tools": 3`}}
	_, err = EditScript(testProject, "inventory", strings.Repeat("0", 64), edits, lim, m)
	if CodeOf(err) != CodeStale {
		t.Fatalf("过期 base_sha256 的 code = %q（err=%v）, want %q", CodeOf(err), err, CodeStale)
	}
	if strings.HasPrefix(wrote.SHA256, "0000") {
		t.Fatal("夹具打脸：真 sha256 不该以 0000 开头，否则 Stale 断言可能是巧合")
	}

	after, err := ReadScript(testProject, "inventory", 0, 0)
	if err != nil {
		t.Fatalf("ReadScript：%v", err)
	}
	if after.SHA256 != before.SHA256 || after.Content != before.Content {
		t.Error("被拒的编辑仍然改动了脚本")
	}
}

// TestEditScriptAppliesFixAndRechecks：唯一命中的 find/replace 生效、应用条数、diff、
// 新 sha256 与紧接着的校验结果都要一起变。
func TestEditScriptAppliesFixAndRechecks(t *testing.T) {
	testRoot(t)
	requireRunner(t)
	m, lim := testManifest(), DefaultLimits()

	wrote, err := WriteScript(testProject, "inventory", runBadScript, false, lim, m)
	if err != nil {
		t.Fatalf("WriteScript：%v", err)
	}
	if wrote.Check.OK {
		t.Fatal("夹具打脸：坏脚本的 check 不该 ok")
	}
	if len(wrote.Check.Diagnostics.Issues) == 0 || wrote.Check.Diagnostics.Issues[0].Kind != "UnknownResultField" {
		t.Fatalf("坏脚本的诊断不对：%+v", wrote.Check.Diagnostics.Issues)
	}

	edited, err := EditScript(testProject, "inventory", wrote.SHA256, []Edit{{
		Find:    `r["warnings"]`,
		Replace: `r["lines"]`,
	}}, lim, m)
	if err != nil {
		t.Fatalf("EditScript：%v", err)
	}
	if !edited.OK || edited.Applied != 1 {
		t.Errorf("编辑回执不对：%+v", edited)
	}
	if edited.SHA256 == wrote.SHA256 {
		t.Error("内容改了但 sha256 没变")
	}
	if !strings.Contains(edited.Diff, "-") || !strings.Contains(edited.Diff, "+") {
		t.Errorf("Diff 不是 unified 风格：\n%s", edited.Diff)
	}
	if !edited.Check.OK {
		t.Errorf("修正后的脚本应当通过校验：%+v", edited.Check.Diagnostics.Issues)
	}
}

// TestReadScriptIsNumberedAndCarriesSHA：ptc_read 的回执必须自带行号与当前 sha256
// （下一次 ptc_edit 的 base_sha256 全靠它），窗口化时 TotalLines/Truncated 也要对。
func TestReadScriptIsNumberedAndCarriesSHA(t *testing.T) {
	testRoot(t)
	requireRunner(t)
	m, lim := testManifest(), DefaultLimits()

	wrote, err := WriteScript(testProject, "inventory", runTestScript, false, lim, m)
	if err != nil {
		t.Fatalf("WriteScript：%v", err)
	}

	all, err := ReadScript(testProject, "inventory", 0, 0)
	if err != nil {
		t.Fatalf("ReadScript：%v", err)
	}
	if all.SHA256 != wrote.SHA256 {
		t.Errorf("ReadScript 的 sha256 = %s, want %s", all.SHA256, wrote.SHA256)
	}
	if all.TotalLines != countLines(runTestScript) || all.Truncated {
		t.Errorf("全量读的窗口不对：total=%d truncated=%v", all.TotalLines, all.Truncated)
	}
	firstLine := strings.SplitN(all.Content, "\n", 2)[0]
	if firstLine != "1\tfrom ptc import emit, read_file" {
		t.Errorf("首行没有行号化：%q", firstLine)
	}

	window, err := ReadScript(testProject, "inventory", 3, 2)
	if err != nil {
		t.Fatalf("ReadScript 窗口：%v", err)
	}
	if window.StartLine != 3 || window.EndLine != 4 || !window.Truncated {
		t.Errorf("窗口参数不对：start=%d end=%d truncated=%v",
			window.StartLine, window.EndLine, window.Truncated)
	}
	lines := strings.Split(strings.TrimRight(window.Content, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "3\t") || !strings.HasPrefix(lines[1], "4\t") {
		t.Errorf("窗口内容不对：%q", window.Content)
	}
}

// TestRunScriptWithFakePort 是 ptc_run 的主路径：脚本回调两次工具、把两次结果聚合成一条
// emit。统计由宿主侧自己数（不信 runner 自报），所以 ToolCalls 能钉住「脚本真的调了两次」。
func TestRunScriptWithFakePort(t *testing.T) {
	testRoot(t)
	requireRunner(t)
	m, lim := testManifest(), DefaultLimits()

	if _, err := WriteScript(testProject, "inventory", runTestScript, false, lim, m); err != nil {
		t.Fatalf("WriteScript：%v", err)
	}

	port := &fakePort{}
	res, err := RunScript(context.Background(), testProject, "inventory", "main", nil, m, port, lim)
	if err != nil {
		t.Fatalf("RunScript：%v", err)
	}
	if !res.OK {
		t.Fatalf("RunScript 失败：%+v", res.Error)
	}
	if res.Stats.ToolCalls != 2 || res.Stats.DistinctTools != 1 {
		t.Errorf("Stats = %+v, want tool_calls=2 distinct_tools=1", res.Stats)
	}
	if got := port.callCount(); got != 2 {
		t.Errorf("port 收到 %d 次回调, want 2", got)
	}
	if len(res.Emitted) != 1 {
		t.Fatalf("Emitted = %+v, want 1 条", res.Emitted)
	}
	obj, ok := res.Emitted[0].(map[string]interface{})
	if !ok {
		t.Fatalf("emitted[0] 不是对象：%T", res.Emitted[0])
	}
	// fakePort 的默认答复是 {"content":"hello","lines":3} → 3 + 3 = 6。
	if lines, _ := obj["lines"].(float64); lines != 6 {
		t.Errorf("emitted.lines = %v, want 6（两次 read_file 的聚合）", obj["lines"])
	}
	if tools, _ := obj["tools"].(float64); tools != 2 {
		t.Errorf("emitted.tools = %v, want 2", obj["tools"])
	}
}

// TestRunScriptRefusesUncheckedSource 钉住「未校验的代码永远不跑」（§8）：
// 校验不过的脚本返回诊断，且工具端口一次都没被回调。
func TestRunScriptRefusesUncheckedSource(t *testing.T) {
	testRoot(t)
	requireRunner(t)
	m, lim := testManifest(), DefaultLimits()

	if _, err := WriteScript(testProject, "inventory", runBadScript, false, lim, m); err != nil {
		t.Fatalf("WriteScript：%v", err)
	}
	port := &fakePort{}
	res, err := RunScript(context.Background(), testProject, "inventory", "main", nil, m, port, lim)
	if err != nil {
		t.Fatalf("RunScript：%v", err)
	}
	if res.OK {
		t.Fatal("校验不过的脚本却跑成功了")
	}
	found := false
	for _, it := range res.Diagnostics.Issues {
		if it.Kind == "UnknownResultField" {
			found = true
		}
	}
	if !found {
		t.Errorf("没带回 UnknownResultField 诊断：%+v", res.Diagnostics.Issues)
	}
	if got := port.callCount(); got != 0 {
		t.Errorf("未通过校验的脚本仍然回调了 %d 次工具", got)
	}
}
