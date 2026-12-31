# 🎻 Yagent — 自进化的多智能体 AI 编程引擎

> **不是 Copilot，而是一支能理解、导航、演进你代码库的自主智能体团队。**

<p align="left">
  <img src="docs/tui-screenshot.png" alt="Yagent TUI — Director workspace with the THOUGHT / PLAN journal and the token dashboard" width="860">
  <br>
  <img src="docs/otel-acp-screenshot.png" alt="Yagent traces in otel-desktop-viewer — invoke_agent director span tree with gen_ai.* attributes" width="860">
</p>

---

## 💡 为什么是 Yagent？

现有 AI 编程工具共享一个根本缺陷：**它们把代码当作文本，而非结构**；同时它们把上下文当作无限资源，而上下文恰恰是最稀缺的东西。

| 传统工具 | Yagent |
|----------|-----------|
| 基于文本模式匹配 | 🧠 基于 AST + 调用图 + 混合检索的**结构化代码理解** |
| 单智能体，单打独斗 | 🤖 **中枢-辐条多智能体**：Director 统一指挥，五位专家执行——真需要第六个时，由 plasma 现场编译 |
| 能力固定，无法进化 | 🧬 **plasma**——真正的 Agent 编译器：运行时设计、验证、评分并注册新 Agent，系统自我演进 |
| 只能搜关键词 | 🔍 自然语言语义搜索——「找到认证逻辑的实现」 |
| 每一步都发送全量工具 schema | 🗂️ **Deferred Tool Schema**：冷工具只给「名字 + 一句话简介」，模型真要用时再去取 schema |
| 长会话静默劣化、结论反复重推 | 🗜️ **三档上下文压缩** + 跨 Agent 便签板，让结论**可寻址**而不是每次重新推导 |
| 一个模型硬扛所有任务 | 🎯 **基准打分的自动路由**：按子任务难度分派 fast / balanced / high |
| 「我改好了，应该能跑」 | ✅ 强制委派、编码前设计闸门、git 快照、活动感知超时、基于 rollout 日志的 `/resume` |

---

## 🤖 智能体团队

| Agent | 定位 | 权限 | 默认 Max Steps |
|-------|------|------|----------------|
| 🎼 **Director** | 指挥家——唯一与你对话的 Agent：分析、分解、委派、评审 | 只读 + 委派 · 26 个工具 | 100 |
| 🔬 **Repo-Agent** | 代码考古学家 / 审计员：AST、语义搜索、调用图、影响分析 | 只读，可委派 DevOps · 27 个工具 | 50 |
| ✏️ **Coding-Agent** | 主程工程师：编辑、Shell、设计与反思工具、自我修正 | 完整读写 + Shell · 38 个工具 | 150 |
| 🌐 **Browser-Agent** | 驱动真实 Chrome 做文档调研、issue 排查、线上页面验证 | 14 个浏览器工具 + 独立工作区（无 Shell、无文件写）· 共 28 个工具 | 200 |
| 🔧 **DevOps-Agent** | 运维工程师：Shell 执行、环境诊断、进程管理 | 只读 + Shell · 21 个工具 | 50 |
| 💬 **Chat-Agent** | 技术顾问：通用问答与技术解释，完全不接触文件系统 | 不接触文件系统 · 18 个工具 | 50 |
| 🎛️ **Custom Agent** | plasma 的运行时产物——先编译、评分，再注册为 `delegate_<name>` | 编译器授予的能力子集；写 / Shell 升级需用户授权 | 15 |

权限不是提示词里的口头约定，而是**派生出来的**：每个 Agent 声明一份**能力画像**（允许的效果位掩码），工具面由中央注册表自动算出。新加工具，它自动出现在所有被授予该能力的 Agent 上；漏了实现，启动校验会直接报错，而不是让工具「静默消失」。六份画像声明在 `internal/toolspec/profiles.go`，并由快照 `internal/agents/testdata/tool_surfaces.golden` 钉住——任何工具面的漂移都是一条会红的测试，而不是一个惊喜。

---

## 🏗️ 核心架构

