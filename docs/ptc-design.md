# Programmatic Tool Calling（PTC）落地方案

> 技术思路见 [PTC.md](./PTC.md)。本文档是 yagent 中 PTC 能力的完整技术设计。
>
> 涉及模块：`internal/ptc`（新增）、`internal/toolspec`、`internal/tools`、`internal/config`、`dist/bin/ptc_runner.py`（新增）。

---

## 1. 背景与目标

### 1.1 PTC 的技术思路

传统 Function Calling 中，模型逐个发起工具调用，每一步都要等待应用执行并回传结果，中间结果全部进入上下文窗口被反复 tokenize 与推理。Programmatic Tool Calling 把编排从「LLM 在环的逐次对话」变成「单次代码生成 + 确定性编排」：模型写一段程序，在运行时里完成循环、条件判断、聚合与排序，只把最终的精简结构化结果回传给模型。AWS 在 19 个生产 Agent 上的 A/B 数据是平均输入 token 下降 77%、延迟下降 21%。

PTC 的工程支柱有三条：

1. **`output_schema` 显式声明** —— 模型生成代码时看不到任何中间返回，只能依据声明的返回结构来写，否则会触发 `KeyError` 或类型错误。
2. **执行前静态验证** —— 在代码跑起来之前拦截语法错误、非法工具名、参数不匹配与危险模式。这套验证不需要训练数据，随工具目录演进自动适应。
3. **准入控制** —— 工具声明自己可以被谁调用（程序 / 模型直接调用）。写操作与需要审批的动作默认只走直接调用，维持清晰的授权边界。

### 1.2 硬约束与本方案的应对

| 约束 | 本方案的应对 |
|---|---|
| **不使用沙箱技术** | 脚本以子进程方式在**真 CPython** 中执行（`exec`）。不引入容器 / seccomp / V8 / 虚拟机。静态检查是**策略护栏**而非安全边界（§11）；沙箱后置，执行协议预留接缝（§11.4） |
| **执行语言为 Python** | 完整 Python 3，**不做语言子集限制**：`try/except`、类、dataclass、生成器、推导式、纯计算 stdlib 全部可用 |
| **代码必须类型化、易于静态检测** | 工具签名由 input schema 生成、返回结构由 output schema 声明，并有 `ptc.pyi` 类型存根；强制函数注解；执行前跑 L0–L5 校验（编译 / 护栏 / 结构 / 调用点 / 结果字段），诊断带 `行:列` 与可操作提示 |
| **模型一次写不对，需要 coding → pycompile → coding 的反复** | 脚本落成本地文件；独立的 `ptc_check`（只校验不执行）随时可跑；`ptc_edit` 做增量局部修改；`ptc_run` 支持指定入口 + 参数注入做局部试跑 |
| **重写大量代码不可接受** | `ptc_write` 默认拒绝覆盖已存在脚本；编辑用唯一命中的 find/replace + `base_sha256` 乐观并发；回执只带 diff |
| **脚本只能落在 /tmp 下的 ptc 子目录** | 根目录写死常量 `/tmp/ptc`（不做配置键）；六个工具的 schema 中不存在任何路径参数 |

### 1.3 明确不做的事

- 不引入沙箱（容器 / seccomp / gVisor / V8 / 远程执行）。
- 在沙箱落地之前，PTC 的隔离等级 = 「与 yagent 同 uid 的子进程」；静态护栏**不是**安全边界（§11.3）。
- 不提供 PTC 专属的文件系统 / 网络 API。脚本要读文件、跑命令、开网页，就去调对应的**工具**（`read_file` / `run_bash` / `browser_*`），由宿主把关。

---

## 2. 总体架构

```
LLM（Director / 子 Agent）
   │  普通 tool_call：ptc_write / ptc_edit / ptc_check / ptc_read / ptc_help / ptc_run
   ▼
┌──────────────────────────── 宿主 Go ────────────────────────────┐
│  Surface.Lookup(name) → Adapter.Call → ToolFunc                 │
│      │                                                          │
│      ├─ 1. internal/ptc/paths.go：name 正则 → 拼路径 → 加固校验   │
│      ├─ 2. BuildManifest(Surface)  ← 只收 Callers&Programmatic   │
│      │        且 StateReady 的工具（不触发 Materialize）          │
│      ├─ 3. spawn: python3 -I -S -B ptc_runner.py（独立进程组）    │
│      │      ↕ JSON-lines RPC                                    │
│      │   子进程：compile → L1..L5 校验 → exec 执行脚本            │
│      │      遇到 ptc.xxx(...) → 发 tool_call 行 → 阻塞等待       │
│      │      宿主收到 → Lookup → Callers 准入 → 参数校验          │
│      │                → Adapter.Call → 写回 tool_result 行       │
│      │      脚本 emit(v) → 发 emit 行 → 宿主收集                 │
│      ├─ 4. 收 done / error → 组装最终返回值                      │
│      └─ 5. 走 toolresult.Gate → 作为 1 条 RoleTool 消息回灌模型   │
└─────────────────────────────────────────────────────────────────┘
```

要点：

