#!/usr/bin/env python3
"""PTC 脚本执行器（JSON-lines over stdio，纯标准库，Python 3.9+）。

宿主 spawn 方式（§7.1 / §10）：

    python3 -I -S -B ptc_runner.py --check   # 只跑 L0–L5 静态校验
    python3 -I -S -B ptc_runner.py --run     # 校验通过后 exec 脚本并调入口函数

stdout 只走 JSON-lines 协议帧（每帧一行、UTF-8、flush），stderr 只走诊断。
协议与校验口径见 docs/ptc-design.md §7（执行模型）、§8（L0–L5 诊断）、
§10（执行协议）、§11.1（运行时预算）。

为什么是这个形状：
- 脚本在**真 CPython** 里 `exec`，不做语言子集限制；静态校验是「策略护栏 +
  接口校验」，**不是安全边界**（§11.3，名单式检查可被刻意绕过）。
- 工具调用是脚本唯一的对外出口：`ptc.<tool>(**kw)` → 发一行 `tool_call` →
  阻塞读 `tool_result`。中间工具结果一个字节都不进模型上下文。
- 脚本执行期间 `sys.stdout` 被重定向到 `sys.stderr`，协议帧写自己保存的原始
  stdout 句柄 —— 脚本里的 `print(...)` 不会污染协议。
- 护栏名单只在本文件维护一份（FORBIDDEN_MODULES / FORBIDDEN_BUILTINS），静态
  L1 与运行期安全 `__import__` 共用同一份，避免两套说法。
"""

import argparse
import ast
import builtins as _builtins
import difflib
import json
import keyword
import re
import sys
import time
import traceback
import types
from types import MappingProxyType

# ---------------------------------------------------------------------------
# 护栏名单（docs/ptc-design.md §7.3 —— 逐字一致，只此一处）
# ---------------------------------------------------------------------------

# 禁 import 的根模块（import X.Y 取根模块 X）。允许 `ptc` 与全部纯计算 stdlib。
FORBIDDEN_MODULES = frozenset({
    "asyncio", "builtins", "code", "codeop", "compileall", "concurrent",
    "ctypes", "dbm", "fcntl", "ftplib", "gc", "glob", "http", "imaplib",
    "importlib", "inspect", "io", "marshal", "mmap", "multiprocessing",
    "nt", "os", "pathlib", "pickle", "poplib", "posix", "pty",
    "py_compile", "resource", "runpy", "shelve", "shutil", "signal",
    "smtplib", "socket", "socketserver", "sqlite3", "ssl", "subprocess",
    "sys", "telnetlib", "tempfile", "termios", "threading", "tty",
    "types", "urllib", "webbrowser", "xmlrpc",
})

# 禁内建名（Name 节点，任何上下文）。
FORBIDDEN_BUILTINS = frozenset({
    "open", "eval", "exec", "compile", "__import__", "input", "breakpoint",
    "getattr", "setattr", "delattr", "globals", "locals", "vars",
})

# 禁 dunder：任何形如 __xxx__ 的 Attribute 属性访问与 Name 读取（Load）。
# def __init__(self) 这类定义名是 str（FunctionDef.name），不是 Name 节点，
# 天然放行；方法定义参数名是 ast.arg，也不是 Name 节点。
DUNDER_RE = re.compile(r"^__.*__$")

# 静态可见 range(N) 的上界告警阈值（Warning，不拒）。
RANGE_WARN_LIMIT = 200

DEFAULT_LIMITS = {
    "max_script_bytes": 24576,
    "max_lines": 800,
    "max_tool_calls": 32,
    "max_emit_bytes": 16384,
    "max_result_bytes": 262144,
    "max_diagnostics": 20,
    "max_diag_bytes": 4096,
    "memory_limit_mb": 0,
}

# ptc 模块的公开 API 名（不是工具；manifest 工具名不能与之冲突）。
PTC_API_NAMES = frozenset({"emit", "log", "ARGS", "ToolError"})

# 受限 builtins 额外剔除（`__build_class__` 必须保留：class / dataclass 依赖它）。
_EXCLUDED_BUILTINS = frozenset({
    "__loader__", "__spec__", "__package__",
    "exit", "quit", "help", "copyright", "credits", "license",
})

# runner 自己看到的完整 builtins 名单（给 L3「裸名是否已知」用）。
_BUILTIN_NAMES = frozenset(dir(_builtins))

_REAL_IMPORT = _builtins.__import__


# ---------------------------------------------------------------------------
# 异常
# ---------------------------------------------------------------------------


class ProtocolError(Exception):
    """宿主 → runner 的帧不合法（JSON 坏 / 非对象 / 非法 UTF-8）。"""


class ToolError(Exception):
    """工具调用失败时由 ptc 工具函数抛出，脚本可以 try/except 做局部降级。"""

    def __init__(self, message="", tool=None, code=None):
        self.tool = tool
        self.code = str(code) if code else "ToolError"
        self.message = str(message)
        super().__init__(self.message)

    def __str__(self):
        if self.tool:
            return "工具 %s 调用失败 [%s]: %s" % (self.tool, self.code, self.message)
        return "[%s] %s" % (self.code, self.message)


# ---------------------------------------------------------------------------
# 诊断与 limits 的小工具
# ---------------------------------------------------------------------------


def _issue(kind, message, line=1, col=1, hint="", tool=None):
    """一条诊断：kind / message / line / col / hint（+ 可选 tool）。"""
    try:
        line = int(line)
    except (TypeError, ValueError):
        line = 1
    try:
        col = int(col)
    except (TypeError, ValueError):
        col = 1
    item = {
        "kind": str(kind),
        "message": str(message),
        "line": max(1, line),
        "col": max(1, col),
        "hint": str(hint),
    }
    if tool:
        item["tool"] = str(tool)
    return item


def normalize_limits(raw):
    """把 init.limits 归一化成带默认值的 int 字典（坏值回退默认）。"""
    out = dict(DEFAULT_LIMITS)
    if isinstance(raw, dict):
        for key, default in DEFAULT_LIMITS.items():
            value = raw.get(key, default)
            try:
                ivalue = int(value)
            except (TypeError, ValueError):
                ivalue = default
            out[key] = ivalue if ivalue >= 0 else default
    return out


def truncate_issues(issues, limits):
    """按 max_diagnostics / max_diag_bytes 截断诊断；返回 (保留列表, elided 数)。"""
    max_count = int(limits.get("max_diagnostics", 20) or 0)
    max_bytes = int(limits.get("max_diag_bytes", 4096) or 0)
    kept = []
    used = 0
    elided = 0
    for idx, item in enumerate(issues):
        if max_count and idx >= max_count:
            elided += 1
            continue
        size = len(json.dumps(item, ensure_ascii=False).encode("utf-8"))
        if max_bytes and kept and used + size > max_bytes:
            elided += 1
            continue
        kept.append(item)
        used += size
    return kept, elided


def _script_filename(name):
    """`<ptc:name>`：traceback 与错误行号提取都靠这个前缀识别脚本帧。"""
    if not isinstance(name, str) or not name:
        name = "script"
    safe = re.sub(r"[^A-Za-z0-9_.\-]", "_", name) or "script"
    return "<ptc:%s>" % safe


def _normalize_tools(raw):
    """init.tools → {name: tool_dict}（坏条目丢弃，不猜）。"""
    out = {}
    if isinstance(raw, list):
        for item in raw:
            if isinstance(item, dict) and isinstance(item.get("name"), str) and item["name"]:
                out[item["name"]] = item
    return out