```
        TUI (Bubble Tea v2)  ·  HTTP + WebSocket  ·  --prompt
                              │
                   ┌──────────┴──────────┐
                   │    🎼 Director      │  Planner · Thought & Plan 日志
                   │  （统一指挥）        │  · 熔断器 · 结果评审
                   └──────────┬──────────┘
     ┌────────┬────────┬──────┴──────┬─────────┬─────────┐
   🔬 Repo  ✏️ Coding  💬 Chat    🔧 DevOps  🌐 Browser  ⚗️ plasma
   只读 +    读写 +     无文件     只读 +      真实        编译 →
   调用图    Shell      访问       Shell       Chrome      delegate_<name>
     └────────┴────────┴──────┬──────┴─────────┴─────────┘
                              │
        每次委派的结果 ────────┤  📝 变成一张便签（结构化 handoff + 派生索引）
                              │  🪨 或直接落盘为 artifact
                   ┌──────────┴──────────┐
                   │     引擎层           │  🧩 工具注册表——57 个工具（51 + 6 个 ptc_*），
                   │                     │    能力画像、deferred schema（load_tool）
                   │                     │  🎯 模型路由——fast/balanced/high，
                   │                     │    由 749 模型的基准目录打分选出
                   │                     │  🗜️ 三档压缩 ← 🧠 Thinklink 日志
                   │                     │  📼 Rollout JSONL → /resume
                   └──────────┬──────────┘
                              │  MCP stdio（9 个工具：6 个 curated 桥 + 通用发现）
              🦀 codeseek — Tree-sitter AST · Petgraph 调用图
                 · LanceDB 稠密向量 · Tantivy BM25 · RRF · 交叉编码精排
```

> [完整架构文档 →](docs/ARCHITECTURE.md) · [architecture.svg](docs/architecture.svg)

---

## ⚡ 八大核心差异

### 🧠 1. Rust 驱动的深度代码智能

Repo-Agent 背后是 **codeseek**——一个 Rust 引擎（git submodule，随 Go 二进制内嵌分发，经 MCP stdio 调用）。它像资深工程师那样理解代码，而不是做正则匹配。

- **25 种 Tree-sitter 语言 ID**；其中函数/类抽取**与调用图边**经过实测验证的有 7 种：Rust · Python · JS · TS · Go · C/C++ · Java
- **调用图分析**（Petgraph）：谁调用了它、改这里会波及什么、深度受限的图遍历、不看全文也能拿到代码骨架
- **六个 curated 桥接工具**（`semantic_search`、`query_code_skeleton`、`query_code_snippet`、`find_function_caller`、`find_function_callee`、`query_call_graph`）外加**通用 `tools/list` 发现**：`codeseek_init` / `status` / `list` 现在可达，`[[mcp.servers]]` 里加的任意 server 也会以 `mcp__<server>__<tool>` 出现
- **自动索引**：文件监听 2 秒防抖，你边改它边同步
- **优雅降级**：没有 embedding 服务、没有 reranker、或索引还在构建——引擎退化为基于图的名字搜索，Agent 退化为文件工具，**绝不会硬失败**

#### 🎯 三阶段级联检索 Pipeline

```
用户查询
    ├─→ Stage 1 · 混合检索（双通道高召回）
    │     ├── 🧠 稠密通道：LanceDB ANN（默认 Qwen3-Embedding-4B，2560 维，可换模型）
    │     ├── 🔤 稀疏通道：Tantivy BM25 + 自定义 CodeTokenizer（识别 snake_case / CamelCase）
    │     └── 🔗 RRF 融合：Reciprocal Rank Fusion 合并双通道排名
    ├─→ Stage 2 · 代码图扩展（结构上下文注入）
    │     └── PetCodeGraph 从种子符号 BFS 展开调用者/被调者，把孤立代码块放回它的架构位置
    └─→ Stage 3 · Cross-Encoder 精排
          └── 可选 Qwen3-Reranker 对每个 (query, code) 对做全交互打分
```

| 维度 | 纯向量搜索 | Yagent 混合检索 + 图扩展 |
|------|-----------|--------------------------|
| 查全率 | ❌ 语义相近但用词不同 → 漏 | ✅ BM25 + 稠密双通道互补 |
| 精确度 | ❌ 短文本 / 噪音常排到前面 | ✅ RRF + 短代码惩罚 + 交叉编码精排 |
| 上下文 | ❌ 返回孤立代码块，看不到调用关系 | ✅ 自动展开调用链，还原架构位置 |
| 代码感知 | ❌ 通用 tokenizer 不懂代码命名 | ✅ CodeTokenizer 专为代码设计 |
| 鲁棒性 | ❌ 单点故障 | ✅ 三条独立降级路径 |

### 🗂️ 2. Deferred Tool Schema：真正的 Token 经济学

把 57 个工具的完整声明发给模型，**每一步**都要付几千 token 的样板开销，而一个任务真正用到的可能只有十来个。Yagent 给每个工具定了 **Hot / Warm / Cold** 三档：