- **工具调用是脚本唯一的对外出口**：`ptc` 模块的函数由宿主注入，每次调用都是一行 JSON 请求，宿主侧走 `Surface.Lookup → Callers 准入 → 参数校验 → Adapter.Call → WorkspaceGuard`。
- **中间工具结果不进模型上下文**（这正是 PTC 的 token 收益来源）；只有脚本 `emit()` 的内容回灌。
- PTC 工具本身是普通 `function` 工具，因此 **`internal/llm` 层不需要改动**（OpenAI 的 `convertTools` 与 Anthropic 的 `buildRequestBody` 都只认 `Type == "function"`）。
- 脚本在**独立子进程**里跑：宿主状态不被脚本内存影响，脚本崩溃/超时只影响那一次调用。

---

## 3. 核心设计决策

| # | 决策 | 理由 |
|---|---|---|
| D1 | **直接用真 CPython 执行脚本（子进程 + `exec`），不做语言子集限制** | PTC 脚本要写循环、条件、聚合、异常处理和数据整形。语言子集解释器会砍掉 `try/except`（盲写代码唯一的自愈手段）、类、dataclass、生成器与大部分 stdlib；而且模型写的是标准 Python，子集约束会制造大量「写法合法但被拒」的校验失败，与「模型盲写代码」的失败模式叠加。能力优先，隔离后置 |
| D2 | **静态检查是「策略护栏 + 接口校验」，不是安全边界** | 禁 I/O、禁进程、禁网络、禁动态执行、禁 dunder 属性 —— 它挡住的是 prompt injection 转译成代码的第一道门（注入要变成动作，必须写成 `import os` / `open(...)` / `__class__` 这类显式代码，静态可查）。名单式检查不可能穷举，因此文档里明写「可被刻意绕过」（§11.3） |
| D3 | **类型化双源：input schema + output schema** | input schema 生成参数签名（参数名/类型/必填/枚举/范围）；output schema 声明返回结构，支撑 `r["字段"]` 的存在性静态检查，直接消灭 PTC 最主要的失败模式 `KeyError` |
| D4 | **宿主侧二次校验，不信任子进程** | 子进程发来的每个 `tool_call`，宿主仍要 `Surface.Lookup` → `Callers` 准入 → 参数校验 → `Adapter.Call`（其中还有 `WorkspaceGuard`）。这是宿主进程内的真边界 |
| D5 | **中间结果不过 Gate，最终 emit 过 Gate 一次** | `toolresult.Gate.Apply` 是「先存 artifact 再截断正文」，对脚本依赖的中间结果会破坏数据结构（截断后的 JSON 不能再解析）。内部结果只受 `max_result_bytes` 硬上限约束，**超限返回错误而不是截断**；`ptc_run` 最终返回值照常过 Gate |
| D6 | **脚本是磁盘上的文件** | 迭代式开发的必然要求：上下文压缩 / 重启 / 换 turn 后脚本仍在；校验可以独立于执行反复进行；编辑是增量的 |
| D7 | **脚本根写死 `/tmp/ptc`** | 用户约束。代价是要自己顶住共享 `/tmp` 的预置与占位攻击（§4.3），以及系统清理导致脚本蒸发（§4.4） |
| D8 | **`ptc_run` 首次执行需用户确认** | exec 之后脚本与 shell 等价。`run_bash` 碰到工作区外路径或危险命令要用户点头（`WorkspaceGuard`），如果 PTC 静默执行任意 Python，就成了一个**绕过该授权语义的 shell**。确认结果沿用既有的会话级缓存 |
| D9 | **沙箱后置，接缝留在 spawn 那一行** | `init / tool_call / tool_result / emit / done` 帧与 `ptc` 模块 API 从第一天就定死；将来把 `exec.CommandContext` 换成沙箱化 spawn，脚本、协议、工具面一行不改，护栏保留为纵深防御 |

---

## 4. 脚本存储与路径约束

### 4.1 路径铁律

```go
// internal/ptc/paths.go —— 唯一事实源；不做配置键（仅包内 var 供测试覆盖）
const ptcRoot = "/tmp/ptc"
// 完整形状： /tmp/ptc/u<uid>/<projectID>/<name>.py
```

1. **工具不接受任何路径入参**：六个 `ptc_*` 的 input schema 里不存在 `path` / `file` / `file_path` / `dir` / `cwd` / `root` 字段。由一条单测直接断言 properties 集合。
2. **目标路径永远由宿主拼接**：`name` 正则校验 → `filepath.Join(root, "u"+euid, projectID, name+".py")` → 前缀断言。
3. `name` 必须匹配 `^[a-z0-9_]{1,40}$`，不得为保留名 `ptc`；`../evil`、`a/b`、`..`、含空白、超长一律拒绝。
4. **前缀断言在 realpath 之后做**：macOS 上 `/tmp` 是 `/private/tmp` 的符号链接 → 用 `EvalSymlinks` 得到 `realRoot`，后续比较基于 `realRoot`。**不得使用 `os.TempDir()`**（它返回 `/var/folders/...`，会破坏约束）。
5. `u<uid>` 这一级把多用户隔开。
6. 只读工具（`ptc_help` / `ptc_read` / `ptc_check`）同样受这条常量约束，不因只读而放开。
7. `projectID` 复用 `internal/projectid.Compute(workDir)`，与 artifact / blueprint / rollout 同一主键。

> **适用范围**：约束作用于**模型编写的 PTC 脚本**。执行器本体 `ptc_runner.py` 随产品经 `internal/embedbin` 分发到 `~/.yagent/bin/`（与 `plasma.pyz` 同一机制，`.py` 权限 0700），不受此约束。