def _fmt_values(values):
    parts = []
    for value in values[:10]:
        try:
            parts.append(json.dumps(value, ensure_ascii=False))
        except (TypeError, ValueError):
            parts.append(repr(value))
    text = ", ".join(parts)
    if len(values) > 10:
        text += " …"
    return text


def _repr_value(value):
    try:
        return json.dumps(value, ensure_ascii=False)
    except (TypeError, ValueError):
        return repr(value)


def _result_field_type(schema):
    """把一条 output 属性的 JSON Schema 折成一个可读类型名（缺省 any）。

    只用 JSON Schema 自己的词汇：`type` 原样（`array` 带 `items.type` 时写成
    `array<string>` 这类），`type` 缺失或不是字符串（`anyOf` / `$ref` 之类）一律 `any`。
    宁可口径保守，也不在这条 hint 里发明第二套类型记法。
    """
    if not isinstance(schema, dict):
        return "any"
    kind = schema.get("type")
    if isinstance(kind, list):
        parts = [item for item in kind if isinstance(item, str) and item]
        kind = "|".join(parts) if parts else ""
    if not isinstance(kind, str) or not kind:
        return "any"
    if kind == "array":
        items = schema.get("items")
        if isinstance(items, dict):
            item_kind = items.get("type")
            if isinstance(item_kind, str) and item_kind:
                return "array<%s>" % item_kind
    return kind


def _result_field_hint(tool_name, properties):
    """UnknownResultField 的 hint：带类型的字段清单 + 一条去查完整 schema 的指路。

    为什么带类型：只说字段名，模型仍要再花一轮 `ptc_help(topic=...)` 才敢用，或者干脆
    猜错形状再撞一次同一条诊断 —— 而 type 就在 output schema 里躺着。一次诊断就把
    「有哪些字段、各自什么类型、完整 schema 去哪看」交代完。
    字段清单按名排序（稳定输出，模型与测试都能逐字比对）。
    """
    if not properties:
        return "该工具不返回任何字段"
    listed = ", ".join(
        "%s: %s" % (field, _result_field_type(properties[field]))
        for field in sorted(properties)
    )
    return "可用字段: %s；完整 schema: ptc_help(topic=\"%s\")" % (listed, tool_name)


# ---------------------------------------------------------------------------
# L0 编译
# ---------------------------------------------------------------------------


def _syntax_hint(msg, exc):
    low = (msg or "").lower()
    if isinstance(exc, IndentationError) or "indent" in low:
        return "检查缩进：同级语句缩进必须一致，冒号后的代码块需要缩进"
    if "eof" in low or "unterminated" in low or "never closed" in low:
        return "检查该行括号/引号是否闭合（可能缺少 ) ] } 或引号）"
    if "expected ':'" in low:
        return "检查该行是否缺少冒号 :（def/if/for/while/class 后需要 :）"
    return "检查该行括号/缩进与语法（如缺少冒号、逗号或括号不匹配）"


def _syntax_issue(exc):
    line = getattr(exc, "lineno", None) or 1
    col = getattr(exc, "offset", None) or 1
    msg = getattr(exc, "msg", None) or str(exc) or "语法错误"
    return _issue("Syntax", "语法错误：%s" % msg, line, col, _syntax_hint(msg, exc))


# ---------------------------------------------------------------------------
# L1 护栏
# ---------------------------------------------------------------------------


def _import_hint(root):
    return (
        "脚本不能 import %s（I/O / 进程 / 网络 / 内省能力必须走工具调用）；"
        "改用 ptc 工具或纯计算 stdlib（math/json/re/typing/dataclasses/collections…）" % root
    )


def _dunder_hint():
    return (
        "dunder 名字/属性（如 __class__/__globals__/__builtins__/__subclasses__）"
        "可用于内省绕过护栏；改用公开 API（type(x)/str(x)/isinstance）或工具调用；"
        "类内 def __init__ 这类定义名不受影响"
    )


def check_guard(tree):
    """L1：禁 import / 禁内建名 / 禁 dunder。"""
    issues = []
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                root = (alias.name or "").split(".")[0]
                if root in FORBIDDEN_MODULES:
                    issues.append(_issue(
                        "ForbiddenImport",
                        "禁止 import %s" % alias.name,
                        node.lineno, node.col_offset + 1,
                        _import_hint(root),
                    ))
        elif isinstance(node, ast.ImportFrom):
            if node.level:
                issues.append(_issue(
                    "ForbiddenImport", "禁止相对导入",
                    node.lineno, node.col_offset + 1,
                    "改用绝对导入（如 from ptc import emit、import math）",
                ))
                continue
            root = (node.module or "").split(".")[0]
            if root in FORBIDDEN_MODULES:
                issues.append(_issue(
                    "ForbiddenImport",
                    "禁止 from %s import ..." % (node.module or ""),
                    node.lineno, node.col_offset + 1,
                    _import_hint(root),
                ))
        elif isinstance(node, ast.Name):
            if node.id in FORBIDDEN_BUILTINS:
                # 优先级：FORBIDDEN_BUILTINS 与 dunder 重叠（__import__）只报 ForbiddenName
                issues.append(_issue(
                    "ForbiddenName",
                    "禁止使用内建名 %s" % node.id,
                    node.lineno, node.col_offset + 1,
                    "脚本不能用 %s（动态执行 / 反射 / 文件 I/O 入口）；"
                    "需要的能力写成 ptc 工具调用（如 read_file）" % node.id,
                ))
            elif isinstance(node.ctx, ast.Load) and DUNDER_RE.match(node.id):
                issues.append(_issue(
                    "ForbiddenDunder",
                    "禁止读取 dunder 名字 %s" % node.id,
                    node.lineno, node.col_offset + 1,
                    _dunder_hint(),
                ))
        elif isinstance(node, ast.Attribute):
            if DUNDER_RE.match(node.attr or ""):
                issues.append(_issue(
                    "ForbiddenDunder",
                    "禁止访问 dunder 属性 .%s" % node.attr,
                    node.lineno, node.col_offset + 1,
                    _dunder_hint(),
                ))
    return issues


# ---------------------------------------------------------------------------
# AST 小工具
# ---------------------------------------------------------------------------


def _all_args(args):
    """ast.arguments → 按签名顺序的 ast.arg 列表（含 *args/**kwargs/kwonly）。"""
    out = list(getattr(args, "posonlyargs", None) or [])
    out.extend(args.args or [])
    if args.vararg is not None:
        out.append(args.vararg)
    out.extend(args.kwonlyargs or [])
    if args.kwarg is not None:
        out.append(args.kwarg)
    return out


def _enclosing_is_class(fn, parents):
    """fn 是否直接（允许隔着 if/try 等语句容器）定义在 class 体内。"""
    parent = parents.get(fn)
    while (parent is not None and isinstance(parent, ast.stmt)
           and not isinstance(parent, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef))):
        parent = parents.get(parent)
    return isinstance(parent, ast.ClassDef)


def _is_none_annotation(node):
    if isinstance(node, ast.Constant):
        return node.value is None or node.value == "None"
    return isinstance(node, ast.Name) and node.id == "None"