- **Hot**：每步都带完整 JSON Schema（流程控制工具，以及该 Agent 几乎每步都要用的工具）
- **Cold**：只出现在 system prompt 的 *Deferred tools* 目录里——`名字：一句话简介`
- 模型想用某个冷工具，就调 `load_tool`（一次最多批量取回 8 个）拿到真实参数 schema，然后再调用。若它跳过这一步直接调，系统**不判它幻觉**，而是把完整 schema 回吐一次作为教学兜底
- 每步的**声明预算**（默认 2500 token，`[tools.deferred.budget_tokens]`）会把体积过大的工具自动降级为 Cold。档位从不来自名字清单：每个工具自带 `Frequency` 标签，画像还可以在 `internal/toolspec/profiles.go` 里按需提档（`Promote`）——调档改的是标签，不是配置
- `/resume` 会恢复上一轮已取回的 schema，续跑不用重新付一次往返
- 一个开关（`disable = true`）即可整体退回「全部声明每步都发」的旧行为，留作排障与 A/B 对照

### 🗜️ 3. 三档上下文压缩，且省了多少一眼可见

每一步都会对照预算做检查，阈值来自**内嵌的 749 模型目录**（`context × 0.75`；目录未命中才回落到你配置的值）。

> **目录自动更新** —— 默认使用内嵌的模型目录；若本地存在 `~/.yagent/models.json` 则优先使用它。启动时若本地文件缺失或 mtime 超过 7 天，会在后台从 `https://models.dev/models.json?type=all` 下载、校验后原子写入 `~/.yagent/models.json` 并热重载目录索引；下载失败则保留现有目录不动。

1. **第一档 Rule**：按价值优先级截断工具结果（`deepthinking` / `design` 这类认知结果受保护），最近的结果保持完整。
2. **第二档 Emergency**：把 Thought & Plan 块抽进 thinklink 日志，最近 3 条保留原文，其余交给 LLM 摘要，记忆整体重写为 `[system, one user]`。
3. **第三档 Ultimate**：仍超预算时，用思维日志**重建**工作上下文，保留最近的规划块，最后硬截断到预算。

三档都会发事件并写 rollout 记录，TUI 里能直接看到每一档省下了多少：分档节省 token 与百分比、上下文变化趋势曲线、以及「哪些工具被截得最狠」排行榜。侧栏、底部面板、折叠行**共用同一个渲染器和同一套记账口径**，因此同一个标签绝不会显示出两个数字。

### 📝 4. Blackboard 便签交接：结论可以被指认，而不是重推

子 Agent 一交付，结果就落成一张**便签**，带结构化 handoff——`conclusion`、可验证的 `facts[]`（每条都带 `where`：file:line、符号、URL）、`open_questions`、`status`；超长交付物则**落盘为 artifact**，上下文里只留摘要 + ID。

便签索引会注入 Director 的**每一轮**上下文和**每一次委派**的任务前缀，`context_refs` 让 Director 可以直接说「接着 Repo 已经查明的结论干」：

```
delegate_coding(task = "实现这个修复",
                context_refs = ["agent:repo", "artifact:20261014-093012-a1b2c3d4"])
```

索引是**派生态：每轮从磁盘重扫，绝不写进会话记忆**——这正是它能扛住上下文压缩的原因（压缩动的是会话历史里的 tool 消息，旧写法里的 `note:` / `artifact:` 引用就是这么蒸发的）。读回工具四个：`read_note`（handoff 块 + 分页正文）、`read_artifact`（分页全文）、`search_artifact`（在全部便签与 artifact 正文里按字面量搜）、`list_notes`（整块板的目录）。便签板是 **session 级**的，所以 `/resume` 回来接的是同一批结论，而不是把仓库重新探索一遍。与之刻意分开的是 `read_blueprint`——唯一的**仓库级**持久知识，跨 session 存活。

### 🎯 5. 基于公开基准的模型自动路由

你把几个 provider 交给它，它替你排好座次。内嵌模型目录带基准成绩，路由对每个候选打分（`ai_score` 取**候选集合的基准交集**求和，DeepSWE / SWE-Bench Pro / GPQA Diamond 权重 1.5×），再从你自己的模型池里选出三档——最高分、中位数、最低分。若可打分的候选不足三个、或基准交集为空，路由**带着原因自动停用**，而不是瞎猜。

随后由 fast 模型给每个子任务判难度：跑命令看日志 → fast；常规编码、检索、分析 → balanced；架构设计、产出方案、疑难调试 → high。可以按角色设基线（`[routing.baselines] coding = "high"`），分类失败回落到基线而不阻塞任务，TUI 里 `alt+r` / `:route` 实时切换并显示选中的模型与分数。

Provider 选择是**三级覆盖：工具 → Agent → 全局**，所以可以让 `micro_agent` 跑本地模型、Director 跑前沿模型。两种协议都是第一公民：`api_format = "openai"` 与 `"anthropic"`（原生 Messages、Extended Thinking 预算映射、流式 `tool_use` 重组），之上还有**带权重的故障转移**和**熔断器**。