### 4.2 目录布局

```
/tmp/ptc/u<uid>/<projectID>/        # 目录 0700（逐级 owner 校验）
  ptc.pyi                           # 宿主从 manifest 生成的类型存根（只读）
  .lock                             # flock，跨进程写锁
  <name>.py                         # 脚本，0600
  <name>.py.state.json              # {sha256, check, last_run, fail_streak}（宿主写）
```

### 4.3 共享 `/tmp` 的加固（fail-closed）

`/tmp` 是 1777（含 sticky）目录。sticky 位能阻止别人删除**我们的**文件，但**阻止不了别人预置**：在 `/tmp/ptc/...` 放符号链接、放他人 owner 的目录、把目录替换成普通文件。因此每次操作都必须自己校验：

| 威胁 | 对策 |
|---|---|
| 预置符号链接指向 `~/.ssh/authorized_keys` | 逐级 `os.Lstat`（**不跟随**）；任何一级是 symlink → 拒 `UnsafeRoot`；打开文件用 `O_NOFOLLOW` |
| 预置他人 owner 的目录 / 目录被替换成普通文件 | 已存在则要求：是目录 **且** `stat.Uid == os.Geteuid()` **且** `mode & 0077 == 0`；否则拒，**不尝试修复** |
| 文件被替换为硬链接到敏感文件（`O_NOFOLLOW` 不挡硬链接） | 打开后 `f.Stat()` 校验「普通文件 + `Uid == euid` + `Nlink == 1`」，并记录 dev/ino |
| 目录不存在 | 逐级 `os.Mkdir`（**不用 `MkdirAll`**，为了对每一级都能校验）+ `chmod 0700` |
| TOCTOU | 收窄窗口（stat → open → fstat 复核）；「同 uid 进程之间不设防」写入残余风险（§11.5） |
| 写入被打断 | 同目录 `O_EXCL|O_NOFOLLOW` 临时文件 + fsync + `rename` 覆盖；覆盖前校验目标 lstat 为普通非符号链接 |
| 并发 | `flock` on `/tmp/ptc/u<uid>/<projectID>/.lock`，整条 write / edit / check / run 为临界区 |

### 4.4 生命周期与失效处置

`/tmp` 非持久：系统会按策略清理、重启可能清空。因此：

- 六个工具每次操作前 `stat` 目标文件；缺失 → `ScriptMissing`，hint 写死一句「/tmp may have been cleaned; recreate with ptc_write」。
- `ptc_help(topic="scripts")` 的列表实时反映磁盘现状。
- `*.state.json`（校验缓存）同生同死 —— **缓存丢失只是重新校验一次（<100 ms），无正确性影响**。
- 不做启动期 GC、不设 `script_ttl`（系统会清；也避免碰别人的东西）。
- 一个 turn 之内的迭代不受影响；跨 turn 若脚本蒸发，最坏情况就是重写一次，且提示是可操作的。

### 4.5 根位置不可用时的处置

`Available()` 判否：`/tmp` 不存在或不可写、`/tmp/ptc` 非目录、或任一级校验失败 → 六个 `ptc_*` 工具**全部不进工具面**（写入 `Surface.Skipped()`，与缺 python3 时 `delegate_meta` 不进工具面的先例一致）。`[tools.ptc] enable` 仍是总开关（schema v2 前叫 `enabled`）。

---

## 5. 工具面

六个工具，全部 `Effect: EffectPtc`（新标签）、`Callers: CallerDirect`（永不出现在程序化 manifest 里 → 无递归）。

| 工具 | 入参 | 语义与返回 | 属性 |
|---|---|---|---|
| `ptc_help` | `topic?: str` | 无参 → 返回 `ptc.pyi` 存根（每个工具的**类型化签名 + 返回字段**）；`topic=<工具名>` → 单工具 input/output schema；`topic="scripts"` → 现有脚本列表 + 最近状态 | 只读，可并行；`NeedsAuth: false` |
| `ptc_write` | `name, code, overwrite=false` | **创建**脚本；已存在且 `overwrite=false` → 拒绝并引导改用 `ptc_edit`。返回 `{ok, name, path, sha256, lines, check:{…}}` | Mutates + Serial；`NeedsAuth: false` |
| `ptc_edit` | `name, base_sha256, edits[]` | 原子批量 find/replace（§6）。返回 `{ok, applied, diff(≤4 KiB), sha256, lines, check:{…}}` | Mutates + Serial；`NeedsAuth: false` |
| `ptc_read` | `name, start_line?, max_lines?` | 行号化返回（`<n>\t<line>`）+ `sha256`（供下一次 `ptc_edit` 的 `base_sha256`）+ `total_lines` | 只读，可并行；`NeedsAuth: false` |
| `ptc_check` | `name` | **只校验不执行**。返回 `{ok, sha256, diagnostics[], elided}` | 只读，可并行；`NeedsAuth: false` |
| `ptc_run` | `name, entry="main", args={}` | 校验（缓存命中跳过）→ 子进程执行 → 结果。`entry` 指定零参 `-> None` 入口函数，`args` 注入只读全局 `ARGS` | Mutates + Serial；**`NeedsAuth: true`**（§3 D8） |

> 六个工具均为 `Frequency: Hot`（开启时即工作集）。若 deferred 预算紧张，可把 `ptc_help` / `ptc_read` 降为 `Cold`，由 `load_tool` 提升。