def _target_names(target):
    """赋值目标里的全部变量名（Name / Tuple / List / Starred）。"""
    names = []
    if isinstance(target, ast.Name):
        names.append(target.id)
    elif isinstance(target, (ast.Tuple, ast.List)):
        for elt in target.elts:
            names.extend(_target_names(elt))
    elif isinstance(target, ast.Starred):
        names.extend(_target_names(target.value))
    return names


def _literal_value(node):
    """取字面量值：ast.Constant，以及 +/- 数字字面量（-5 在 AST 里是 UnaryOp）。"""
    if isinstance(node, ast.Constant):
        return True, node.value
    if (isinstance(node, ast.UnaryOp)
            and isinstance(node.op, (ast.USub, ast.UAdd))
            and isinstance(node.operand, ast.Constant)
            and isinstance(node.operand.value, (int, float))
            and not isinstance(node.operand.value, bool)):
        value = node.operand.value
        return True, (-value if isinstance(node.op, ast.USub) else value)
    return False, None


# ---------------------------------------------------------------------------
# L3 字面量参数 × JSON Schema 校验
# ---------------------------------------------------------------------------


def _json_type_of(value):
    if isinstance(value, bool):
        return "boolean"
    if isinstance(value, int):
        return "integer"
    if isinstance(value, float):
        return "number"
    if isinstance(value, str):
        return "string"
    if isinstance(value, list):
        return "array"
    if isinstance(value, dict):
        return "object"
    if value is None:
        return "null"
    return type(value).__name__


def _matches_type(value, type_name):
    if type_name == "string":
        return isinstance(value, str)
    if type_name == "integer":
        return isinstance(value, int) and not isinstance(value, bool)
    if type_name == "number":
        return isinstance(value, (int, float)) and not isinstance(value, bool)
    if type_name == "boolean":
        return isinstance(value, bool)
    if type_name == "array":
        return isinstance(value, list)
    if type_name == "object":
        return isinstance(value, dict)
    if type_name == "null":
        return value is None
    return True  # 未知类型名不拦


def _range_hint(low, high):
    has_low = isinstance(low, (int, float)) and not isinstance(low, bool)
    has_high = isinstance(high, (int, float)) and not isinstance(high, bool)
    if has_low and has_high:
        return "取值范围: %s..%s" % (_repr_value(low), _repr_value(high))
    if has_low:
        return "取值范围: >= %s" % _repr_value(low)
    if has_high:
        return "取值范围: <= %s" % _repr_value(high)
    return "检查该参数取值"


def _length_hint(min_len, max_len):
    if isinstance(min_len, int) and isinstance(max_len, int):
        return "长度范围: %d..%d" % (min_len, max_len)
    if isinstance(min_len, int):
        return "长度下限: %d" % min_len
    return "长度上限: %d" % max_len


def _check_schema_value(schema, value):
    """校验字面量 value 是否满足 schema；通过返回 None，否则 (reason, hint)。"""
    if not isinstance(schema, dict):
        return None
    type_name = schema.get("type")
    types_ = []
    if isinstance(type_name, str):
        types_ = [type_name]
    elif isinstance(type_name, list):
        types_ = [t for t in type_name if isinstance(t, str)]
    if types_ and not any(_matches_type(value, t) for t in types_):
        got = _json_type_of(value)
        hint = "参数需要 %s 类型（当前是 %s）" % (" 或 ".join(types_), got)
        enum = schema.get("enum")
        if isinstance(enum, list) and enum:
            hint += "；合法取值: %s" % _fmt_values(enum)
        return ("类型不匹配：期望 %s，实际 %s" % ("/".join(types_), got), hint)

    enum = schema.get("enum")
    if isinstance(enum, list) and enum:
        if not any((value == candidate) and (isinstance(value, bool) == isinstance(candidate, bool))
                   for candidate in enum):
            return ("值 %s 不在合法取值中" % _repr_value(value),
                    "合法取值: %s" % _fmt_values(enum))

    if _matches_type(value, "number"):
        low = schema.get("minimum")
        high = schema.get("maximum")
        if isinstance(low, (int, float)) and not isinstance(low, bool) and value < low:
            return ("值 %s 小于最小值 %s" % (_repr_value(value), _repr_value(low)),
                    _range_hint(low, high))
        if isinstance(high, (int, float)) and not isinstance(high, bool) and value > high:
            return ("值 %s 大于最大值 %s" % (_repr_value(value), _repr_value(high)),
                    _range_hint(low, high))

    if isinstance(value, str):
        min_len = schema.get("minLength")
        max_len = schema.get("maxLength")
        if isinstance(min_len, int) and len(value) < min_len:
            return ("字符串长度 %d 小于 minLength %d" % (len(value), min_len),
                    _length_hint(min_len, max_len))
        if isinstance(max_len, int) and len(value) > max_len:
            return ("字符串长度 %d 大于 maxLength %d" % (len(value), max_len),
                    _length_hint(min_len, max_len))

    if isinstance(value, list):
        min_items = schema.get("minItems")
        max_items = schema.get("maxItems")
        if isinstance(min_items, int) and len(value) < min_items:
            return ("数组长度 %d 小于 minItems %d" % (len(value), min_items),
                    _length_hint(min_items, max_items))
        if isinstance(max_items, int) and len(value) > max_items:
            return ("数组长度 %d 大于 maxItems %d" % (len(value), max_items),
                    _length_hint(min_items, max_items))

    return None


# ---------------------------------------------------------------------------
# L2 结构 / L3 调用点 / L4 结果字段 —— 共享同一个分析器
# ---------------------------------------------------------------------------

_TRY_TYPES = tuple(
    t for t in (getattr(ast, "Try", None), getattr(ast, "TryStar", None)) if t is not None
)
_MATCH_TYPE = getattr(ast, "Match", None)


