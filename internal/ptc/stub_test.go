package ptc

import (
	"strings"
	"testing"

	"yagent/internal/toolspec"
)

func TestRenderStubHasHeaderAndToolSignatures(t *testing.T) {
	stub := RenderStub(testManifest())

	for _, want := range []string{
		"from typing import Any, Literal, TypedDict",
		"def emit(value: object) -> None: ...",
		"def log(msg: str) -> None: ...",
		"ARGS: dict[str, Any]",
		"class ToolError(Exception): ...",
		// read_file 的结果类型与字段类型映射
		"class ReadFileResult(TypedDict, total=False):",
		"    content: str",
		"    lines: int",
		"    truncated: bool",
		// 强制关键字参数：必填无默认，可选 = ...
		"def read_file(*, max_lines: int = ..., start_line: int = ..., target_file: str) -> ReadFileResult: ...",
		// enum → Literal
		`mode: Literal["literal", "regex"] = ...`,
		"def search_by_regex(*, mode: Literal[\"literal\", \"regex\"] = ..., query: str, search_directory: str = ...) -> SearchByRegexResult: ...",
		"class SearchByRegexResult(TypedDict, total=False):",
		"    matches: list[Any]",
		"    count: int",
	} {
		if !strings.Contains(stub, want) {
			t.Errorf("存根缺少片段：%q\n---\n%s", want, stub)
		}
	}
}

func TestRenderStubNoLiteralImportWhenNoEnum(t *testing.T) {
	m := BuildManifest(testCatalogEntries()[:1]) // 只要 read_file（没有 enum）
	stub := RenderStub(m)
	if strings.Contains(stub, "Literal") {
		t.Errorf("没有 enum 时不该出现 Literal：\n%s", stub)
	}
	if !strings.Contains(stub, "from typing import Any, TypedDict") {
		t.Errorf("import 行不对：\n%s", stub)
	}
}

func TestRenderStubEmptyProperties(t *testing.T) {
	m := BuildManifest([]toolspec.PTCatalogEntry{{Name: "x"}})
	stub := RenderStub(m)
	if !strings.Contains(stub, "class XResult(TypedDict, total=False):\n    pass\n") {
		t.Errorf("无字段工具应渲染 pass 主体：\n%s", stub)
	}
	if !strings.Contains(stub, "def x() -> XResult: ...") {
		t.Errorf("无参数工具应当是 def x() -> XResult：\n%s", stub)
	}
}