### 典型迭代闭环

```
ptc_help()                                              # 一次，存根长期留在上下文
ptc_write(name="inventory", code="…")                   # 只有首版用 write
  → check 失败: line 11 UnknownResultField read_file 无字段 "warnings"
               hint: 可用字段: content: string, end_line: integer, …（按名排序，带类型）；
                     完整 schema: ptc_help(topic="read_file")
ptc_edit(name="inventory", base_sha256="a1b2",
         edits=[{"find":"r[\"warnings\"]","replace":"r.get(\"warning\")"}])
  → {applied:1, diff:"@@ -9,3 +9,3 @@…", sha256:"c3d4", check:{ok:true}}
ptc_run(name="inventory", entry="probe", args={"sku":"SKU-1"})   # 先跑单例
  → {ok:true, emitted:[{"sku":"SKU-1","gap":13}], stats:{tool_calls:2}}
ptc_run(name="inventory")                                        # 再跑全量
```

---

## 6. 编辑原语

**只支持唯一命中的 find/replace**：

| 候选 | 结论 |
|---|---|
| 行区间替换 | 拒绝 —— 编辑后行号漂移，模型拿旧行号会改错地方 |
| unified diff patch | 拒绝 —— 对 LLM 容错差，上下文定位一错整段歪，失败信息难解释 |
| **唯一命中 find/replace** | 采用 —— 内容寻址、与行号无关；且与仓库已有习语一致（`search_replace_in_file` 的 `duplicateOldString`），模型已熟悉 |

规则：

- 每个 edit 的 `find` 必须**恰好命中 1 次**：0 次 → `NoMatch`（附最近似行号）；>1 次 → `AmbiguousMatch`（**列出全部命中行号**，提示补充 3–5 行上下文）。
- **整批原子**：任一 edit 失败 → 文件一字不改。
- 批内按序应用，后一个 `find` 看到前一个 edit 的结果。
- `base_sha256` 必须等于当前文件哈希，否则 `Stale`（返回当前 sha256，要求先 `ptc_read`）。
- 回执只带 **diff**（≤ 4 KiB 截断）+ 新 `sha256` + 新行数 + 自动 check —— 不重发全文。

---

## 7. 脚本执行模型

### 7.1 语言与运行

- **完整 Python 3**。脚本里可以写 `try/except`、`class`、`dataclass`、生成器、推导式、任意纯计算标准库模块。
- 执行方式：宿主 spawn `python3 -I -S -B ptc_runner.py`，runner 构造一个 `ptc` 模块对象注入 globals，`compile(source, "<ptc:name>", "exec")` 后 `exec`，再调用入口函数（默认 `main`）。
- `-I` 隔离模式（忽略 `PYTHON*` 环境变量与用户 site-packages）、`-S` 不加载 site、`-B` 不写 pyc；环境变量裁剪为最小集；`SysProcAttr{Setpgid: true}` + `Cancel = kill(-pgid, SIGKILL)` + `WaitDelay = 2s`（复用 `run_bash` 的做法）。
- 递归上限由 runner 设定（`sys.setrecursionlimit`）；内存可选限（`RLIMIT_AS`，默认不设）。

### 7.2 `ptc` 模块 API（宿主注入，模型不能自己造）

| 名字 | 签名 | 说明 |
|---|---|---|
| `<tool_name>` × N | 由 input schema 生成，**强制关键字参数**，返回结构由 output schema 声明 | 每次调用 = 一次真实工具执行（走 JSON-lines RPC） |
| `emit(value: object) -> None` | 收集最终输出，可多次调用 | 对应 PTC 的 `text()` |
| `log(msg: str) -> None` | 写 stderr 诊断，不进上下文 | 诊断用 |
| `ARGS` | 只读 dict，来自 `ptc_run.args` | 仅入口函数内可读 |
| `ToolError` | 异常类型：工具调用失败时抛出（带工具名、错误码与消息） | 有了它，脚本可以做**局部失败降级** |

### 7.3 静态护栏（`ptc_check` 与 `ptc_run` 前都跑）

护栏**只管危险能力**，不管语言构造：

| 类别 | 内容 |
|---|---|
| **禁 import** | `os, posix, nt, sys, subprocess, socket, socketserver, ssl, shutil, pathlib, io, glob, tempfile, threading, multiprocessing, concurrent, asyncio, signal, ctypes, importlib, builtins, types, inspect, gc, pickle, marshal, shelve, dbm, sqlite3, http, urllib, ftplib, smtplib, poplib, imaplib, telnetlib, xmlrpc, webbrowser, pty, tty, termios, fcntl, resource, mmap, runpy, code, codeop, py_compile, compileall` |
| **禁内建名** | `open, eval, exec, compile, __import__, input, breakpoint, getattr, setattr, delattr, globals, locals, vars` |
| **禁 dunder** | 任何形如 `__xxx__` 的名字与属性（`__class__`、`__dict__`、`__globals__`、`__builtins__`、`__subclasses__`、`__mro__`…） |
| **允许** | 除上述之外的**全部语言构造**与**全部纯计算 stdlib**（`typing/dataclasses/math/json/re/collections/itertools/functools/statistics/decimal/datetime/textwrap/enum/heapq/bisect/string/copy/operator/random/hashlib/base64/uuid`…）、`type/object/super/isinstance/dir/print` |