class _Analyzer:
    """L2/L3/L4 的共享状态：工具表、导入别名、已定义名字。"""

    def __init__(self, tree, tools, entry):
        self.tree = tree
        self.tools = tools              # name -> manifest tool dict
        self.entry = entry
        self.tool_aliases = {}          # 本地名 -> 工具名（from ptc import read_file as rf）
        self.ptc_aliases = {"ptc"}      # ptc 模块的本地名（import ptc as p）
        self.emit_aliases = {"emit"}
        self.imported_names = set()
        self.defined_names = set()
        self.star_import = False
        self.unknown_ptc_imports = []   # (member_name, import_node)

    # ---- 第一遍：收集别名与名字（供 L2/L3 判定「这个名字是不是工具调用」）----

    def prepare(self):
        for node in ast.walk(self.tree):
            if isinstance(node, ast.Import):
                for alias in node.names:
                    name = alias.name or ""
                    top = name.split(".")[0]
                    if name == "ptc":
                        self.ptc_aliases.add(alias.asname or "ptc")
                        if alias.asname:
                            self.imported_names.add(alias.asname)
                    elif alias.asname:
                        self.imported_names.add(alias.asname)
                    else:
                        self.imported_names.add(top)
            elif isinstance(node, ast.ImportFrom):
                if node.level:
                    continue  # L1 已报 ForbiddenImport
                module = node.module or ""
                if module == "ptc":
                    for alias in node.names:
                        member = alias.name
                        local = alias.asname or member
                        if member == "*":
                            self.star_import = True
                            for tool_name in self.tools:
                                self.tool_aliases[tool_name] = tool_name
                            self.imported_names.update(PTC_API_NAMES)
                            continue
                        if member in self.tools:
                            self.tool_aliases[local] = member
                            self.imported_names.add(local)
                        elif member in PTC_API_NAMES:
                            self.imported_names.add(local)
                            if member == "emit":
                                self.emit_aliases.add(local)
                        else:
                            self.imported_names.add(local)
                            self.unknown_ptc_imports.append((member, node))
                else:
                    for alias in node.names:
                        if alias.name == "*":
                            self.star_import = True
                        else:
                            self.imported_names.add(alias.asname or alias.name)
            elif isinstance(node, ast.arg):
                self.defined_names.add(node.arg)
            elif isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                self.defined_names.add(node.name)
            elif isinstance(node, ast.Name):
                if isinstance(node.ctx, (ast.Store, ast.Del)):
                    self.defined_names.add(node.id)
            elif isinstance(node, ast.ExceptHandler):
                if node.name:
                    self.defined_names.add(node.name)
            elif isinstance(node, (ast.Global, ast.Nonlocal)):
                self.defined_names.update(node.names)

    def known_names(self):
        names = set(_BUILTIN_NAMES)
        names.update(self.defined_names)
        names.update(self.imported_names)
        names.update(self.ptc_aliases)
        names.update(self.tool_aliases)
        names.update(self.emit_aliases)
        names.update(PTC_API_NAMES)
        names.update({"__name__", "__doc__", "__file__"})
        return names

    # ---- 调用分类 ----

    def classify_call(self, node):
        """Call 节点 → (类别, 名字)。

        类别：tool / api / unknown_bare / unknown_ptc；不是可识别调用则 None。
        """
        func = node.func
        if isinstance(func, ast.Name):
            name = func.id
            if name in self.tool_aliases:
                return ("tool", self.tool_aliases[name])
            if name in self.tools:
                return ("tool", name)
            if name in ("emit", "log", "ToolError"):
                return ("api", name)
            if self.star_import or name in self.known_names():
                return None
            return ("unknown_bare", name)
        if (isinstance(func, ast.Attribute)
                and isinstance(func.value, ast.Name)
                and func.value.id in self.ptc_aliases):
            attr = func.attr or ""
            if attr in self.tools:
                return ("tool", attr)
            if attr in ("emit", "log", "ToolError"):
                return ("api", attr)
            return ("unknown_ptc", attr)
        return None

    # ---- L2 结构 ----

    def check_structure(self, issues):
        tree = self.tree
        parents = {}
        for parent in ast.walk(tree):
            for child in ast.iter_child_nodes(parent):
                parents[child] = parent

        for node in ast.walk(tree):
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
                self._check_annotations(node, parents, issues)

        entry_fn = None
        for stmt in tree.body:
            if isinstance(stmt, (ast.FunctionDef, ast.AsyncFunctionDef)) and stmt.name == self.entry:
                entry_fn = stmt
        expected = "def %s() -> None:" % self.entry
        if entry_fn is None:
            issues.append(_issue(
                "Structure", "缺少入口函数 %s" % self.entry, 1, 1,
                "定义零参数入口函数：%s（参数通过 ARGS 读取）" % expected,
            ))
        elif isinstance(entry_fn, ast.AsyncFunctionDef):
            issues.append(_issue(
                "Structure", "入口函数 %s 不能是 async def" % self.entry,
                entry_fn.lineno, entry_fn.col_offset + 1,
                "改为普通函数：%s" % expected,
            ))
        else:
            params = _all_args(entry_fn.args)
            if params:
                issues.append(_issue(
                    "Structure",
                    "入口函数 %s 不能带参数（%s）" % (self.entry, ", ".join(a.arg for a in params)),
                    entry_fn.lineno, entry_fn.col_offset + 1,
                    "改为零参数：%s；参数通过 ARGS 读取" % expected,
                ))
            ann = entry_fn.returns
            if ann is not None and not _is_none_annotation(ann):
                # 注解缺失由 MissingAnnotation 报；这里只管「有注解但不是 None」
                issues.append(_issue(
                    "Structure", "入口函数 %s 的返回注解必须是 None" % self.entry,
                    ann.lineno, ann.col_offset + 1,
                    "把返回注解改成 -> None：%s" % expected,
                ))

        if not self._has_emit_call():
            issues.append(_issue(
                "Structure", "脚本没有调用 emit(...)", 1, 1,
                "至少调用一次 emit(value) 提交最终结果，例如 emit({\"items\": items})",
            ))

    def _check_annotations(self, fn, parents, issues):
        is_method = _enclosing_is_class(fn, parents)
        for index, arg in enumerate(_all_args(fn.args)):
            if index == 0 and is_method and arg.arg in ("self", "cls"):
                continue
            if arg.annotation is None:
                issues.append(_issue(
                    "MissingAnnotation", "参数 %s 缺少类型注解" % arg.arg,
                    getattr(arg, "lineno", fn.lineno), getattr(arg, "col_offset", fn.col_offset) + 1,
                    "为参数 %s 加上类型注解（如 %s: str）" % (arg.arg, arg.arg),
                ))
        if fn.returns is None:
            issues.append(_issue(
                "MissingAnnotation", "函数 %s 缺少返回注解" % fn.name,
                fn.lineno, fn.col_offset + 1,
                "在签名后加上 -> None（或实际返回类型），例如 def %s(...) -> None:" % fn.name,
            ))

    def _has_emit_call(self):
        for node in ast.walk(self.tree):
            if not isinstance(node, ast.Call):
                continue
            func = node.func
            if isinstance(func, ast.Name) and func.id in self.emit_aliases:
                return True
            if (isinstance(func, ast.Attribute) and func.attr == "emit"
                    and isinstance(func.value, ast.Name) and func.value.id in self.ptc_aliases):
                return True
        return False

    # ---- L3 调用点 ----

    def check_calls(self, issues):
        for member, node in self.unknown_ptc_imports:
            issues.append(_issue(
                "UnknownTool", "ptc 模块没有成员 \"%s\"" % member,
                node.lineno, node.col_offset + 1,
                self._unknown_hint(member, prefix="ptc 模块可用工具"),
                tool=member,
            ))
        for node in ast.walk(self.tree):
            if not isinstance(node, ast.Call):
                continue
            kind = self.classify_call(node)
            if kind is None or kind[0] == "api":
                continue
            category, name = kind
            if category == "unknown_bare":
                issues.append(_issue(
                    "UnknownTool", "未知工具或未定义的名字 \"%s\"" % name,
                    node.lineno, node.col_offset + 1,
                    self._unknown_hint(name) + "；本地函数需先用 def 定义",
                    tool=name,
                ))
            elif category == "unknown_ptc":
                issues.append(_issue(
                    "UnknownTool", "ptc 模块没有名为 \"%s\" 的工具" % name,
                    node.lineno, node.col_offset + 1,
                    self._unknown_hint(name, prefix="ptc 模块可用工具") + "；另有 emit/log/ARGS/ToolError",
                    tool=name,
                ))
            elif category == "tool":
                self._check_tool_call(node, name, issues)

    def _unknown_hint(self, name, prefix="可用工具"):
        available = ", ".join(sorted(self.tools)) or "（无可用工具）"
        hint = "%s: %s" % (prefix, available)
        close = difflib.get_close_matches(name, sorted(self.tools), n=1, cutoff=0.6)
        if close:
            hint = "是否想调用 \"%s\"？%s" % (close[0], hint)
        return hint

    def _signature_hint(self, name, properties, required):
        ordered = [p for p in required if p in properties]
        ordered.extend(sorted(p for p in properties if p not in required))
        if not ordered:
            return "%s()" % name
        return "%s(%s)" % (name, ", ".join("%s=..." % p for p in ordered))

    def _check_tool_call(self, node, name, issues):
        spec = self.tools[name]
        params = spec.get("params") if isinstance(spec.get("params"), dict) else {}
        properties = params.get("properties") if isinstance(params.get("properties"), dict) else {}
        required = [r for r in (params.get("required") or []) if isinstance(r, str)]
        line, col = node.lineno, node.col_offset + 1
        signature = self._signature_hint(name, properties, required)
        param_list = ", ".join(sorted(properties)) or "（无）"

        if node.args:
            issues.append(_issue(
                "BadArgument", "%s 必须只用关键字参数调用" % name, line, col,
                "按签名传参：%s" % signature, tool=name,
            ))

        provided = set()
        for keyword in node.keywords:
            if keyword.arg is None:
                issues.append(_issue(
                    "BadArgument", "%s 的参数不能用 ** 展开" % name,
                    getattr(keyword.value, "lineno", line), getattr(keyword.value, "col_offset", col - 1) + 1,
                    "显式写出关键字参数：%s" % signature, tool=name,
                ))
                continue
            provided.add(keyword.arg)
            value_node = keyword.value
            vline = getattr(value_node, "lineno", line)
            vcol = getattr(value_node, "col_offset", col - 1) + 1
            if keyword.arg not in properties:
                issues.append(_issue(
                    "BadArgument", "%s 没有参数 \"%s\"" % (name, keyword.arg), vline, vcol,
                    "可用参数: %s；%s" % (param_list, ("必填: " + ", ".join(required)) if required else "全部可选"),
                    tool=name,
                ))
                continue
            is_literal, value = _literal_value(value_node)
            if not is_literal:
                continue
            problem = _check_schema_value(properties.get(keyword.arg), value)
            if problem is not None:
                reason, hint = problem
                issues.append(_issue(
                    "TypeMismatch", "%s 的参数 \"%s\" %s" % (name, keyword.arg, reason),
                    vline, vcol, hint, tool=name,
                ))

        for req in required:
            if req not in provided:
                issues.append(_issue(
                    "BadArgument", "%s 缺少必填参数 \"%s\"" % (name, req), line, col,
                    "必填参数: %s；签名：%s" % (", ".join(required), signature), tool=name,
                ))

    # ---- L4 结果字段 ----

    def check_result_fields(self, issues):
        _ResultFlowChecker(self, issues).check(self.tree)


