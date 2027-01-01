"""dist/bin/ptc_runner.py 的协议与校验测试（stdlib unittest，subprocess 驱动）。

运行：

    python3 -m unittest discover -s ptc/tests -t .

测试方式：真的用 `python3 -I -S -B dist/bin/ptc_runner.py --check/--run`
拉起子进程，通过 stdin 写 JSON-lines 帧、读 stdout 帧解析后断言 —— 也就是
宿主（Go 侧）将来要做的事，一字不差。runner 模块另用 importlib 按路径加载，
只用来读常量与直接调 validate_source 纯函数（不复制代码）。
"""

import importlib.util
import json
import os
import select
import subprocess
import sys
import time
import unittest

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
RUNNER_PATH = os.path.join(REPO_ROOT, "dist", "bin", "ptc_runner.py")


def _load_runner_module():
    spec = importlib.util.spec_from_file_location("ptc_runner_under_test", RUNNER_PATH)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


runner_mod = _load_runner_module()

# 测试夹具：两个工具，字段与 docs/ptc-design.md 的 read_file 示例一致。
TOOLS = [
    {
        "name": "read_file",
        "description": "读取文件（带行号窗口）",
        "params": {
            "type": "object",
            "properties": {
                "target_file": {"type": "string"},
                "start_line": {"type": "integer", "minimum": 1},
                "max_lines": {"type": "integer", "minimum": 1, "maximum": 500},
            },
            "required": ["target_file"],
        },
        "output": {
            "type": "object",
            "properties": {
                "content": {"type": "string"},
                "lines": {"type": "integer"},
                "start_line": {"type": "integer"},
                "end_line": {"type": "integer"},
                "total_lines": {"type": "integer"},
                "truncated": {"type": "boolean"},
                "warning": {"type": "string"},
            },
        },
    },
    {
        "name": "search_by_regex",
        "description": "正则搜索",
        "params": {
            "type": "object",
            "properties": {
                "query": {"type": "string", "minLength": 1},
                "search_directory": {"type": "string"},
                "mode": {"type": "string", "enum": ["literal", "regex"]},
            },
            "required": ["query"],
        },
        "output": {
            "type": "object",
            "properties": {
                "matches": {"type": "array"},
                "count": {"type": "integer"},
            },
        },
    },
]

LIMITS = {
    "max_script_bytes": 24576,
    "max_lines": 800,
    "max_tool_calls": 32,
    "max_emit_bytes": 16384,
    "max_result_bytes": 262144,
    "max_diagnostics": 20,
    "max_diag_bytes": 4096,
    "memory_limit_mb": 0,
}

# 一个最小合法脚本：合法 import + 零参 -> None 的 main + emit。
GOOD_SCRIPT = (
    "from ptc import emit\n"
    "\n"
    "def main() -> None:\n"
    "    emit({\"ok\": True})\n"
)

# 追加在「坏语句」后面，凑出一个结构完整的脚本（避免 L2 结构噪音）。
GOOD_TAIL = "\n\ndef main() -> None:\n    emit({\"ok\": True})\n"


def python_executable():
    return sys.executable or "python3"


def make_init(entry="main", tools=None, limits=None, args=None):
    return {
        "type": "init",
        "entry": entry,
        "args": args if args is not None else {},
        "tools": TOOLS if tools is None else tools,
        "limits": dict(LIMITS) if limits is None else limits,
    }


def _frames_from_bytes(raw):
    frames = []
    for line in raw.decode("utf-8").splitlines():
        line = line.strip()
        if line:
            frames.append(json.loads(line))
    return frames


def check_source(source, init=None):
    """--check：返回 (CompletedProcess, frames)。"""
    payload = (
        json.dumps(init if init is not None else make_init(), ensure_ascii=False) + "\n"
        + json.dumps({"type": "source", "text": source}, ensure_ascii=False) + "\n"
    )
    proc = subprocess.run(
        [python_executable(), "-I", "-S", "-B", RUNNER_PATH, "--check"],
        input=payload.encode("utf-8"),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=30,
    )
    return proc, _frames_from_bytes(proc.stdout)


def _read_stdout_line(fd, buffer, deadline, frames_so_far):
    """从原始 fd 读一整行（select 超时保护，避免 runner 挂死拖住测试）。"""
    while b"\n" not in buffer:
        remaining = deadline - time.time()
        if remaining <= 0:
            raise AssertionError("ptc_runner --run 超时未输出（已收到帧: %r）" % (frames_so_far,))
        ready, _, _ = select.select([fd], [], [], remaining)
        if not ready:
            continue
        chunk = os.read(fd, 65536)
        if not chunk:
            if buffer:
                return buffer, b""
            return None, b""
        buffer += chunk
    index = buffer.index(b"\n")
    return buffer[:index], buffer[index + 1:]