> 名单只有一处来源：`ptc_runner.py` 里的 `FORBIDDEN_MODULES` / `FORBIDDEN_BUILTINS`；`ptc_check` 与 `ptc_run` 复用同一份。

### 7.4 示例脚本

```python
from ptc import ARGS, ToolError, emit, read_file
from typing import TypedDict


class Hit(TypedDict):
    path: str
    lines: int


def probe() -> None:
    r = read_file(target_file=ARGS["target"], max_lines=50)
    emit({"path": ARGS["target"], "lines": r["lines"], "truncated": r["truncated"]})


def main() -> None:
    targets: list[str] = ["internal/tools/surface.go", "internal/tools/adapter.go"]
    out: list[Hit] = []
    for path in targets:
        try:
            r = read_file(target_file=path, max_lines=200)
        except ToolError:
            out.append({"path": path, "lines": -1})
            continue
        out.append({"path": path, "lines": r["total_lines"]})
    emit(out)
```

`try/except` 现在可用了 —— 这在「盲写代码」的 PTC 场景里价值最大：单个目标读失败不会让整段脚本崩掉。

---

## 8. 静态校验分层与诊断

| 层 | 内容 | 违例 kind |
|---|---|---|
| **L0 编译** | `compile(source, "<ptc:name>", "exec")` —— 真 CPython 语法检查，**不执行**（等价 `py_compile`）；`SyntaxError` 的行列直接转诊断 | `Syntax` |
| **L1 护栏** | §7.3 的禁 import / 禁内建 / 禁 dunder | `ForbiddenImport` / `ForbiddenName` / `ForbiddenDunder` |
| **L2 结构** | 每个 `FunctionDef` 的参数与返回必须有注解；必须有零参 `-> None` 的入口函数（默认 `main`）；须至少调用一次 `emit` | `MissingAnnotation` / `Structure` |
| **L3 调用点** | 工具名 ∈ manifest；参数必须全关键字、名 ∈ `properties`、`required` 齐全；字面量参数匹配 `type/enum/minimum/maximum/minLength/maxLength` | `UnknownTool` / `BadArgument` / `TypeMismatch` |
| **L4 结果字段** | `r["字段"]` 的**字面量 key** 必须 ∈ 该工具 output schema 的 `properties` | `UnknownResultField` |
| **L5 预算预检** | 脚本 ≤ `max_script_bytes`（24 KiB）、≤ 800 行；静态可见 `range(N)` 上界 > 200 → warning（不拒） | `TooLarge` / `Warning` |

诊断格式（按 line 排序，上限 `max_diagnostics = 20` 条 / `max_diag_bytes = 4096`，超出计入 `elided`）：

```json
{"kind":"UnknownResultField","line":11,"col":17,"tool":"read_file",
 "message":"read_file 的返回里没有字段 \"warnings\"",
 "hint":"可用字段: content: string, end_line: integer, lines: integer, start_line: integer, total_lines: integer, truncated: boolean, warning: string；完整 schema: ptc_help(topic=\"read_file\")"}
```

**硬性要求**：每条诊断必须同时带 `行:列` + `kind` + 一句话原因 + **可操作 hint**（合法签名 / 可选字段清单 / 最近近似名）。做不到可操作就不要发这条诊断。

### 校验缓存与失效

`cache_key = sha256(content) ‖ manifest_hash ‖ validator_version`

- `manifest_hash` = 标准化 manifest JSON 的哈希（工具名 + input schema + output schema + limits）→ **工具面一变（冷工具被 materialize、MCP 工具上线）自动失效**。
- 缓存写进 `<name>.py.state.json`。
- **`ptc_run` 永远以文件当前哈希比对**，未命中就现跑一次校验（<100 ms）。因此无论谁改了文件（哪怕模型绕道用 `search_replace_in_file` 直接改），都不可能执行未校验的代码。

---

## 9. 类型化：output schema 与类型存根

- `internal/toolspec/schemas.go` 的 `Schema` 结构新增字段 `Output map[string]interface{}`（JSON tag `output`），与现有 `Name` / `Description` / `Parameters` 并列 —— 仍落在 `schemas.json` 这一单一事实源里，现有 `Validate()` 的 1:1 双向对账自动覆盖。
- `Validate()` 增一条：`Spec.Callers & CallerProgrammatic != 0` ⇒ 必须有 `Output`，且必须可解析为 JSON Schema object。
- 首批补 `output` 的只读工具：`read_file`、`list_dir`、`print_dir_tree`、`search_by_regex`、`read_note`、`read_artifact`、`list_notes`、`semantic_search`。示例：

```json
"output": {
  "type": "object",
  "properties": {
    "content": {"type": "string"}, "lines": {"type": "integer"},
    "start_line": {"type": "integer"}, "end_line": {"type": "integer"},
    "total_lines": {"type": "integer"}, "truncated": {"type": "boolean"},
    "warning": {"type": "string"}
  }
}
```

- **存根生成**：`internal/ptc/stub.go` 从 manifest 渲染 `ptc.pyi`（`TypedDict` 返回类型 + `def read_file(target_file: str, start_line: int = 1, ...) -> ReadFileResult: ...`），通过 `ptc_help` 暴露给模型。静态校验器与存根**同源同 manifest**，不存在两套说法。

---

## 10. 执行协议（JSON-lines over stdio）

**进程**：`exec.CommandContext(ctx, python3, "-I", "-S", "-B", ptc_runner_path)`；stderr 用 2 KiB tail buffer。