### ⚗️ 6. plasma：让系统自我进化的 Agent 编译器

当任务超出内置团队的能力，Director 不会临时编一段提示词——它会请出 **plasma**，把「生成一个 Agent」当成一次编译：

- **Python 提议，Go 裁决。** 生成的*策略*全在 `plasma/`（纯标准库 zipapp，打包为 `dist/bin/plasma.pyz`）：多轮精炼、few-shot 检索、工具预选、夹具出题、行为评审、进化、提案。*机制*全在 `internal/plasma`（编译器、注册表、夹具、存储），并且**所有 LLM 调用都在 Go**——Python 写一个请求文件并以退出码 **4** 表示「要一次采样」，Go 侧带 stream handler 调用 LLM（流式直投 TUI），再以 `--resume` 重新拉起 Python。
- **六阶段编译**——Parse → Resolve → Typecheck → Consistency → Verify → Emit。每一次拒绝都是一个稳定的诊断码（`PLS-0xx` … `PLS-7xx`）加 JSON pointer，而且每个码都有一条必须触发它的负样本夹具。工具名幻觉会返回 did-you-mean；越出调色板的能力请求在编译期就失败，而不是留到运行时炸。
- **两层夹具、三档评分**——结构夹具（5a，不调 LLM）与行为夹具（5b，真 LLM）把候选评为 `provisional` / `verified` / 拒绝。只有 `verified` 及以上才允许被自动委派，在线产出止于 `provisional`。
- **注册为 `delegate_<name>`**（snake_case），本任务内后续可直接调用，并写进 Director 的 system prompt。它的调色板同样由注册表派生，**生成的 Agent 无法自己发明权限**。
- **`yagent plasma`** 把整条流水线搬到命令行：`compile`、`test`、`sample`、`manifest`、`list`、`promote`、`propose`，以及 `evolve`——基于遥测 → 适应度 → 候选的离线进化，默认关闭。
- **Go 侧没有备用生成器**：Python 侧缺失时，`delegate_meta` 会带着原因从工具面消失，而不是悄悄退化成第二份同形实现。

> *例如：为全仓库安全审计编译出 `delegate_security_auditor`，为性能瓶颈定位编译出 `delegate_performance_profiler`——而且在你看到它之前，它已经被证明过了。*

详见 [docs/plasma-architecture.md](docs/plasma-architecture.md)。

### 🌐 7. Browser-Agent：驱动真实 Chrome

已重建在外部 `browser-control` CLI 之上，操作的是一个真实的 Chrome 实例——14 个工具（`open` / `inspect` / `snapshot` / `click` / `fill` / `type` / `select` / `tabs` / `wait` / `screenshot` / `eval` 等），读的是渲染后的 DOM，而不只是抓回来的 HTML。

- **`mode = "attach"`**：通过 CDP 连上你自己正在用的浏览器，复用已登录的会话
- **按委派隔离的工作区**——截图、trace 与上游状态都落在 `~/.yagent/data/browser/<delegation>/`，**绝不会在你的仓库里长目录**
- **URL 策略**（`allowed_domains` / `denied_domains`）、弹窗策略，以及单次输出上限，防止一个大页面淹没上下文
- **敏感 JS 需要授权**——访问 cookie / 存储 / 网络请求、提交表单都要批准；截图路径由工具层收敛到会话工作区
- **诚实的能力降级**：缺 binary 或缺 Chrome 时，`delegate_browser` 自身的描述会变成「不可用 + 原因 + 修复方式」，模型自然不会再尝试

### 🐍 8. Programmatic Tool Calling（PTC）

传统 Function Calling 是一个「LLM 在环」的循环：每一个中间结果都要进上下文、被重新 tokenize 再推理一遍。PTC 把它反过来——模型**只写一段** Python 脚本，运行时确定性地执行，只有最后精简过的结构化结果回到模型：

- **六个工具，默认关闭**（`[tools.ptc] enabled = false`）：`ptc_help`（API 存根）、`ptc_write` / `ptc_read` / `ptc_edit`（带内容哈希校验的原子编辑）、`ptc_check`（静态校验）、`ptc_run`（执行——默认需要用户授权）。
- **脚本不会落进你的仓库**：`/tmp/ptc/u<uid>/<projectID>/<name>.py`，每一级都归你所有、0700、不能是符号链接。自动生成的 `ptc.pyi` 存根给模型提供每个可调工具的带类型签名。
- **执行前先过 L0–L5 静态闸门**——编译（真 CPython `compile()`，不执行）→ 护栏（禁 import / 禁内建 / 禁 dunder）→ 结构（必须有类型注解、零参入口函数、至少一次 `emit`）→ 调用点（工具名在 manifest 内、参数全关键字且匹配 schema）→ 结果字段（`r["字段"]` 必须存在于该工具 output schema）→ 预算预检。
- **预算**：单个脚本 24 KB / 800 行，单次 `ptc_run` 最多 32 次工具回调、16 KB emit 输出。
- **可调用资格看契约、不看名字**：工具须声明 programmatic caller 位、非写、非串行、不阻塞用户、有 output schema，且效果里没有 shell / delegate / browser_eval——所以脚本无法绕过调度器去批量起 shell 或偷偷委派 Agent。

