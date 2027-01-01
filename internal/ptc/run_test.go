package ptc

import (
	"context"
	"strings"
	"testing"
)

//
//

const runTestScript = `from ptc import emit, read_file

def main() -> None:
    a = read_file(target_file="alpha.txt", max_lines=3)
    b = read_file(target_file="beta.txt", max_lines=3)
    emit({"lines": a["lines"] + b["lines"], "tools": 2})
`

const runBadScript = `from ptc import emit, read_file

def main() -> None:
    r = read_file(target_file="alpha.txt", max_lines=3)
    emit({"lines": r["warnings"]})
`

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
	if lines, _ := obj["lines"].(float64); lines != 6 {
		t.Errorf("emitted.lines = %v, want 6（两次 read_file 的聚合）", obj["lines"])
	}
	if tools, _ := obj["tools"].(float64); tools != 2 {
		t.Errorf("emitted.tools = %v, want 2", obj["tools"])
	}
}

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