**帧**（stdout 只走协议，stderr 只走诊断，互不污染）：

| 方向 | 帧 |
|---|---|
| 宿主 → VM（启动首帧） | `{"type":"init","tools":[{name,params,output}],"limits":{...},"entry":"main","args":{...}}` |
| 宿主 → VM | `{"type":"source","text":"<脚本源码>"}` |
| VM → 宿主 | `{"type":"check_failed","issues":[{kind,message,line,col,hint}]}` |
| VM → 宿主 | `{"type":"tool_call","id":7,"tool":"read_file","args":{"target_file":"x"}}` |
| 宿主 → VM | `{"type":"tool_result","id":7,"ok":true,"result":{...}}` 或 `{"id":7,"ok":false,"error":{"code":"...","message":"..."}}` |
| VM → 宿主 | `{"type":"emit","value":{...}}` |
| VM → 宿主 | `{"type":"done","stats":{"tool_calls":12,"wall_ms":830}}` |
| VM → 宿主 | `{"type":"error","error":{"kind":"...","message":"...","line":12}}` |

**`ptc_run` 最终返回值**（再经 `toolresult.Gate`）：

```json
{"ok": true, "emitted": [ {…} ],
 "stats": {"tool_calls": 12, "distinct_tools": 3, "wall_ms": 830},
 "truncated": false}
```

失败时 `{"ok": false, "error": {...}, "stats": {...}}`。**`emitted` 里只包含脚本主动 emit 的内容，内部 12 次工具结果一个字节都没进上下文。**

---

## 11. 运行时预算 · 护栏与残余风险

### 11.1 运行时预算

| 项 | 默认 | 执行方 |
|---|---|---|
| wall-clock | 60s | 宿主 watchdog + 进程组 SIGKILL |
| 工具调用次数 | 32 | 宿主侧计数 |
| emit 总字节 | 16 KiB | 宿主侧计数 |
| 单次内部结果 | 256 KiB | 宿主侧计数（超限返 `ResultTooLarge` 错误给脚本，不截断） |
| 脚本体积 / 行数 | 24 KiB / 800 行 | 静态预检 |
| 递归深度 | runner `sys.setrecursionlimit(1000)` | 子进程内 |
| 内存（可选） | 默认不设 | `RLIMIT_AS`，`memory_limit_mb > 0` 时生效 |

超限错误 kind：`LimitExceeded`。

### 11.2 「护栏 + 宿主闸门」为什么可接受

- 脚本的**对外副作用应该是工具调用**；工具调用由宿主 `Surface.Lookup → Callers 准入 → 参数校验 → Adapter.Call → WorkspaceGuard` 把关，这一层在宿主进程内，脚本改不了 —— 这是**真边界**。
- 护栏挡住的是 prompt injection 转译成代码的第一道门：注入的指令要变成动作，必须落成 `import os` / `open(...)` / `__class__` 这类显式代码，静态可查。
- 授权语义补齐：exec 之后脚本与 shell 等价，所以 `ptc_run` 声明 `NeedsAuth: true`（§3 D8），首次执行由用户确认；确认结果沿用既有的 `sessionAllowed[tool]` / `projectAuthorized` 缓存。这样 PTC 没有绕过 `run_bash` 已有的授权语义。

### 11.3 护栏不是边界 —— 已知可绕过

名单式静态检查不可能穷举：通过已允许模块的内省对象、通过 CPython 实现细节、通过 `typing` / `dataclasses` 等间接引用，都存在绕过路径。**因此本方案不承诺安全**：护栏是护栏，不是边界。真实的隔离只能靠沙箱（§11.4）。当前取舍明确写在文档里：**先要能力，隔离后补**。

### 11.4 沙箱后置的接缝

`ptc_runner.py` 由宿主 `exec.CommandContext` 拉起。未来接沙箱时改的**只有这一行 spawn**（换成容器 / `bwrap` / seccomp / 远程执行）：

- `init / source / check_failed / tool_call / tool_result / emit / done` 帧不变；
- `ptc` 模块 API（工具函数 / `emit` / `log` / `ARGS` / `ToolError`）不变；
- 脚本、六个 PTC 工具、`ptc.pyi` 存根、路径约束、编辑原语全部不变；
- 护栏保留，作为沙箱内的纵深防御；`require_auth` 可以关掉（该键在 schema v2 已从 TOML 删除，现固定为 true）。

### 11.5 残余风险

- **无隔离**：脚本以与 yagent 同 uid 的子进程运行，具备完整本机能力；被 prompt injection 说服绕过护栏的脚本能读写本机任何当前用户可及的东西（与 `run_bash` 同权，但只有一次性的确认，没有 per-call 授权判定）。
- 假设本机 Python 解释器与 `ptc_runner.py` 本身可信：这一层没有任何隔离。
- 不提供内存 / CPU 隔离：只有 wall-clock 与计数预算，不是 OS 级限制（`RLIMIT_AS` 默认不设）。
- **`/tmp` 是同 uid 共享的**：同 uid 进程之间不设防，TOCTOU 只能收窄。
- **`/tmp` 非持久**：跨会话长期复用不可靠。
- 只读工具仍然会泄露工作区内文件内容（由 `WorkspaceGuard` 把关）；出口仍过 `toolresult.Gate`。
- runner 自身的实现缺陷是攻击面之一。

---