详见 [docs/ptc-design.md](docs/ptc-design.md)。

---

## 🧠 认知工具与工程纪律

- **`design`——编码前的设计闸门。** Coding-Agent 的提示词对复杂任务**强制**先出设计：目标与范围、受影响文件、分步计划、风险、验收标准；实现中途范围变了，就重新跑一遍。
- **`deepthinking`**（被动型，常规手段失败后再用）· **`micro_agent`**（隔离子 LLM 推理，独立 provider 槽位）· **`thinking`**（轻量自我反思）——每个都能单独指定 provider。
- **结构化 Thought & Plan 块**——`goal / step / reason / plan`，机器校验；解析结果进入滚动日志，驱动第三档压缩、喂给 TUI 时间线，并在上下文重置后存活。
- **只读工具并行执行**——连续的只读调用（读文件、搜索、调用图查询、读便签、只读委派）自动分批并发（默认 4，上限 8）。并发判定来自工具的**效果**而非名字表，任何扩大并发面的改动都由契约测试把关。
- **git 快照**——每个编码子任务可快照、可回滚。
- **强制委派**——Director 不能写文件，仓库探索必须走 Repo-Agent；不委派就作答会被提醒，最多三次。

## 🛡️ 安全护栏、容错与可恢复

| 关注点 | Yagent 的做法 |
|--------|----------------|
| **爆炸半径** | `WorkspaceGuard`：写类工具与 `run_bash` 的路径必须落在工作区内，指向外部必须授权（按 session / 项目持久化）。`run_bash` **没有命令黑名单**——它把模型自报的 `is_dangerous` 与「任何指向工作区外的绝对路径 token 都要先问」这两条叠在一起用。 |
| **人在回路** | `ask_user_for_help` 支持 confirm / select / input 三种交互；阻塞式授权走**关键旁路队列**，永不丢弃，按 `request_id` 配对。 |
| **自治程度可调** | `-y / --yolo` 自动批准工作区内操作；`-Y / --full-yolo` 连 `ask_user_for_help` 一起移除，适合完全无人值守。 |
| **运行中转向** | 任务运行期间在 TUI 输入框提交的话不会被吞掉——它进入挂在任务 ctx 上的 **steering 邮箱**，在下一个 step 边界（以及流式生成中途）被注入成一条 user 消息，单条上限 8000 rune。HTTP 侧是 `POST /api/steer_task`。既不取消也不重开。 |
| **暂停 / 继续** | TUI 的 `:pause` / `:continue`，或 `POST /api/pause_task` / `POST /api/continue_task`。暂停是 step 边界上的闸门而不是取消 ctx，所以继续时在原地接着跑。 |
| **LLM 抖动** | 每步指数退避重试（≤30s）→ 带权重的 provider 故障转移 → 熔断器 + 复位超时。 |
| **任务卡死** | 用**活动感知超时**替代固定 deadline：每个在跑的工具发心跳，区分「闲着」和「很慢」（空闲超时由 `[llm] timeout` 推导 `max(10m, timeout + 5m)`，另有 `delegate_total_timeout`），取消信号会传播进子 Agent。 |
| **会话丢失** | **同步写入的 rollout JSONL 是事实来源**：`/resume` 重建会话记忆（并修复工具调用配对）、thinklink 条目、各 Agent token 统计、压缩历史、模型与上下文窗口，并重新接管便签板。被打断的任务会弹窗列出未完成的 plan 项与悬空的工具调用，并询问是否续跑。当重放不可信（某次委派的 rollout 缺失或损坏）时，兜底是一张显式的 **degraded handoff**——`status = degraded` 并带上判据，绝不静默报错。 |
| **体积炸弹** | 读取上限 500 MB、单次 `read_file` 1500 行 / 50 KB、`list_dir` 单次 200 条、shell 输出 10 MB、工具结果预算、超大交付物落盘卸载。 |

---

## 🖥️ 终端 UI

基于 Bubble Tea **v2**，全套统一的面板语言（圆角手绘边框、边框内嵌模式标签、键帽式提示），并带响应式布局引擎，窄终端也能用。