class _ResultFlowChecker:
    """L4：`r = read_file(...)` 之后 `r["字段"]` 的字面量 key ∈ output.properties。

    简单数据流：按语句顺序维护「变量名 → 工具名」映射；变量被重新赋值成非该
    工具调用时清除映射；`r.get("x")` 不查（只查下标）；`read_file(...)["x"]`
    直接下标也查。分支/循环/异常路径用保守合并（各路径不一致就丢弃映射）。
    """

    def __init__(self, analyzer, issues):
        self.analyzer = analyzer
        self.issues = issues

    def check(self, tree):
        self._stmts(tree.body, {})

    # ---- statements ----

    def _stmts(self, stmts, env):
        for stmt in stmts:
            self._stmt(stmt, env)

    def _stmt(self, stmt, env):
        if isinstance(stmt, ast.Assign):
            self._expr(stmt.value, env)
            tool = self._direct_tool(stmt.value)
            for target in stmt.targets:
                self._bind_target(target, tool, env)
        elif isinstance(stmt, ast.AnnAssign):
            if stmt.annotation is not None:
                self._expr(stmt.annotation, env)
            if stmt.value is not None:
                self._expr(stmt.value, env)
                self._bind_target(stmt.target, self._direct_tool(stmt.value), env)
            elif isinstance(stmt.target, ast.Name):
                env.pop(stmt.target.id, None)
            else:
                self._expr(stmt.target, env)
        elif isinstance(stmt, ast.AugAssign):
            self._expr(stmt.value, env)
            if isinstance(stmt.target, ast.Name):
                env.pop(stmt.target.id, None)
            else:
                self._expr(stmt.target, env)
        elif isinstance(stmt, ast.Expr):
            self._expr(stmt.value, env)
        elif isinstance(stmt, ast.If):
            self._expr(stmt.test, env)
            base = dict(env)
            body_env = dict(base)
            self._stmts(stmt.body, body_env)
            else_env = dict(base)
            self._stmts(stmt.orelse, else_env)
            keep = [k for k, v in body_env.items() if else_env.get(k) == v]
            env.clear()
            env.update({k: body_env[k] for k in keep})
        elif isinstance(stmt, (ast.For, ast.AsyncFor)):
            self._expr(stmt.iter, env)
            merged = self._loop_merge(stmt, env)
            env.clear()
            env.update(merged)
        elif isinstance(stmt, ast.While):
            self._expr(stmt.test, env)
            merged = self._loop_merge(stmt, env)
            env.clear()
            env.update(merged)
        elif _TRY_TYPES and isinstance(stmt, _TRY_TYPES):
            base = dict(env)
            body_env = dict(base)
            self._stmts(stmt.body, body_env)
            else_env = dict(body_env)
            self._stmts(stmt.orelse, else_env)
            merged = dict(else_env)
            for handler in stmt.handlers:
                handler_env = dict(base)
                if handler.type is not None:
                    self._expr(handler.type, handler_env)
                if handler.name:
                    handler_env.pop(handler.name, None)
                self._stmts(handler.body, handler_env)
                for key, value in list(merged.items()):
                    if key in handler_env and handler_env[key] != value:
                        merged.pop(key, None)
            env.clear()
            env.update(merged)
            if stmt.finalbody:
                self._stmts(stmt.finalbody, env)
        elif isinstance(stmt, (ast.With, ast.AsyncWith)):
            for item in stmt.items:
                self._expr(item.context_expr, env)
                if item.optional_vars is not None:
                    for name in _target_names(item.optional_vars):
                        env.pop(name, None)
            self._stmts(stmt.body, env)
        elif isinstance(stmt, (ast.FunctionDef, ast.AsyncFunctionDef)):
            for decorator in stmt.decorator_list:
                self._expr(decorator, env)
            for default in stmt.args.defaults:
                self._expr(default, env)
            for default in stmt.args.kw_defaults:
                if default is not None:
                    self._expr(default, env)
            for arg in _all_args(stmt.args):
                if arg.annotation is not None:
                    self._expr(arg.annotation, env)
            if stmt.returns is not None:
                self._expr(stmt.returns, env)
            self._stmts(stmt.body, {})
        elif isinstance(stmt, ast.ClassDef):
            for decorator in stmt.decorator_list:
                self._expr(decorator, env)
            for base in stmt.bases:
                self._expr(base, env)
            for keyword in stmt.keywords:
                self._expr(keyword.value, env)
            self._stmts(stmt.body, {})
        elif isinstance(stmt, ast.Return):
            if stmt.value is not None:
                self._expr(stmt.value, env)
        elif isinstance(stmt, ast.Raise):
            if stmt.exc is not None:
                self._expr(stmt.exc, env)
            if stmt.cause is not None:
                self._expr(stmt.cause, env)
        elif isinstance(stmt, ast.Assert):
            self._expr(stmt.test, env)
            if stmt.msg is not None:
                self._expr(stmt.msg, env)
        elif isinstance(stmt, ast.Delete):
            for target in stmt.targets:
                if isinstance(target, ast.Name):
                    env.pop(target.id, None)
                else:
                    self._expr(target, env)
        elif _MATCH_TYPE is not None and isinstance(stmt, _MATCH_TYPE):
            self._expr(stmt.subject, env)
            base = dict(env)
            results = []
            for case in stmt.cases:
                case_env = dict(base)
                if getattr(case, "guard", None) is not None:
                    self._expr(case.guard, case_env)
                self._stmts(case.body, case_env)
                results.append(case_env)
            results.append(base)
            env.clear()
            env.update({k: v for k, v in base.items() if all(r.get(k) == v for r in results)})
        else:
            # Import / ImportFrom / Pass / Break / Continue / Global / Nonlocal 等：无表达式
            for child in ast.iter_child_nodes(stmt):
                if isinstance(child, ast.expr):
                    self._expr(child, env)
                elif isinstance(child, ast.stmt):
                    self._stmt(child, env)

    def _loop_merge(self, stmt, env):
        base = dict(env)
        body_env = dict(base)
        for name in _target_names(getattr(stmt, "target", None)):
            body_env.pop(name, None)
        self._stmts(stmt.body, body_env)
        else_env = dict(base)
        self._stmts(stmt.orelse, else_env)
        return {k: v for k, v in base.items()
                if body_env.get(k) == v and else_env.get(k) == v}

    def _bind_target(self, target, tool, env):
        if isinstance(target, ast.Name):
            if tool:
                env[target.id] = tool
            else:
                env.pop(target.id, None)
        elif isinstance(target, (ast.Tuple, ast.List)):
            for elt in target.elts:
                self._bind_target(elt, None, env)
        elif isinstance(target, ast.Starred):
            self._bind_target(target.value, None, env)
        elif isinstance(target, ast.Subscript):
            self._expr(target, env)
        elif isinstance(target, ast.Attribute):
            self._expr(target.value, env)

    # ---- expressions ----

    def _direct_tool(self, node):
        if not isinstance(node, ast.Call):
            return None
        kind = self.analyzer.classify_call(node)
        if kind is not None and kind[0] == "tool":
            return kind[1]
        return None

    def _expr(self, node, env):
        if node is None:
            return
        if isinstance(node, ast.Subscript):
            self._check_subscript(node, env)
            self._expr(node.value, env)
            self._expr(node.slice, env)
            return
        if isinstance(node, ast.Call):
            self._expr(node.func, env)
            for arg in node.args:
                self._expr(arg, env)
            for keyword in node.keywords:
                self._expr(keyword.value, env)
            return
        if isinstance(node, ast.Lambda):
            for default in node.args.defaults:
                self._expr(default, env)
            for default in node.args.kw_defaults:
                if default is not None:
                    self._expr(default, env)
            inner = dict(env)
            for arg in _all_args(node.args):
                inner.pop(arg.arg, None)
            self._expr(node.body, inner)
            return
        if isinstance(node, (ast.ListComp, ast.SetComp, ast.GeneratorExp, ast.DictComp)):
            inner = dict(env)
            for generator in node.generators:
                self._expr(generator.iter, inner)
                for name in _target_names(generator.target):
                    inner.pop(name, None)
                for condition in generator.ifs:
                    self._expr(condition, inner)
            if isinstance(node, ast.DictComp):
                self._expr(node.key, inner)
                self._expr(node.value, inner)
            else:
                self._expr(node.elt, inner)
            return
        for child in ast.iter_child_nodes(node):
            if isinstance(child, ast.expr):
                self._expr(child, env)

    def _check_subscript(self, node, env):
        slice_node = node.slice
        if not (isinstance(slice_node, ast.Constant) and isinstance(slice_node.value, str)):
            return
        key = slice_node.value
        base = node.value
        tool_name = None
        if isinstance(base, ast.Name):
            tool_name = env.get(base.id)
        elif isinstance(base, ast.Call):
            tool_name = self._direct_tool(base)
        if not tool_name:
            return
        spec = self.analyzer.tools.get(tool_name)
        if not isinstance(spec, dict):
            return
        output = spec.get("output")
        if not isinstance(output, dict):
            return
        properties = output.get("properties")
        if not isinstance(properties, dict):
            return
        if key in properties:
            return
        hint = _result_field_hint(tool_name, properties)
        self.issues.append(_issue(
            "UnknownResultField",
            "%s 的返回里没有字段 \"%s\"" % (tool_name, key),
            node.lineno, node.col_offset + 1, hint, tool=tool_name,
        ))