## 12. 迭代闭环的失败模式与对策

| 失败模式 | 对策 |
|---|---|
| 模型想一口气重写完 | `ptc_write` 默认拒覆盖；描述里写死「首版用 write，之后一律 edit」 |
| 拿旧视图改错位置 | 不用行号；`find` 唯一命中 + `base_sha256` 拒绝过期编辑 |
| 诊断爆炸吃上下文 | `max_diagnostics = 20` / `max_diag_bytes = 4096`；同类聚合；`ptc_edit` 的 diff 截断 4 KiB |
| 反复改不到点上 | `state.json.fail_streak`；连续 check 失败 ≥ 5 → 诊断尾部附「先 `ptc_read` + `ptc_help` 复核签名」的**软提示**，不硬阻断 |
| 压缩后不知道脚本长啥样 | `ptc_read` 一次拿回（行号 + sha256）；脚本 ≤ 24 KiB，一次装得下 |
| `ptc_run` 中途失败 | 丢弃部分 emit，**脚本保留**；返回带行号的运行时诊断 + `stats`；脚本内可用 `try/except ToolError` 自己降级 |
| 超时 | `ptc_run` 专用 `timeout = 60s`，进程组 SIGKILL，state 里记超时 |
| 多实例并发 | `flock` on `.lock`，整条 write / edit / check / run 临界区 |
| `/tmp` 被系统清理 → 脚本蒸发 | `ScriptMissing` + 「recreate with ptc_write」hint；`ptc_help(scripts)` 反映现状 |
| 环境不允许安全使用 `/tmp/ptc` | `Available()` 判否 → 六工具不进工具面 + `Surface.Skipped()` 原因 |

**诚实的限制**：只读工具的返回可能随时间变化，因此「试跑通过」**不保证**正式跑结果一致；不做试跑副作用保证，不做超时续跑。

---

## 13. 与现有代码的集成

| 文件 | 改动 |
|---|---|
| `internal/toolspec/spec.go` | 新增 `type Caller uint8` + `CallerDirect / CallerProgrammatic / CallerAll`；`Spec.Callers Caller`；`spec.Programmatic()`；`Validate()` 增 programmatic 资格校验（`!Mutates && !Serial && !BlocksOnUser`、无 `EffectShell/Delegate/BrowserEval`、**且必须有 output schema**） |
| `internal/toolspec/schemas.go` | `Schema.Output map[string]interface{}`（tag `output`）+ `GetOutputSchema` |
| `internal/toolspec/effect.go` | 新增 `EffectPtc` |
| `internal/toolspec/deps.go` | 新增端口字段 `PTC PTCPort`（`Manifest()` / `Call(ctx, name, argsJSON string)`），`PTCatalogEntry{Name, Description, Parameters, Output}` —— 仿 `LoadTool` 的注入方式 |
| `internal/tools/surface.go` | `NewSurface` 里 `deps.PTC = s`（Surface 实现该端口：枚举取 `Defs()` + `Callers & Programmatic`，**不触发 Materialize**；`Call` 走 `Lookup → Adapter.Call`）。注入点与 `deps.LoadTool = s.executeLoadTool` 同形 |
| `internal/toolspec/profile.go` | `testDeps()` 填 PTC 探针（否则 `Available` 判否 → golden 变） |
| `internal/tools/workspace_guard.go` | `Check` 的分派 switch 增加 `EffectPtc` → `checkPtc`（直接返回 `needAuth=true` + 原因文案）；只有 `ptc_run` 声明 `NeedsAuth: true`，其余五个在 `NeedsAuth` 短路处放行。确认结果沿用 `sessionAllowed[tool]` / `projectAuthorized` |
| `internal/ptc/`（新包） | `paths.go`（root / name 校验 / Lstat 逐级加固 / `O_NOFOLLOW` / flock）、`manifest.go` + hash、`stub.go`（`ptc.pyi` 渲染）、`check.go`、`run.go`（JSON-lines 驱动）、`cache.go`、`edit.go`（原子 find/replace + diff）、`diag.go`（诊断类型与预算） |
| `internal/tools/ptc_operations.go` + `internal/tools/specs_ptc.go`（新） | 六个工具的 `ToolFunc` 与 `Spec` 声明；`Available = ptcAvailableWith(deps)`（python3 存在 **且** `/tmp/ptc` 通过安全校验） |
| `dist/bin/ptc_runner.py`（新，go:embed） | runner + 护栏：注入 `ptc` 模块、`compile`/`exec`、JSON-lines RPC、护栏名单、诊断；两种模式 `--check` / `--run`；经 `internal/embedbin` 分发（`.py` 权限 0700） |
| `internal/toolspec/schemas.json` | 六个 PTC 工具条目 + 首批只读工具补 `output` |
| `internal/toolspec/profiles.go` | `ProfileDirector` / `ProfileCoding` 的 Grant 放 `EffectPtc` |
| `internal/agents/testdata/tool_surfaces.golden` | 重生成（新增工具必打破快照） |
| `internal/config` | 新增 `[tools.ptc]` 段（见 §14） |

**不需要改动**：`internal/llm`（两端只认 `Type == "function"`）、`internal/agents/toolbatch`、`internal/agents/executor.go` 与 `internal/agents/director`（`ptc_run` 就是普通工具，两条循环照旧走 `toolbatch` / `toolresult.Gate`）。

**与既有机制的约束关系**：