def run_script(source, init=None, handler=None, timeout=30):
    """--run：按协议回 tool_result，返回 (frames, stderr, returncode)。

    handler(call_frame) -> {"ok": True, "result": ...} 或
                           {"ok": False, "error": {"code": ..., "message": ...}}
    """
    proc = subprocess.Popen(
        [python_executable(), "-I", "-S", "-B", RUNNER_PATH, "--run"],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        bufsize=0,
    )
    payload = (
        json.dumps(init if init is not None else make_init(), ensure_ascii=False) + "\n"
        + json.dumps({"type": "source", "text": source}, ensure_ascii=False) + "\n"
    )
    proc.stdin.write(payload.encode("utf-8"))
    proc.stdin.flush()
    frames = []
    buffer = b""
    deadline = time.time() + timeout
    fd = proc.stdout.fileno()
    try:
        while True:
            line, buffer = _read_stdout_line(fd, buffer, deadline, frames)
            if line is None:
                break
            text = line.strip()
            if not text:
                continue
            frame = json.loads(text.decode("utf-8"))
            frames.append(frame)
            kind = frame.get("type")
            if kind == "tool_call":
                if handler is not None:
                    reply = dict(handler(frame))
                else:
                    reply = {"ok": True, "result": {"lines": 1}}
                reply.setdefault("id", frame["id"])
                reply["type"] = "tool_result"
                proc.stdin.write((json.dumps(reply, ensure_ascii=False) + "\n").encode("utf-8"))
                proc.stdin.flush()
            elif kind in ("done", "error", "check_failed"):
                break
        try:
            proc.stdin.close()
        except OSError:
            pass
        proc.wait(timeout=10)
        stderr = proc.stderr.read().decode("utf-8", "replace")
    except BaseException:
        proc.kill()
        proc.wait()
        proc.stdout.close()
        proc.stderr.close()
        raise
    proc.stdout.close()
    proc.stderr.close()
    return frames, stderr, proc.returncode


class _RunnerTestCase(unittest.TestCase):
    maxDiff = None

    def frames_check(self, source, init=None):
        proc, frames = check_source(source, init)
        self.assertEqual(proc.returncode, 0,
                         "stderr: %s" % proc.stderr.decode("utf-8", "replace"))
        return frames

    def assert_check_ok(self, source, init=None):
        frames = self.frames_check(source, init)
        self.assertEqual(frames, [{"type": "check_ok"}])
        return frames

    def assert_check_failed(self, source, init=None):
        frames = self.frames_check(source, init)
        self.assertEqual(len(frames), 1, frames)
        self.assertEqual(frames[0].get("type"), "check_failed", frames)
        issues = frames[0].get("issues")
        self.assertTrue(issues, "check_failed 必须带非空 issues")
        for item in issues:
            self.assertIsInstance(item.get("kind"), str)
            self.assertTrue(item["kind"])
            self.assertIsInstance(item.get("message"), str)
            self.assertTrue(item["message"])
            self.assertIsInstance(item.get("line"), int)
            self.assertGreaterEqual(item["line"], 1)
            self.assertIsInstance(item.get("col"), int)
            self.assertGreaterEqual(item["col"], 1)
            self.assertIsInstance(item.get("hint"), str)
            self.assertTrue(item["hint"])
        return issues

    @staticmethod
    def kinds(issues):
        return [item["kind"] for item in issues]


# ---------------------------------------------------------------------------
# L0 编译
# ---------------------------------------------------------------------------


class SyntaxTest(_RunnerTestCase):
    def test_syntax_error_reports_syntax_kind(self):
        issues = self.assert_check_failed("def main( -> None:\n    emit(1)\n")
        self.assertEqual(issues[0]["kind"], "Syntax")
        self.assertGreaterEqual(issues[0]["line"], 1)
        self.assertGreaterEqual(issues[0]["col"], 1)
        self.assertTrue(issues[0]["hint"])

    def test_indentation_error_is_syntax(self):
        source = "def main() -> None:\n    emit(1)\n      x = 1\n"
        issues = self.assert_check_failed(source)
        self.assertEqual(self.kinds(issues), ["Syntax"], issues)
        self.assertEqual(issues[0]["line"], 3)


# ---------------------------------------------------------------------------
# L1 护栏
# ---------------------------------------------------------------------------