<p align="center">
  <img src="docs/tui-screenshot.png" alt="Yagent TUI 主界面 —— Director 工作区、PLAN 计划日志与 Token 仪表盘" width="860">
  <br>
  <sub><b>主界面</b> —— 左侧是 Director 的 THOUGHT / GOAL / STEP / REASON / PLAN 日志，右侧是 AGENT · Activity · LATENCY · COMPRESS 面板</sub>
</p>

- **最多 10 个并行 session 标签页**（`ctrl+t`、`alt+1..9`、`alt+w`），每个 tab 独立快照自己的会话、任务、时间线、token 计数与压缩统计，各自绑定一个 session ID
- **真正的 vim 模态编辑**——`Esc`→NORMAL、`i`→INSERT、数字前缀（`10j`）、`/` 视口内搜索配合 `n`/`N`，以及完整的 `:` 命令行（`:q :q! :h :mode :language :route :model :timeout :clear :nohl :hist :resume :setup :skills :mcp :pause :continue :profile`）
- **`/技能名`** 自动补全（来自 `SKILL.md` 注册表），**`@`** 直接调用内嵌 fzf 选文件
- **Token 面板，单一渲染器**：Σ 总量、按 Agent 明细、`⊕` prompt 缓存命中率（OpenAI 与 Anthropic 口径已归一化）、`⛁` 上下文占窗口比例的绿/黄/红渐变计量，外加 `⧉` 压缩区块显示每一档的节省量（`alt+d` 折叠侧栏仪表盘后，token 面板最小化成一行）
- **`alt+m` 模型选择器**——运行时改绑全局默认、六个内建 Agent 中任意一个（外加 meta / plasma 那条路径）、`deepthinking` / `design`，、LLM 超时，或 `[compression]` 两个阈值（保存后下次启动生效）；按 `space` 额外持久化选择
- **`ctrl+g` thinklink 全屏**并按 Agent 过滤（`f`）、`ctrl+l` 时间线全屏，以及按项目和日期分组的 resume/历史浏览器
- **`ctrl+z`** 挂起回 shell；`:language` 一键在中英之间切换整个界面

<p align="center">
  <img src="docs/tui-timeline-screenshot.png" alt="Yagent TUI —— 全屏 Timeline 时间线视图" width="860">
  <br>
  <sub><b><code>ctrl+l</code> 时间线</b> —— 每一次 <code>llm_call</code>、工具调用与委派都记在同一本可滚动的账上（本次 1306 条）</sub>
</p>

---

## 🔭 可观测性

每一次运行都会产出 **OpenTelemetry GenAI 语义约定**形状的 span 与 metric —— `invoke_agent director` span 带着 `gen_ai.usage.*` token 计数与 `gen_ai.output.messages`，每次工具调用对应一个 `execute_tool` span。遥测默认写入本地 JSONL；再加两个环境变量就能上报任意 OTLP/HTTP collector（`YAGENT_TELEMETRY=otlp`、`OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318`）——Jaeger、Tempo，或下图这样的 otel-desktop-viewer 都行。（[设计文档](docs/agent-observability-design.md) · [远程上报](docs/otel-remote-export-design.md)）

<p align="center">
  <img src="docs/otel-acp-screenshot.png" alt="在 otel-desktop-viewer 中查看 yagent 的 trace —— invoke_agent director span 树与 gen_ai.* 属性" width="860">
  <br>
  <sub><b>OTel trace</b> —— otel-desktop-viewer 里的 <code>yagent</code>：7 条 trace / 14 个 metric，<code>invoke_agent director</code> span 树（336 spans）及其 <code>gen_ai.*</code> 属性</sub>
</p>

---

## 🔌 ACP —— 在 Zed 中使用 Yagent

`yagent acp` 通过 stdio 讲 **Agent Client Protocol**（协议 v1），Zed 或其它任何 ACP 客户端都能把它作为 External Agent 拉起：Director 的流式回答、工具卡片与权限弹窗，全部原生呈现在编辑器的 Agent Panel 里。（[Zed 配置指南](docs/zed-acp.md)）

<p align="center">
  <img src="docs/zed-acp-screenshot.png" alt="在 Zed 的 Agent Panel 中把 yagent 当作 ACP External Agent 使用" width="860">
  <br>
  <sub><b>Zed 中的 ACP</b> —— <code>yagent</code> external agent 在 Zed 的 Agent Panel 中回应线程：Director 的 Goal / Step / Reason 答案直接流进编辑器</sub>
</p>

---

## 🚀 快速开始

### 下载预编译包（推荐）