# ---------------------------------------------------------------------------
# L5 预算预检
# ---------------------------------------------------------------------------


def check_budget(source, tree, limits):
    issues = []
    size = len(source.encode("utf-8"))
    max_bytes = int(limits.get("max_script_bytes", 0) or 0)
    if max_bytes and size > max_bytes:
        issues.append(_issue(
            "TooLarge", "脚本体积 %d 字节超过上限 %d 字节" % (size, max_bytes), 1, 1,
            "精简脚本：上限 %d 字节（约 800 行）；公共逻辑合并，重复代码用循环表达" % max_bytes,
        ))
    max_lines = int(limits.get("max_lines", 0) or 0)
    line_count = len(source.splitlines())
    if max_lines and line_count > max_lines:
        issues.append(_issue(
            "TooLarge", "脚本 %d 行超过上限 %d 行" % (line_count, max_lines), 1, 1,
            "精简脚本：上限 %d 行；把大数据处理交给工具或循环" % max_lines,
        ))
    for node in ast.walk(tree):
        if not isinstance(node, ast.Call):
            continue
        func = node.func
        if not (isinstance(func, ast.Name) and func.id == "range"):
            continue
        if len(node.args) != 1 or node.keywords:
            continue
        is_literal, value = _literal_value(node.args[0])
        if is_literal and isinstance(value, int) and not isinstance(value, bool) and value > RANGE_WARN_LIMIT:
            issues.append(_issue(
                "Warning",
                "range(%d) 上界 %d 超过建议上限 %d" % (value, value, RANGE_WARN_LIMIT),
                node.lineno, node.col_offset + 1,
                "确认循环范围 ≤ %d；过大的循环会撞上工具调用次数（32）或 60s 时间预算" % RANGE_WARN_LIMIT,
            ))
    return issues


# ---------------------------------------------------------------------------
# 校验入口（--check 与 --run 都跑；in-process 测试也直接调它）
# ---------------------------------------------------------------------------


def validate_source(source, init):
    """跑 L0–L5，返回按 (line, col) 排序的诊断 list。

    kind == "Warning" 不拒绝；其余 kind 都算拒绝。L0 失败时直接返回（AST 都
    没有，后续层无从谈起）。
    """
    init = init if isinstance(init, dict) else {}
    limits = normalize_limits(init.get("limits"))
    tools = _normalize_tools(init.get("tools"))
    entry = init.get("entry")
    if not isinstance(entry, str) or not entry.isidentifier():
        entry = "main"
    filename = _script_filename(init.get("name"))
    if not isinstance(source, str):
        return [_issue("Syntax", "脚本源码不是字符串", 1, 1, "source 帧的 text 必须是字符串")]

    # L0 编译
    try:
        compile(source, filename, "exec")
        tree = ast.parse(source, filename=filename, mode="exec")
    except SyntaxError as exc:
        return [_syntax_issue(exc)]
    except (ValueError, TypeError, MemoryError, RecursionError) as exc:
        return [_issue("Syntax", "脚本无法编译：%s" % exc, 1, 1,
                       "检查源码是否含 NUL 字节或超出解释器编译限制")]

    issues = []
    # L1 护栏
    issues.extend(check_guard(tree))
    # L2 结构 / L3 调用点 / L4 结果字段
    analyzer = _Analyzer(tree, tools, entry)
    analyzer.prepare()
    analyzer.check_structure(issues)
    analyzer.check_calls(issues)
    analyzer.check_result_fields(issues)
    # L5 预算预检
    issues.extend(check_budget(source, tree, limits))

    issues.sort(key=lambda item: (item["line"], item["col"]))
    return issues