class GuardTest(_RunnerTestCase):
    def test_forbidden_imports(self):
        cases = [
            "import os",
            "import subprocess",
            "import socket",
            "from os import path",
            "import importlib",
            "import os.path",
            "import threading",
            "import shutil",
        ]
        for statement in cases:
            with self.subTest(statement=statement):
                issues = self.assert_check_failed(statement + GOOD_TAIL)
                self.assertIn("ForbiddenImport", self.kinds(issues), issues)

    def test_forbidden_builtin_names(self):
        cases = [
            'open("/etc/passwd")',
            '__import__("os")',
            'getattr(x, "y")',
            'eval("1")',
            'exec("x = 1")',
            'input("?")',
            'setattr(x, "y", 1)',
        ]
        for statement in cases:
            with self.subTest(statement=statement):
                issues = self.assert_check_failed(statement + GOOD_TAIL)
                self.assertIn("ForbiddenName", self.kinds(issues), issues)

    def test_forbidden_dunder_attribute(self):
        issues = self.assert_check_failed("x.__class__" + GOOD_TAIL)
        self.assertIn("ForbiddenDunder", self.kinds(issues), issues)

    def test_forbidden_dunder_name_load(self):
        issues = self.assert_check_failed("y = __builtins__" + GOOD_TAIL)
        self.assertIn("ForbiddenDunder", self.kinds(issues), issues)

    def test_dunder_method_definitions_are_allowed(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "class Box:\n"
            "    def __init__(self, value: int) -> None:\n"
            "        self.value = value\n"
            "\n"
            "    def __repr__(self) -> str:\n"
            "        return \"Box(%d)\" % self.value\n"
            "\n"
            "def main() -> None:\n"
            "    emit({\"box\": repr(Box(3))})\n"
        )
        self.assert_check_ok(source)

    def test_dunder_attribute_access_is_forbidden_even_on_super(self):
        # 口径钉住：只有「定义名」（def __init__ 等）放行；任何 dunder 的属性
        # 访问一律 ForbiddenDunder（super().__init__() 也在禁列，§8 的取舍）。
        source = (
            "from ptc import emit\n"
            "\n"
            "class Base:\n"
            "    def __init__(self) -> None:\n"
            "        self.x = 1\n"
            "\n"
            "class Child(Base):\n"
            "    def __init__(self) -> None:\n"
            "        super().__init__()\n"
            "\n"
            "def main() -> None:\n"
            "    emit({\"x\": Child().x})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("ForbiddenDunder", self.kinds(issues), issues)

    def test_allowed_stdlib_and_language_constructs_pass(self):
        source = (
            "import math\n"
            "import json\n"
            "import re\n"
            "import typing\n"
            "from dataclasses import dataclass\n"
            "from typing import Dict, List, Optional\n"
            "from ptc import ARGS, ToolError, emit, read_file\n"
            "\n"
            "@dataclass\n"
            "class Row:\n"
            "    name: str\n"
            "    count: int\n"
            "\n"
            "class Accumulator:\n"
            "    def __init__(self, start: int = 0) -> None:\n"
            "        self.total = start\n"
            "\n"
            "    def add(self, value: int) -> None:\n"
            "        self.total += value\n"
            "\n"
            "    def __repr__(self) -> str:\n"
            "        return \"Accumulator(%d)\" % self.total\n"
            "\n"
            "def numbers(limit: int) -> List[int]:\n"
            "    out: List[int] = []\n"
            "    for i in range(limit):\n"
            "        if i % 2 == 0:\n"
            "            out.append(i)\n"
            "    return out\n"
            "\n"
            "def gen(n: int) -> typing.Iterator[int]:\n"
            "    for i in range(n):\n"
            "        yield i\n"
            "\n"
            "def safe_read(path: str) -> Optional[Dict[str, object]]:\n"
            "    try:\n"
            "        r = read_file(target_file=path, max_lines=10)\n"
            "    except ToolError:\n"
            "        return None\n"
            "    return {\"lines\": r[\"lines\"]}\n"
            "\n"
            "def main() -> None:\n"
            "    acc = Accumulator(1)\n"
            "    acc.add(2)\n"
            "    rows = [Row(name=\"a\", count=i) for i in range(3)]\n"
            "    squares = {i: i * i for i in range(3)}\n"
            "    vals = [x for x in numbers(4) if x > 0]\n"
            "    emit({\"repr\": repr(acc), \"rows\": len(rows), \"squares\": squares,\n"
            "          \"vals\": vals, \"sqrt\": math.sqrt(4), \"json\": json.dumps({}),\n"
            "          \"hit\": bool(re.match(r\"^a\", \"ab\")), \"args\": dict(ARGS)})\n"
        )
        self.assert_check_ok(source)


# ---------------------------------------------------------------------------
# L2 结构
# ---------------------------------------------------------------------------


class StructureTest(_RunnerTestCase):
    def test_missing_annotation(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def helper(value):\n"
            "    return value\n"
            "\n"
            "def main() -> None:\n"
            "    emit({\"v\": helper(1)})\n"
        )
        issues = self.assert_check_failed(source)
        kinds = self.kinds(issues)
        self.assertIn("MissingAnnotation", kinds, issues)
        self.assertGreaterEqual(kinds.count("MissingAnnotation"), 2, issues)

    def test_missing_main(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def other() -> None:\n"
            "    emit({\"ok\": True})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertEqual(self.kinds(issues), ["Structure"], issues)
        self.assertIn("main", issues[0]["message"])

    def test_main_with_parameters(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def main(flag: bool) -> None:\n"
            "    emit({\"flag\": flag})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("Structure", self.kinds(issues), issues)

    def test_missing_emit_call(self):
        source = (
            "def main() -> None:\n"
            "    total = 1 + 1\n"
            "    return None\n"
        )
        issues = self.assert_check_failed(source)
        structure = [item for item in issues if item["kind"] == "Structure"]
        self.assertTrue(structure, issues)
        self.assertTrue(any("emit" in item["message"] for item in structure), structure)

    def test_entry_name_comes_from_init(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def run() -> None:\n"
            "    emit({\"ok\": True})\n"
        )
        self.assert_check_ok(source, init=make_init(entry="run"))

    def test_entry_must_return_none(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def main() -> int:\n"
            "    emit({\"ok\": True})\n"
            "    return 0\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("Structure", self.kinds(issues), issues)


# ---------------------------------------------------------------------------
# L3 调用点
# ---------------------------------------------------------------------------


class CallSiteTest(_RunnerTestCase):
    def test_unknown_tool_on_ptc_module(self):
        source = (
            "import ptc\n"
            "from ptc import emit\n"
            "\n"
            "def main() -> None:\n"
            "    ptc.read_filez(target_file=\"a.py\")\n"
            "    emit({})\n"
        )
        issues = self.assert_check_failed(source)
        unknown = [item for item in issues if item["kind"] == "UnknownTool"]
        self.assertTrue(unknown, issues)
        self.assertTrue(any("read_file" in item["hint"] for item in unknown), unknown)

    def test_unknown_tool_bare_name(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def main() -> None:\n"
            "    read_filez(target_file=\"a.py\")\n"
            "    emit({})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("UnknownTool", self.kinds(issues), issues)

    def test_unknown_ptc_import_member(self):
        source = (
            "from ptc import emit, no_such_thing\n"
            "\n"
            "def main() -> None:\n"
            "    emit({})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("UnknownTool", self.kinds(issues), issues)

    def test_positional_argument_is_bad_argument(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(\"a.py\")\n"
            "    emit({\"lines\": r[\"lines\"]})\n"
        )
        issues = self.assert_check_failed(source)
        bad = [item for item in issues if item["kind"] == "BadArgument"]
        self.assertTrue(bad, issues)
        self.assertTrue(any("target_file" in item["hint"] for item in bad), bad)

    def test_missing_required_argument(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(max_lines=5)\n"
            "    emit({\"lines\": r[\"lines\"]})\n"
        )
        issues = self.assert_check_failed(source)
        bad = [item for item in issues if item["kind"] == "BadArgument"]
        self.assertTrue(bad, issues)
        self.assertTrue(any("target_file" in item["hint"] for item in bad), bad)

    def test_unknown_keyword_is_bad_argument(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"a.py\", limit=3)\n"
            "    emit({\"lines\": r[\"lines\"]})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("BadArgument", self.kinds(issues), issues)

    def test_literal_type_mismatch(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"a.py\", start_line=\"x\")\n"
            "    emit({\"lines\": r[\"lines\"]})\n"
        )
        issues = self.assert_check_failed(source)
        mismatched = [item for item in issues if item["kind"] == "TypeMismatch"]
        self.assertTrue(mismatched, issues)
        self.assertTrue(any("integer" in item["hint"] for item in mismatched), mismatched)

    def test_enum_mismatch(self):
        source = (
            "from ptc import emit, search_by_regex\n"
            "\n"
            "def main() -> None:\n"
            "    r = search_by_regex(query=\"ptc\", mode=\"fuzzy\")\n"
            "    emit({\"count\": r[\"count\"]})\n"
        )
        issues = self.assert_check_failed(source)
        mismatched = [item for item in issues if item["kind"] == "TypeMismatch"]
        self.assertTrue(mismatched, issues)
        self.assertTrue(
            any("literal" in item["hint"] and "regex" in item["hint"] for item in mismatched),
            mismatched,
        )

    def test_numeric_range_mismatch(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"a.py\", max_lines=0)\n"
            "    emit({\"lines\": r[\"lines\"]})\n"
        )
        issues = self.assert_check_failed(source)
        mismatched = [item for item in issues if item["kind"] == "TypeMismatch"]
        self.assertTrue(mismatched, issues)
        self.assertTrue(
            any("1" in item["hint"] and "500" in item["hint"] for item in mismatched),
            mismatched,
        )

    def test_min_length_mismatch(self):
        source = (
            "from ptc import emit, search_by_regex\n"
            "\n"
            "def main() -> None:\n"
            "    r = search_by_regex(query=\"\")\n"
            "    emit({\"count\": r[\"count\"]})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("TypeMismatch", self.kinds(issues), issues)


# ---------------------------------------------------------------------------
# L4 结果字段
# ---------------------------------------------------------------------------


class ResultFieldTest(_RunnerTestCase):
    def test_unknown_result_field(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"a.py\")\n"
            "    emit({\"w\": r[\"warnings\"]})\n"
        )
        issues = self.assert_check_failed(source)
        field_issues = [item for item in issues if item["kind"] == "UnknownResultField"]
        self.assertEqual(len(field_issues), 1, issues)
        item = field_issues[0]
        self.assertEqual(item["line"], 5)
        for field in ("content", "lines", "start_line", "total_lines", "truncated"):
            self.assertIn(field, item["hint"])
        self.assertNotIn("warnings", item["hint"])
        # hint 必须一次就交代完「字段名 + 类型 + 完整 schema 去哪看」：只给字段名会逼模型
        # 再花一轮 ptc_help（或猜错形状，再撞一次同一条诊断）。逐字断言，格式漂了就能看见。
        self.assertEqual(
            item["hint"],
            "可用字段: content: string, end_line: integer, lines: integer, start_line: integer, "
            "total_lines: integer, truncated: boolean, warning: string；"
            '完整 schema: ptc_help(topic="read_file")',
        )

    def test_hint_types_come_from_output_schema(self):
        """类型口径只取 output schema 的 `type`；坏形状/缺 type 一律回落 any。"""
        properties = {
            "files": {"type": "array", "items": {"type": "string"}},
            "matches": {"type": "array"},  # 没有 items：只写 array，不猜元素类型
            "blob": {"anyOf": [{"type": "string"}]},  # 没有 type 键
            "maybe": {"type": ["string", "null"]},  # type 是列表（联合类型）
            "count": {"type": "integer"},
            "weird": "not-a-schema",  # 属性值根本不是 dict
        }
        self.assertEqual(
            runner_mod._result_field_hint("list_dir", properties),
            "可用字段: blob: any, count: integer, files: array<string>, matches: array, "
            "maybe: string|null, weird: any；"
            '完整 schema: ptc_help(topic="list_dir")',
        )
        # 一条字段都没有的 output 保持原有措辞（不写 ptc_help：那没有可看的 schema）
        self.assertEqual(runner_mod._result_field_hint("bare", {}), "该工具不返回任何字段")

    def test_valid_result_fields_pass(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"a.py\")\n"
            "    emit({\"lines\": r[\"lines\"], \"truncated\": r[\"truncated\"]})\n"
        )
        self.assert_check_ok(source)

    def test_direct_subscript_on_call_is_checked(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    emit({\"w\": read_file(target_file=\"a.py\")[\"warnings\"]})\n"
        )
        issues = self.assert_check_failed(source)
        self.assertIn("UnknownResultField", self.kinds(issues), issues)

    def test_reassignment_clears_mapping_and_get_is_not_checked(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"a.py\")\n"
            "    r = {\"warnings\": 1}\n"
            "    emit({\"w\": r[\"warnings\"], \"g\": r.get(\"anything\")})\n"
        )
        self.assert_check_ok(source)


# ---------------------------------------------------------------------------
# L5 预算预检
# ---------------------------------------------------------------------------


class BudgetTest(_RunnerTestCase):
    def test_too_many_lines(self):
        # 缺省上限 800 行（24576 字节）：801 行 filler + GOOD_TAIL 必然超行数，
        # 但字节量远低于 24576，所以只会命中「行数」那一条 TooLarge。
        filler = "\n".join("_value_%d = %d" % (i, i) for i in range(801))
        issues = self.assert_check_failed(filler + GOOD_TAIL)
        too_large = [item for item in issues if item["kind"] == "TooLarge"]
        self.assertTrue(too_large, issues)
        self.assertTrue(any("800" in item["hint"] for item in too_large), too_large)

    def test_too_many_bytes(self):
        limits = dict(LIMITS)
        limits["max_script_bytes"] = 40
        issues = self.assert_check_failed(GOOD_SCRIPT, init=make_init(limits=limits))
        too_large = [item for item in issues if item["kind"] == "TooLarge"]
        self.assertTrue(too_large, issues)
        self.assertTrue(any("40" in item["hint"] for item in too_large), too_large)

    def test_large_range_is_warning_and_check_still_ok(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def main() -> None:\n"
            "    total = 0\n"
            "    for i in range(500):\n"
            "        total += i\n"
            "    emit({\"total\": total})\n"
        )
        self.assert_check_ok(source)
        issues = runner_mod.validate_source(source, make_init())
        warnings = [item for item in issues if item["kind"] == "Warning"]
        self.assertEqual(len(warnings), 1, issues)
        self.assertEqual(warnings[0]["line"], 5)


# ---------------------------------------------------------------------------
# --run 执行模型与协议
# ---------------------------------------------------------------------------


class RunModeTest(_RunnerTestCase):
    def test_success_path_two_tool_calls_emit_and_done(self):
        source = (
            "from ptc import emit, read_file, search_by_regex\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"a.py\", max_lines=5)\n"
            "    s = search_by_regex(query=\"ptc\", search_directory=\"internal\")\n"
            "    emit({\"lines\": r[\"lines\"], \"count\": s[\"count\"]})\n"
        )

        def handler(frame):
            if frame["tool"] == "read_file":
                return {"ok": True, "result": {"content": "x", "lines": 3}}
            return {"ok": True, "result": {"matches": [], "count": 2}}

        frames, stderr, code = run_script(source, handler=handler)
        self.assertEqual(code, 0, stderr)
        calls = [f for f in frames if f["type"] == "tool_call"]
        emits = [f for f in frames if f["type"] == "emit"]
        dones = [f for f in frames if f["type"] == "done"]
        self.assertEqual(len(calls), 2, frames)
        self.assertEqual(calls[0]["tool"], "read_file")
        self.assertEqual(calls[0]["args"], {"target_file": "a.py", "max_lines": 5})
        self.assertEqual(calls[1]["tool"], "search_by_regex")
        self.assertEqual(calls[1]["args"], {"query": "ptc", "search_directory": "internal"})
        self.assertIsInstance(calls[0]["id"], int)
        self.assertNotEqual(calls[0]["id"], calls[1]["id"])
        self.assertEqual(len(emits), 1, frames)
        self.assertEqual(emits[0]["value"], {"lines": 3, "count": 2})
        self.assertEqual(len(dones), 1, frames)
        self.assertEqual(dones[0]["stats"]["tool_calls"], 2)
        self.assertIsInstance(dones[0]["stats"]["wall_ms"], int)
        self.assertGreaterEqual(dones[0]["stats"]["wall_ms"], 0)
        self.assertEqual(frames[-1]["type"], "done")

    def test_tool_error_can_be_caught_for_degradation(self):
        source = (
            "from ptc import ToolError, emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    message = \"\"\n"
            "    code = \"\"\n"
            "    degraded = False\n"
            "    try:\n"
            "        r = read_file(target_file=\"missing.py\")\n"
            "        emit({\"read\": r[\"lines\"]})\n"
            "    except ToolError as exc:\n"
            "        degraded = True\n"
            "        code = exc.code\n"
            "        message = str(exc)\n"
            "    emit({\"degraded\": degraded, \"code\": code, \"message\": message})\n"
        )

        def handler(frame):
            return {"ok": False, "error": {"code": "NotFound", "message": "文件不存在"}}

        frames, stderr, code = run_script(source, handler=handler)
        self.assertEqual(code, 0, stderr)
        emits = [f for f in frames if f["type"] == "emit"]
        self.assertEqual(len(emits), 1, frames)
        value = emits[0]["value"]
        self.assertTrue(value["degraded"])
        self.assertEqual(value["code"], "NotFound")
        self.assertIn("文件不存在", value["message"])
        self.assertIn("read_file", value["message"])
        dones = [f for f in frames if f["type"] == "done"]
        self.assertEqual(len(dones), 1, frames)
        self.assertEqual(dones[0]["stats"]["tool_calls"], 1)

    def test_tool_error_attributes_and_str(self):
        source = (
            "from ptc import ToolError, emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    try:\n"
            "        read_file(target_file=\"missing.py\")\n"
            "    except ToolError as exc:\n"
            "        emit({\"tool\": exc.tool, \"code\": exc.code, \"message\": exc.message,\n"
            "              \"text\": str(exc)})\n"
        )

        frames, stderr, code = run_script(
            source, handler=lambda f: {"ok": False,
                                       "error": {"code": "NotFound", "message": "文件不存在"}})
        self.assertEqual(code, 0, stderr)
        emits = [f for f in frames if f["type"] == "emit"]
        self.assertEqual(len(emits), 1, frames)
        value = emits[0]["value"]
        self.assertEqual(value["tool"], "read_file")
        self.assertEqual(value["code"], "NotFound")
        self.assertEqual(value["message"], "文件不存在")
        self.assertIn("read_file", value["text"])
        self.assertIn("NotFound", value["text"])

    def test_uncaught_exception_reports_kind_and_line(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def boom() -> int:\n"
            "    raise ValueError(\"炸了\")\n"
            "\n"
            "def main() -> None:\n"
            "    emit({\"x\": 1})\n"
            "    boom()\n"
        )
        frames, stderr, code = run_script(source)
        self.assertEqual(code, 0, stderr)
        self.assertEqual([f["type"] for f in frames], ["emit", "error"], frames)
        error = frames[-1]["error"]
        self.assertEqual(error["kind"], "ValueError")
        self.assertIn("炸了", error["message"])
        self.assertEqual(error["line"], 4)

    def test_uncaught_tool_error_reports_tool_error_frame(self):
        source = (
            "from ptc import emit, read_file\n"
            "\n"
            "def main() -> None:\n"
            "    r = read_file(target_file=\"missing.py\")\n"
            "    emit({\"lines\": r[\"lines\"]})\n"
        )
        frames, stderr, code = run_script(
            source, handler=lambda f: {"ok": False,
                                       "error": {"code": "NotFound", "message": "nope"}})
        self.assertEqual(code, 0, stderr)
        errors = [f for f in frames if f["type"] == "error"]
        self.assertEqual(len(errors), 1, frames)
        self.assertEqual(errors[0]["error"]["kind"], "ToolError")
        self.assertEqual(errors[0]["error"]["line"], 4)
        self.assertIn("nope", errors[0]["error"]["message"])

    def test_print_noise_goes_to_stderr_not_protocol(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def main() -> None:\n"
            "    print(\"noise-from-script\")\n"
            "    emit({\"ok\": True})\n"
        )
        frames, stderr, code = run_script(source)
        self.assertEqual(code, 0, stderr)
        self.assertIn("noise-from-script", stderr)
        self.assertEqual([f["type"] for f in frames], ["emit", "done"], frames)
        self.assertNotIn("noise-from-script", json.dumps(frames, ensure_ascii=False))

    def test_args_readable_and_read_only(self):
        readable = (
            "from ptc import ARGS, emit\n"
            "\n"
            "def main() -> None:\n"
            "    emit({\"x\": ARGS[\"x\"]})\n"
        )
        frames, stderr, code = run_script(readable, init=make_init(args={"x": 42}))
        self.assertEqual(code, 0, stderr)
        emits = [f for f in frames if f["type"] == "emit"]
        self.assertEqual(emits[0]["value"], {"x": 42})
        self.assertEqual(frames[-1]["type"], "done")

        mutated = (
            "from ptc import ARGS, emit\n"
            "\n"
            "def main() -> None:\n"
            "    ARGS[\"x\"] = 1\n"
            "    emit({})\n"
        )
        frames, stderr, code = run_script(mutated, init=make_init(args={"x": 42}))
        self.assertEqual(code, 0, stderr)
        errors = [f for f in frames if f["type"] == "error"]
        self.assertEqual(len(errors), 1, frames)
        self.assertEqual(errors[0]["error"]["kind"], "TypeError")
        self.assertEqual(errors[0]["error"]["line"], 4)

    def test_positional_tool_call_raises_type_error_at_runtime(self):
        # 直接写 read_file("a.py") 会被静态 L3 拦下（BadArgument）；这里先取函数
        # 引用再调用，绕过静态分类，验证运行期位置参数确实自然 TypeError。
        source = (
            "import ptc\n"
            "from ptc import emit\n"
            "\n"
            "def main() -> None:\n"
            "    func = ptc.read_file\n"
            "    func(\"a.py\")\n"
            "    emit({\"ok\": True})\n"
        )
        frames, stderr, code = run_script(source)
        self.assertEqual(code, 0, stderr)
        self.assertFalse([f for f in frames if f["type"] == "tool_call"], frames)
        errors = [f for f in frames if f["type"] == "error"]
        self.assertEqual(len(errors), 1, frames)
        self.assertEqual(errors[0]["error"]["kind"], "TypeError")
        self.assertIn("read_file", errors[0]["error"]["message"])
        self.assertEqual(errors[0]["error"]["line"], 6)

    def test_emit_unserializable_value_raises_type_error(self):
        source = (
            "from ptc import emit\n"
            "\n"
            "def main() -> None:\n"
            "    emit({\"s\": {1, 2}})\n"
        )
        frames, stderr, code = run_script(source)
        self.assertEqual(code, 0, stderr)
        self.assertEqual([f["type"] for f in frames], ["error"], frames)
        self.assertEqual(frames[0]["error"]["kind"], "TypeError")
        self.assertEqual(frames[0]["error"]["line"], 4)

    def test_run_mode_check_failure_sends_check_failed_and_exits_zero(self):
        frames, stderr, code = run_script("def main( -> None:\n    emit(1)\n")
        self.assertEqual(code, 0, stderr)
        self.assertEqual([f["type"] for f in frames], ["check_failed"], frames)

    def test_dataclass_class_generator_and_stdlib_work_at_runtime(self):
        source = (
            "import math\n"
            "from dataclasses import dataclass\n"
            "from typing import Iterator\n"
            "from ptc import emit\n"
            "\n"
            "@dataclass\n"
            "class Item:\n"
            "    name: str\n"
            "    count: int\n"
            "\n"
            "class Accumulator:\n"
            "    def __init__(self, start: int = 0) -> None:\n"
            "        self.total = start\n"
            "\n"
            "    def add(self, value: int) -> None:\n"
            "        self.total += value\n"
            "\n"
            "    def __repr__(self) -> str:\n"
            "        return \"Accumulator(%d)\" % self.total\n"
            "\n"
            "def gen(n: int) -> Iterator[int]:\n"
            "    for i in range(n):\n"
            "        yield i\n"
            "\n"
            "def main() -> None:\n"
            "    acc = Accumulator(1)\n"
            "    acc.add(4)\n"
            "    items = [Item(name=\"a\", count=i) for i in range(3)]\n"
            "    total = sum(item.count for item in items) + sum(gen(2))\n"
            "    emit({\"total\": total, \"acc\": repr(acc), \"sqrt\": math.sqrt(9)})\n"
        )
        frames, stderr, code = run_script(source)
        self.assertEqual(code, 0, stderr)
        emits = [f for f in frames if f["type"] == "emit"]
        self.assertEqual(len(emits), 1, frames)
        self.assertEqual(emits[0]["value"], {"total": 4, "acc": "Accumulator(5)", "sqrt": 3.0})
        self.assertEqual(frames[-1]["type"], "done")

    def test_import_ptc_module_and_alias_import(self):
        source = (
            "import ptc\n"
            "import json as _json\n"
            "\n"
            "def main() -> None:\n"
            "    ptc.emit({\"parsed\": _json.loads(\"[1, 2]\"), \"args\": dict(ptc.ARGS)})\n"
        )
        frames, stderr, code = run_script(source, init=make_init(args={"k": "v"}))
        self.assertEqual(code, 0, stderr)
        self.assertEqual(frames[0]["type"], "emit")
        self.assertEqual(frames[0]["value"], {"parsed": [1, 2], "args": {"k": "v"}})
        self.assertEqual(frames[-1]["type"], "done")

    def test_ptc_log_writes_to_stderr(self):
        source = (
            "from ptc import emit, log\n"
            "\n"
            "def main() -> None:\n"
            "    log(\"诊断信息-abc\")\n"
            "    emit({\"ok\": True})\n"
        )
        frames, stderr, code = run_script(source)
        self.assertEqual(code, 0, stderr)
        self.assertIn("诊断信息-abc", stderr)
        self.assertEqual([f["type"] for f in frames], ["emit", "done"], frames)


# ---------------------------------------------------------------------------
# 协议边角 + importlib 加载 runner 的纯函数单测
# ---------------------------------------------------------------------------


class ProtocolTest(_RunnerTestCase):
    def test_check_without_stdin_exits_nonzero(self):
        proc = subprocess.run(
            [python_executable(), "-I", "-S", "-B", RUNNER_PATH, "--check"],
            input=b"",
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=30,
        )
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(proc.stdout, b"")
        self.assertIn("init", proc.stderr.decode("utf-8", "replace"))

    def test_check_failed_issues_include_all_required_fields(self):
        issues = self.assert_check_failed(
            "import os\n"
            "\n"
            "def main() -> None:\n"
            "    open(\"x\")\n"
        )
        kinds = set(self.kinds(issues))
        self.assertTrue({"ForbiddenImport", "ForbiddenName"} <= kinds, kinds)

    def test_stdout_frames_are_single_line_utf8_json(self):
        proc, frames = check_source("import os" + GOOD_TAIL)
        raw = proc.stdout.decode("utf-8")
        lines = [line for line in raw.split("\n") if line]
        self.assertGreaterEqual(len(lines), 1)
        for line in lines:
            self.assertNotIn("\n", line)
            json.loads(line)
        self.assertEqual(frames[0]["type"], "check_failed")


class ValidateSourceUnitTest(unittest.TestCase):
    """用 importlib 加载 dist/bin/ptc_runner.py，直接测纯函数与常量（不复制代码）。"""

    def test_module_loads_by_path(self):
        self.assertTrue(callable(runner_mod.validate_source))
        self.assertTrue(runner_mod.FORBIDDEN_MODULES)
        self.assertTrue(issubclass(runner_mod.ToolError, Exception))

    def test_forbidden_modules_match_design_doc(self):
        expected = frozenset({
            "os", "posix", "nt", "sys", "subprocess", "socket", "socketserver", "ssl",
            "shutil", "pathlib", "io", "glob", "tempfile", "threading", "multiprocessing",
            "concurrent", "asyncio", "signal", "ctypes", "importlib", "builtins", "types",
            "inspect", "gc", "pickle", "marshal", "shelve", "dbm", "sqlite3", "http",
            "urllib", "ftplib", "smtplib", "poplib", "imaplib", "telnetlib", "xmlrpc",
            "webbrowser", "pty", "tty", "termios", "fcntl", "resource", "mmap", "runpy",
            "code", "codeop", "py_compile", "compileall",
        })
        self.assertEqual(runner_mod.FORBIDDEN_MODULES, expected)
        self.assertEqual(len(runner_mod.FORBIDDEN_MODULES), 49)

    def test_allowed_stdlib_modules_are_not_forbidden(self):
        for name in ("math", "json", "re", "typing", "dataclasses", "collections",
                     "itertools", "functools", "statistics", "decimal", "datetime",
                     "textwrap", "enum", "heapq", "bisect", "string", "copy", "operator",
                     "random", "hashlib", "base64", "uuid", "ptc"):
            self.assertNotIn(name, runner_mod.FORBIDDEN_MODULES)

    def test_forbidden_builtins_match_design_doc(self):
        self.assertEqual(
            runner_mod.FORBIDDEN_BUILTINS,
            frozenset({"open", "eval", "exec", "compile", "__import__", "input",
                       "breakpoint", "getattr", "setattr", "delattr", "globals",
                       "locals", "vars"}),
        )

    def test_validate_source_clean_script_has_no_issues(self):
        issues = runner_mod.validate_source(GOOD_SCRIPT, make_init())
        self.assertEqual(issues, [])

    def test_validate_source_sorts_issues_by_line(self):
        source = "import os\nx = 1\n\n" + GOOD_SCRIPT
        issues = runner_mod.validate_source(source, make_init())
        lines = [item["line"] for item in issues]
        self.assertEqual(lines, sorted(lines))
        self.assertTrue(issues)

    def test_validate_source_syntax_error(self):
        issues = runner_mod.validate_source("def main(:\n", make_init())
        self.assertEqual([item["kind"] for item in issues], ["Syntax"])

    def test_tool_error_attributes(self):
        err = runner_mod.ToolError("boom", tool="read_file", code="NotFound")
        self.assertEqual(err.tool, "read_file")
        self.assertEqual(err.code, "NotFound")
        self.assertEqual(err.message, "boom")
        self.assertIn("read_file", str(err))
        self.assertIn("NotFound", str(err))

    def test_script_filename_prefix(self):
        self.assertEqual(runner_mod._script_filename("demo"), "<ptc:demo>")
        self.assertEqual(runner_mod._script_filename(None), "<ptc:script>")
        self.assertTrue(runner_mod._script_filename("a b").startswith("<ptc:"))