从 [GitHub Releases 页面](https://github.com/iohub/yagent/releases) 下载对应平台的 all-in-one 二进制。包内已内嵌 **codeseek 代码智能引擎**（Rust）、**fzf**（模糊搜索）与 **ripgrep**（正则搜索）——解压后直接运行 `./yagent`，零依赖、零配置。

### 前置要求（从源码编译）

- **Go 1.25+**
- `ripgrep` 在 `PATH` 上（`search_by_regex` 使用；发布包已内嵌）
- 只有需要重新构建 codeseek 时才需要 Rust + Cargo

### 编译

```bash
git clone --recurse-submodules https://github.com/iohub/yagent.git
cd yagent
./build.sh              # Rust(codeseek) + Go → dist/bin/codeseek 与 ./yagent
go build -o yagent .    # 只构建 Go 侧，复用已编译好的 dist/bin
```

### 配置

不用手写 TOML：**`./yagent setup`** 会打开向导，帮你加 provider、用一次真实请求测通端点，并问完
首启五问（回答语言、自治程度 off / workspace / full、路由、浏览器、单次调用超时）。它写 `config.toml`
时保留注释，而且在确认页按下确认之前什么都不会落盘。同一个向导在 TUI 里就是 **`/setup`**，
在新机器上还会自动打开（模板刚生成、`api_key` 仍是占位符，或配置根本读不起来）。

首次运行会用内嵌模板生成 `~/.yagent/config/config.toml`（mode `0600`，因为它可能存明文 key；也可以用
`-c` 指定你自己的路径，该路径按原样使用、绝不会被自动创建）：用 `-P <name>`（或环境变量
`$YAGENT_PROFILE`）可以改读 `~/.yagent/config/<name>.toml`，于是几份完整配置可以并存
（`yagent profile list|create|delete|path|use`）。

```toml
[llm]
use_provider = "siliconflow"

[llm.providers.siliconflow]
model           = "deepseek-ai/DeepSeek-V3.2"
api_base_url    = "https://api.siliconflow.cn/v1"
api_key         = "your-api-key"
# api_key_env   = "SILICONFLOW_API_KEY"   # 也可以从环境变量取 key
temperature     = 0.0
max_tokens      = 23000
# api_format     = "anthropic"   # 原生 Messages + Extended Thinking
# reasoning_effort = "high"      # openai 透传 · anthropic 映射为 thinking budget
# fallback_providers = ["mimo", { provider = "local", weight = 2 }]

[llm.agents]                     # agent 名 → provider 名
coding = "local"                 # director / coding / repo / chat / devops / browser / meta
[llm.tools]                      # 工具名 → provider 名（优先级高于所有 Agent 级设置）
micro_agent = "local"

[llm.routing]
mode = "auto"                    # 基准打分的 fast/balanced/high 自动路由
[llm.routing.baselines]
coding  = "high"
repo    = "balanced"

[llm.codeseek]                   # Rust 代码智能（MCP）
binary_path = ""                 # 留空 → 自动从二进制内嵌资源解出

[browser]                        # Browser-Agent（需要 browser-control + Chrome）
enable = true
mode   = "headless"              # headless | headful | attach
```

### 运行

```bash
./yagent                        # TUI（默认）
./yagent setup                  # 配置 provider + 首启五问，然后退出
./yagent tui --taskfile TASK.md
./yagent -p "解释一下构建系统"     # 非交互单轮
./yagent http --port 0          # HTTP + WebSocket，端口从 9800 起自动探测
./yagent acp                    # ACP agent（stdio），给 Zed 等 IDE 当 External Agent
./yagent plasma <compile|test|sample|manifest|list|promote|propose|evolve>   # 生成式 Agent 流水线
./yagent profile <list|create|delete|path|use>                              # 并存的配置档案
```

通用 flag：`-d/--disable-agents` · `-c/--config` · `-P/--profile` · `-p/--prompt` · `-f/--taskfile` · `-y/--yolo` · `-Y/--full-yolo` · `-Q/--force-quit`。
当前工作目录即项目根。技能放在 `.yagent/skills/<name>/SKILL.md`（或 `~/.yagent/skills/`，也兼容扁平的 `<name>.md`）：既是 `/斜杠命令`，也进模型可见的技能目录（模型可自行用 `use_skill` 取回正文）。想接第三方能力就在 `[[mcp.servers]]` 里加一个 stdio MCP server，`/mcp` 能看到每个 server 的状态。

---

## 🧪 构建与质量

```bash
bash scripts/check_all.sh            # 一条命令的本地闸门：build + vet + 十四把守卫 + 全量单测
RACE=true bash scripts/check_all.sh  # 再对并发包加 -race
go test ./internal/... -count=1      # 约 2450 个用例 / 390 个测试文件，秒级跑完
```

- **链路级 E2E 只 mock 模型，不 mock 被测组件。** 授权回路、跨委派交接（便签 + artifact + deferred schema 重试）、委派生命周期（idle/total 超时与取消传播）、`/resume` 四条核心链路，跑的是**真实** dispatcher、真实 `WorkspaceGuard`、真实便签盘、真实 rollout 文件；只有 LLM 是脚本，而且脚本**按 Agent 身份分派**，不按全局调用序号。
- **协议层用 `httptest` 钉住字节形状**：断言发出去的 JSON 与读回来的用量账目（两家 provider 的缓存 token 口径正好相反，这一点被显式断言）。
- **测试必须能够失败。** 一条卫生棘轮会拒掉「永远不会失败」的用例（无断言、无条件 skip、重复的辅助函数）；夹具没触发到被测分支本身就当 bug 处理。计时相关测试一律走 seam 而不是 `sleep`——这样整套测试才快到有人会真的去跑它。
- **架构棘轮**：`director/` 不许 import `agents/`（防循环依赖）；`toolspec`、`blueprint`、`plasma`、`supervise`、`shutdown` 必须保持叶子包；不许重新出现按名字查工具的硬编码表；不许裸 `go func()`；原子写只有一份实现；文件行数守卫在数字失步时会主动报出来，而不是一条常红的空门。
- **事件：形状由生成器产出，名义上只有一个源头。** `protocol/agent-events.yaml` + `scripts/protoc-gen-yagent` 生成 Go / TS / JSON-Schema，而运行时真正编译依赖的是生成出来的 Go 文件（`internal/protocol/agent_events.go`，22 个 EventType）——YAML 目前落后它几个较新的事件（`model_routed`、`context_*_compressed`、`thinklink_entry`）。

---

## 📖 文档

| 文档 | 说明 |
|------|------|
| [ARCHITECTURE.md](docs/ARCHITECTURE.md) · [ARCHITECTURE.en.md](docs/ARCHITECTURE.en.md) · [architecture.svg](docs/architecture.svg) | 系统架构、分层、模块设计、数据流，外加一页分层图 |
| [AGENTS.md](AGENTS.md) | Agent 自己进仓库前先读的知识库：模块地图、架构不变量、已知坑 |
| [plasma-architecture.md](docs/plasma-architecture.md) | Go 机制层 / Python 策略层分工：六阶段编译器、夹具、评分、进化 |
| [ptc-design.md](docs/ptc-design.md) · [PTC.md](docs/PTC.md) | Programmatic Tool Calling——落地方案与该范式本身 |
| [steering-design.md](docs/steering-design.md) | 运行中转向：挂在任务 ctx 上的邮箱，在 step 边界注入 |
| [deferred-tools-design.md](docs/deferred-tools-design.md) | Deferred tool schema：档位、声明预算、`load_tool` 生命周期 |
| [agent-observability-design.md](docs/agent-observability-design.md) · [otel-remote-export-design.md](docs/otel-remote-export-design.md) | OTel GenAI 语义约定形状的 span / metric，以及 OTLP/HTTP 远程上报 |
| [thinking-collapse-design.md](docs/thinking-collapse-design.md) | 正文里思考块的折叠形态 |
| [acp-adapter-research.md](docs/acp-adapter-research.md) · [zed-acp.md](docs/zed-acp.md) | ACP 协议与 adapter 调研；在 Zed 中通过 ACP 使用 yagent |
| [rea-mcp-config.md](docs/rea-mcp-config.md) | 配第三方 MCP server 的配方与探针脚本 |
| [config-guide.md](docs/config-guide.md) | 完整配置参考手册 |
| [anthropic-config.md](docs/anthropic-config.md) | Anthropic 供应商配置 |
| [llm-fallback-config.md](docs/llm-fallback-config.md) | 熔断与故障转移配置 |

> **仓库级知识只有一条通道**：蓝图（`internal/blueprint`、`[blueprint]` 配置、`read_blueprint`）是
> 唯一的仓库级持久知识。更早的那套知识机制——`internal/knowledge/` 注入、带后台整理 worker 的仓库级
> KV 记忆、以及 `consolidate_knowledge` / `prune_history` 两个工具——已于 2026-10-22 整体删除；
> 注入器当时是硬关闭状态，也就是说那些写入从来没有读者。

---

## 🤝 社区与贡献

我们欢迎任何形式的贡献——Bug 报告、功能建议、文档完善、代码贡献。

- 🐛 [提交 Issue](https://github.com/iohub/yagent/issues)
- 🔀 [提交 Pull Request](https://github.com/iohub/yagent/pulls)
- 💬 [参与讨论](https://github.com/iohub/yagent/discussions)

---

## 📄 许可证

[Apache License 2.0](LICENSE)