# ---------------------------------------------------------------------------
# 运行时：受限 builtins、协议帧、Runner
# ---------------------------------------------------------------------------


def _safe_import(name, globals=None, locals=None, fromlist=(), level=0):
    """脚本内 import 的运行期闸门：与静态 L1 共用同一份 FORBIDDEN_MODULES。

    为什么需要它：`import x` 编译成 IMPORT_NAME 字节码，CPython 从帧的
    f_builtins 里取 `__import__` 调用 —— 若直接从 builtins 里删掉 __import__，
    连允许的 `import math` 都会 ImportError。所以换成只放行白名单根模块的 shim。
    """
    if level:
        raise ImportError("ptc 脚本不支持相对导入: %r" % (name,))
    root = str(name).split(".")[0]
    if root in FORBIDDEN_MODULES:
        raise ImportError("ptc 脚本禁止 import %s" % root)
    return _REAL_IMPORT(name, globals, locals, fromlist, level)


def build_safe_builtins():
    """内置 builtins 的拷贝：剔除 FORBIDDEN_BUILTINS 与 __loader__/__spec__ 等。

    `__build_class__` 必须保留（class / dataclass 依赖它）。
    """
    safe = {}
    for name, value in vars(_builtins).items():
        if name in FORBIDDEN_BUILTINS or name in _EXCLUDED_BUILTINS:
            continue
        safe[name] = value
    safe["__import__"] = _safe_import
    return safe


def _write_frame(out_stream, frame):
    """写一帧 JSON（UTF-8、一行、flush）。out_stream 是二进制流。"""
    data = json.dumps(frame, ensure_ascii=False, separators=(",", ":"), allow_nan=False)
    out_stream.write(data.encode("utf-8") + b"\n")
    out_stream.flush()


def _read_frame(stream):
    """读一帧 JSON（跳过空行）。EOF 返回 None；坏帧抛 ProtocolError。"""
    while True:
        raw = stream.readline()
        if not raw:
            return None
        if isinstance(raw, bytes):
            try:
                text = raw.decode("utf-8")
            except UnicodeDecodeError as exc:
                raise ProtocolError("帧不是合法 UTF-8: %s" % exc)
        else:
            text = raw
        text = text.strip()
        if not text:
            continue
        try:
            obj = json.loads(text)
        except ValueError as exc:
            raise ProtocolError("帧不是合法 JSON: %s" % exc)
        if not isinstance(obj, dict):
            raise ProtocolError("帧必须是 JSON 对象")
        return obj


def _script_line(exc):
    """脚本内最后一行 traceback 的 lineno（filename 以 "<ptc:" 开头的最后一帧）。

    取不到返回 0。最后（最深）一帧指向真正出错的那行，而不是 main() 入口行。
    """
    line = 0
    tb = getattr(exc, "__traceback__", None)
    while tb is not None:
        filename = tb.tb_frame.f_code.co_filename
        if isinstance(filename, str) and filename.startswith("<ptc:"):
            line = tb.tb_lineno or 0
        tb = tb.tb_next
    return line


def _apply_runtime_limits(limits, err_stream):
    """§11.1：递归上限由 runner 设定；RLIMIT_AS 仅在 memory_limit_mb > 0 时设。"""
    try:
        sys.setrecursionlimit(1000)
    except Exception:
        pass
    memory_mb = int(limits.get("memory_limit_mb", 0) or 0)
    if memory_mb <= 0:
        return
    try:
        import resource  # runner 自己可以用；脚本的静态 L1 禁 resource
        limit = memory_mb * 1024 * 1024
        soft, hard = resource.getrlimit(resource.RLIMIT_AS)
        if hard != resource.RLIM_INFINITY and (hard < limit):
            limit = hard
        resource.setrlimit(resource.RLIMIT_AS, (limit, hard))
    except Exception as exc:
        try:
            err_stream.write("ptc_runner: 设置内存上限失败（忽略）: %s\n" % exc)
            err_stream.flush()
        except Exception:
            pass