- `schemas.json ↔ Spec` 必须 1:1 双向对账（`toolspec.Validate()`）→ 六个工具必须同时登记在 `schemas.json` 与 `specs_ptc.go`。
- 六个 `ptc_*` 工具的 `PathParams` 必须为空（有断言测试）—— 它们不接受路径，路径由 `internal/ptc/paths.go` 拼。
- `toolbatch` 的分段并发对「写类元素」是串行段；`ptc_write / ptc_edit / ptc_run` 声明 `Mutates + Serial` → 自动进串行段。

---

## 14. 配置项

```toml
[tools.ptc]
enable = false     # 默认关闭；回滚 = 关开关（旧键是 enabled）
python = "python3"
```

**schema v2 之后 `[tools.ptc]` 只剩这两个键**。下面这些旧键已从 TOML 删除，值固定取 `internal/config/ptc.go`
的代码默认（与 `internal/ptc/check.go` 的 `DefaultLimits()` 逐项对齐）：
`require_auth = true`（`ptc_run` 首次执行需用户确认，会话内记住）、`timeout = 60s`（`ptc_run` 专用）、
`max_script_bytes = 24576`、`max_lines = 800`、`max_tool_calls = 32`、`max_emit_bytes = 16384`、
`max_result_bytes = 262144`（单次内部工具结果硬上限，超限返错不截断）、`max_diagnostics = 20`、
`max_diag_bytes = 4096`、`max_check_failures = 5`（连续失败触发「先复核接口」软提示）、
`memory_limit_mb = 0`（0 = 不设，>0 时用 `RLIMIT_AS`）。

**没有 `root` 键**（根目录写死 `/tmp/ptc`，避免变成绕过约束的配置口）；**没有 `script_ttl`**（/tmp 自清）。

---

## 15. 分阶段实施

- **Phase 0**：toolspec 扩展（`Callers` / `Output` / `EffectPtc` / `Deps.PTC` 端口）+ 首批 output schema + golden 重生成。无行为变化。
- **Phase 1（MVP）**：`ptc_runner.py`（注入 + 护栏 + L0–L5 校验 + JSON-lines RPC + exec）、六个工具、`ptc_help` 存根、校验缓存、原子编辑、`entry` / `args` 局部试跑、首次授权确认、`[tools.ptc]`。默认关闭。
- **Phase 2**：`parallel_map(fn, items)`（子进程内线程 + 主机侧 `NormalizeMaxParallelReadOnlyTools` 限流）；`.hist/` 快照 + `ptc_revert`；更多工具补 output schema；嵌套 span 观测（新事件 `ptc_tool_call`，不污染现有 `tool_call_start/result` 事件流）。
- **Phase 3（I-PTC）**：`last_result` 落盘供下一轮脚本读取；部分执行 / 断点；跨轮变量复用。
- **Phase 4（沙箱）**：把 spawn 换成沙箱化执行（§11.4），护栏降级为纵深防御，`require_auth` 可关（该键现已不在 TOML schema 内）。

---

## 16. 测试策略

- **Go 单测**：`Callers` / `Output` 资格校验（Mutates 却声明 programmatic 必须报错、缺 output 必须报错）；`Deps.PTC` 注入后 manifest 只含 `StateReady` 且不触发 `Materialize`；`name` 正则与符号链接拒写；`flock` 竞争；`ptc_edit` 原子性（一批里第 3 条失败 → 文件字节不变）；`base_sha256` 过期拒绝；缓存失效（manifest 变 → 重校验）；`toolresult.Gate` 只作用于最终 emit；golden。
- **`/tmp` 专项**：预置符号链接攻击（`<name>.py` 是符号链接 → write/edit/run 全拒）；`/tmp/ptc` 被换成符号链接或普通文件 → `Available()` 判否；目录 `0777` 或他人 owner → 拒；硬链接（`Nlink > 1`）→ 拒；文件被外部删除后 `ptc_run` → `ScriptMissing` + hint；`name` 注入用例全拒（`../evil`、`a/b`、`..`、`ptc`、41 字符）；macOS realpath（`/tmp → /private/tmp`）下前缀比较正确；删掉 `*.state.json` 后自动重新校验。
- **Python 单测（ptc_runner.py）**：L0–L5 每层正/反用例；完整 Python 特性回归（`try/except`、`class`、`dataclass`、生成器、推导式在脚本里可用）；`try/except ToolError` 降级路径。
- **护栏拦截用例**：`import os`、`import subprocess`、`import socket`、`open("/etc/passwd")`、`__import__("os")`、`getattr(...)`、`x.__class__`、`eval(...)`、`import importlib` —— 全部断言 check 失败。
- **schema 断言**：六个工具的 properties 不含 `path / file / file_path / dir / cwd / root`；六个工具的 `PathParams` 为空。
- **授权**：`ptc_run` 首次触发确认，同一会话第二次不弹；旧配置键 `require_auth = false` 时不弹（该键已不在 TOML schema 内，现固定为 true）。
- **端到端**：mock LLM 依次 `ptc_write → ptc_check(失败) → ptc_edit → ptc_run(entry=…) → ptc_run`，断言两条循环（executor / director）都跑通、内部工具调用次数 > 1 而上下文里只有 1 条 `RoleTool` 消息。
- **回归**：`go test ./...`；`YAGENT_CONCURRENCY=0` 下仍正确串行。