class Runner:
    """一帧 init + 一帧 source 之后的一次 --check / --run。"""

    def __init__(self, init, source, in_stream, out_stream, err_stream):
        self.init = init
        self.source = source
        self.in_stream = in_stream
        self.out_stream = out_stream
        self.err_stream = err_stream
        self.limits = normalize_limits(init.get("limits"))
        self.tools = _normalize_tools(init.get("tools"))
        entry = init.get("entry")
        self.entry_name = entry if isinstance(entry, str) and entry else "main"
        args = init.get("args")
        self.args = args if isinstance(args, dict) else {}
        self.script_filename = _script_filename(init.get("name"))
        self.tool_calls = 0
        self.next_id = 1
        self.start_time = None

    # ---- 通道 ----

    def _write(self, frame):
        _write_frame(self.out_stream, frame)

    def _diag(self, message):
        try:
            self.err_stream.write("ptc_runner: %s\n" % message)
            self.err_stream.flush()
        except Exception:
            pass

    # ---- 入口 ----

    def execute(self, check_only):
        issues = validate_source(self.source, self.init)
        warnings = [item for item in issues if item.get("kind") == "Warning"]
        rejecting = [item for item in issues if item.get("kind") != "Warning"]
        for item in warnings:
            self._diag("warning: line %s col %s: %s | %s" % (
                item.get("line"), item.get("col"), item.get("message"), item.get("hint")))
        if rejecting:
            payload, elided = truncate_issues(rejecting, self.limits)
            frame = {"type": "check_failed", "issues": payload}
            if elided:
                frame["elided"] = elided
            self._write(frame)
            return 0
        if check_only:
            self._write({"type": "check_ok"})
            return 0
        return self._run()

    # ---- 执行 ----

    def _run(self):
        _apply_runtime_limits(self.limits, self.err_stream)
        ptc_module = self._build_ptc_module()
        globals_dict = self._build_globals(ptc_module)
        previous_ptc = sys.modules.get("ptc")
        previous_stdout = sys.stdout
        sys.modules["ptc"] = ptc_module
        sys.stdout = sys.stderr  # 脚本的 print 进 stderr，不污染协议 stdout
        self.start_time = time.monotonic()
        try:
            code = compile(self.source, self.script_filename, "exec")
            exec(code, globals_dict)
            entry = globals_dict.get(self.entry_name)
            if not callable(entry):
                raise RuntimeError("入口函数 %s 未定义或不可调用" % self.entry_name)
            entry()
        except BaseException as exc:  # SystemExit / KeyboardInterrupt 也捕获
            line = _script_line(exc)
            try:
                traceback.print_exception(type(exc), exc, exc.__traceback__, file=self.err_stream)
            except Exception:
                pass
            kind = type(exc).__name__ or "Runtime"
            message = str(exc) or kind
            try:
                self._write({"type": "error",
                             "error": {"kind": kind, "message": message, "line": line}})
            except Exception:
                pass
            return 0
        finally:
            sys.stdout = previous_stdout
            if previous_ptc is None:
                sys.modules.pop("ptc", None)
            else:
                sys.modules["ptc"] = previous_ptc
        wall_ms = int(round((time.monotonic() - self.start_time) * 1000))
        try:
            self._write({"type": "done",
                         "stats": {"tool_calls": self.tool_calls, "wall_ms": wall_ms}})
        except Exception:
            pass
        return 0

    def _build_globals(self, ptc_module):
        safe_builtins = build_safe_builtins()
        globals_dict = {
            "__name__": "<ptc>",
            "__doc__": None,
            "__package__": None,
            "__loader__": None,
            "__spec__": None,
            "__builtins__": safe_builtins,
            "ptc": ptc_module,
        }
        # 预置公开 API 与工具函数：脚本不写 import 也能 `ptc.read_file(...)` /
        # `read_file(...)`（静态 L2/L3 接受这两种写法，运行期必须一致）。
        for name in getattr(ptc_module, "__all__", []):
            globals_dict[name] = getattr(ptc_module, name)
        return globals_dict

    def _build_ptc_module(self):
        module = types.ModuleType("ptc")
        module.__doc__ = "PTC 脚本 API（宿主注入）：工具函数、emit / log / ARGS / ToolError。"
        public = []
        setattr(module, "ARGS", MappingProxyType(dict(self.args)))
        public.append("ARGS")
        setattr(module, "ToolError", ToolError)
        public.append("ToolError")
        setattr(module, "emit", self._emit)
        public.append("emit")
        setattr(module, "log", self._log)
        public.append("log")
        for name, spec in self.tools.items():
            if name in PTC_API_NAMES:
                continue
            setattr(module, name, self._make_tool_function(name, spec))
            public.append(name)
        module.__all__ = public
        return module

    def _make_tool_function(self, name, spec):
        params = spec.get("params") if isinstance(spec.get("params"), dict) else {}
        properties = params.get("properties") if isinstance(params.get("properties"), dict) else None
        required = [r for r in (params.get("required") or []) if isinstance(r, str)]

        def impl(kwargs):
            # 形如 def f(**kw)：位置参数自然会 TypeError（脚本运行期报错）
            if properties is not None:
                for key in kwargs:
                    if key not in properties:
                        raise TypeError("%s() got an unexpected keyword argument %r" % (name, key))
                for key in required:
                    if key not in kwargs:
                        raise TypeError("%s() missing required argument: %r" % (name, key))
            try:
                json.dumps(kwargs, ensure_ascii=False, allow_nan=False)
            except (TypeError, ValueError) as exc:
                raise TypeError("%s() 的参数必须可 JSON 序列化: %s" % (name, exc))
            return self._call_tool(name, kwargs)

        # 用工具名生成 `def <tool>(**kwargs)` 代码对象：位置参数的自然 TypeError
        # 里会带工具名（def tool(**kw) 只会报 "tool() takes 0 positional..."）。
        tool = None
        if name.isidentifier() and not keyword.iskeyword(name):
            namespace = {"__builtins__": {}, "_ptc_impl": impl}
            try:
                exec("def %s(**kwargs):\n    return _ptc_impl(kwargs)\n" % name, namespace)
                tool = namespace.get(name)
            except Exception:
                tool = None
        if tool is None:
            def tool(**kwargs):
                return impl(kwargs)
        tool.__name__ = name
        tool.__qualname__ = name
        tool.__doc__ = spec.get("description") or ("调用工具 %s（阻塞等宿主返回）" % name)
        return tool

    def _call_tool(self, name, args):
        call_id = self.next_id
        self.next_id += 1
        self.tool_calls += 1
        try:
            self._write({"type": "tool_call", "id": call_id, "tool": name, "args": args})
        except OSError as exc:
            raise RuntimeError("无法向宿主发送 tool_call 帧: %s" % exc)
        while True:
            try:
                frame = _read_frame(self.in_stream)
            except ProtocolError as exc:
                self._diag("忽略坏的宿主帧: %s" % exc)
                continue
            if frame is None:
                raise RuntimeError("等待 tool_result 时宿主关闭了 stdin")
            if frame.get("type") != "tool_result":
                self._diag("忽略非 tool_result 帧: %r" % (frame.get("type"),))
                continue
            if frame.get("id") != call_id:
                self._diag("忽略 id 不匹配的 tool_result: %r" % (frame.get("id"),))
                continue
            break
        if frame.get("ok"):
            return frame.get("result")
        error = frame.get("error")
        if not isinstance(error, dict):
            error = {}
        code = str(error.get("code") or "ToolError")
        message = str(error.get("message") or "工具 %s 调用失败" % name)
        raise ToolError(message, tool=name, code=code)

    def _emit(self, value):
        try:
            json.dumps(value, ensure_ascii=False, allow_nan=False)
        except (TypeError, ValueError) as exc:
            raise TypeError("emit 的 value 必须可 JSON 序列化: %s" % exc)
        self._write({"type": "emit", "value": value})

    def _log(self, msg):
        text = str(msg)
        sys.stderr.write(text + "\n")
        try:
            sys.stderr.flush()
        except Exception:
            pass


# ---------------------------------------------------------------------------
# main
# ---------------------------------------------------------------------------


def _build_arg_parser():
    parser = argparse.ArgumentParser(
        prog="ptc_runner.py", description="PTC 脚本执行器（JSON-lines over stdio）")
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--check", action="store_true", help="只跑 L0–L5 静态校验，不执行脚本")
    group.add_argument("--run", action="store_true", help="校验通过后 exec 脚本并调用入口函数")
    return parser


def _protocol_error(out_stream, message):
    try:
        _write_frame(out_stream, {"type": "error",
                                  "error": {"kind": "Protocol", "message": message, "line": 0}})
    except Exception:
        pass


def main(argv=None):
    args = _build_arg_parser().parse_args(argv)
    in_stream = sys.stdin.buffer
    out_stream = sys.stdout.buffer
    err_stream = sys.stderr

    try:
        init = _read_frame(in_stream)
    except ProtocolError as exc:
        err_stream.write("ptc_runner: init 帧不可解析: %s\n" % exc)
        return 1
    if init is None:
        err_stream.write("ptc_runner: 没有收到 init 帧（stdin 为空）\n")
        return 1
    if init.get("type") != "init":
        _protocol_error(out_stream, "首帧必须是 init，收到 %r" % (init.get("type"),))
        return 1

    try:
        source_frame = _read_frame(in_stream)
    except ProtocolError as exc:
        _protocol_error(out_stream, "source 帧不可解析: %s" % exc)
        return 1
    if source_frame is None:
        err_stream.write("ptc_runner: 没有收到 source 帧\n")
        return 1
    if source_frame.get("type") != "source":
        _protocol_error(out_stream, "次帧必须是 source，收到 %r" % (source_frame.get("type"),))
        return 1
    source = source_frame.get("text")
    if not isinstance(source, str):
        _protocol_error(out_stream, "source 帧的 text 必须是字符串")
        return 1

    runner = Runner(init, source, in_stream, out_stream, err_stream)
    try:
        runner.execute(check_only=bool(args.check))
    except OSError:
        # 宿主关掉了 stdout（管道断开）：无处可报，静默退出
        return 0
    return 0


if __name__ == "__main__":
    sys.exit(main())
