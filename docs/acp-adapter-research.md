# ACP（Agent Client Protocol）与 adapter 技术调研

ACP（Agent Client Protocol）是 Zed 与 JetBrains 联合治理的开放协议：用 JSON-RPC 2.0 over stdio 把「编辑器 / IDE（Client）」与「编码 Agent（Agent）」解耦。Agent 可以原生支持 ACP，也可以用一个 **ACP adapter** 把已有 Agent（如 Claude Code、Codex CLI）包装成 ACP Agent。本文梳理 v1 规范全貌、adapter 生态与 ACP Registry、Zed 编辑器如何以 Client 角色接入外部 Agent，并给出逐条 JSON-RPC 报文流示例与最小 adapter 实现。

| 项 | 值 |
|---|---|
| 主题 | Agent Client Protocol（ACP）协议、adapter 生态、Zed 的 External Agents 集成 |
| 一手材料 | ACP 官网（get-started、Protocol v1 全部 24 页、Protocol v2 Preview、Libraries 7 页、announcements）；Zed 文档与博客；claude-agent-acp 仓库 README 与源码 |
| 取证方式 | 浏览器抓取官方文档全文 + 源码核对（4 份 artifact + 5 条 browser note） |
| 协议版本 | v1 Latest（当前基线） + v2 Preview（2026-11-20 公告） |
| 引用约定 | 本文 JSON / 代码 / 命令行 / 英文引句均照抄材料；第 6 章报文流是按协议结构**组装**的示意（非真实抓包），文中已明确标注 |

---

## 目录

1. [ACP 是什么](#1-acp-是什么)
2. [适配器（adapter）在 ACP 生态中的位置](#2-适配器adapter在-acp-生态中的位置)
3. [协议核心：方法总览](#3-协议核心方法总览)
4. [握手与会话生命周期](#4-握手与会话生命周期)
5. [Zed 编辑器如何通过 ACP 与 agent 交互](#5-zed-编辑器如何通过-acp-与-agent-交互)
6. [端到端示例：在 Zed 里对 agent 说「帮我检查 main.py 有没有问题」](#6-端到端示例在-zed-里对-agent-说帮我检查-mainpy-有没有问题)
7. [写一个 ACP adapter（最小实现）](#7-写一个-acp-adapter最小实现)
8. [v2 Preview 与双栈](#8-v2-preview-与双栈)
9. [参考链接](#9-参考链接)
10. [材料缺口](#10-材料缺口)

---

## 1. ACP 是什么

### 1.1 定位：对标 LSP 的 agent-editor 通信协议

`https://agentclientprotocol.com/get-started/introduction`（根 URL 重定向至此）对 ACP 的定义只有一句：

> ACP standardizes communication between code editors/IDEs and coding agents.

也就是说，ACP 标准化「编辑器 / IDE ↔ 编码 Agent」之间的通信，同时适用于本地和远程场景。官方在 `#why-acp` 用 **LSP** 类比 ACP 的动机：在 ACP 之前，每个编辑器要接入每个 Agent 都得做一次性集成，带来三类问题——**集成开销**、**兼容性有限**、**开发者锁定**；ACP 像 LSP 标准化「编辑器 ↔ 语言服务器」那样，标准化「编辑器 ↔ Agent」。

Overview（`#overview`）给出的三个印象：

- 本地 Agent 是**编辑器拉起的子进程**，走 **JSON-RPC over stdio**；远程（HTTP / WebSocket）传输仍在开发中（见 1.4）。
- 复用 **MCP** 的 JSON 表示（`ContentBlock` 与 MCP 2025-06-18 兼容且为其超集，见 4.4）。
- 用户文本默认 **Markdown**。

### 1.2 治理

`https://agentclientprotocol.com/community/governance` 原文要点：

- **jointly governed by Zed and JetBrains**，working toward transitioning to an independent foundation；
- Lead Maintainers：**Ben Brandt**（Zed）、**Sergey Ignatov**（JetBrains）。

站点导航的实际结构（`llms.txt`）：Get Started（6 页）、Protocol v1 Latest（24 页）、Protocol v2 Preview（22 页）、Libraries（7 页），页脚还有 RFDs / Community / Publications / Updates / Brand。**站点没有独立的「adapter」页面**——sitemap / llms.txt 里没有 adapter 页 URL，站内搜索 adapter 只命中 RFD 的 `#adapters`、`#adapter-validation`、`#expected-adapter-mapping` 小节；Zed 侧则通过 **External Agents** 集成 ACP（见第 5 章）。

### 1.3 版本线：v1 Latest 与 v2 Preview

| 版本线 | 状态 | 规模 / 备注 |
|---|---|---|
| **Protocol v1** | Latest，当前规范基线 | 侧栏 24 页：overview、initialization、authentication、session-setup、session-list、session-delete、session-titles、prompt-turn、content、tool-calls、agent-plan、elicitation、file-system、terminals、session-config-options、session-modes、slash-commands、subagents、transports、cancellation、error、extensibility、security、schema 等 |
| **Protocol v2** | Preview | 侧栏 22 页；2026-11-20 公告 `ACP v2 is available in Preview`，详见第 8 章 |

实测：旧的 `/protocol/xxx` 路径现在由客户端重定向到 `/protocol/v1/xxx`（例如 `https://agentclientprotocol.com/protocol/overview` → `https://agentclientprotocol.com/protocol/v1/overview`）。`/protocol/v1/schema` 是 15.1 万字符的方法 / 类型逐条参考，方法名与第 3 章的表一致。

### 1.4 传输与消息模型

来自 `/protocol/v1/transports`、`/protocol/v1/overview`、`/protocol/v1/extensibility` 的硬约束：

| 约束 | 原文 / 说明 |
|---|---|
| 编码 | "ACP uses JSON-RPC to encode messages. JSON-RPC messages **MUST** be UTF-8 encoded." |
| 唯一传输 | "The protocol currently defines one transport mechanism for agent-client communication: **stdio**"；基于 Streamable HTTP 的远程传输在 transport RFD 中；"Agents and clients **SHOULD** support stdio whenever possible."；自定义传输 MAY，但必须保持 JSON-RPC 消息格式与生命周期 |
| 进程模型 | 客户端把 agent 作为**子进程**启动；agent 从 `stdin` 读、向 `stdout` 写 |
| 分帧 | "Messages are delimited by newlines (`\n`), and MUST NOT contain embedded newlines." |
| stdout 洁净 | agent **MUST NOT** 向 stdout 写任何非合法 ACP 消息；client **MUST NOT** 向 agent 的 stdin 写任何非合法 ACP 消息 |
| 日志 | agent **MAY** 向 `stderr` 写 UTF-8 日志，客户端可捕获 / 转发 / 忽略 |
| 结束 | 关闭 stdin / 终止子进程即结束 |
| 消息类型 | 遵循 **JSON-RPC 2.0**："The protocol follows the JSON-RPC 2.0 specification with two types of messages: Methods are request-response pairs…; Notifications are one-way messages"；"Notifications never receive responses (success or error)" |
| 命名约定 | JSON 属性键 `camelCase`；判别式字段的字符串值 `snake_case`；信封字段 `jsonrpc` / `id` / `method` / `params` / `result` / `error` 照 JSON-RPC 2.0 |
| 路径与行号 | "All file paths in the protocol **MUST** be absolute. Line numbers are 1-based." |
| 扩展点 | 自定义方法 / 通知以下划线 `_` 开头（如 `_com.example/workspace/buffers`）；未识别通知 **SHOULD** 忽略，未识别自定义请求 **SHOULD** 回 `-32601`；自定义能力放 `_meta`（命名 `com.example/<name>`）；`_meta` 根级保留键 `traceparent` / `tracestate` / `baggage`（W3C trace context） |

---

## 2. 适配器（adapter）在 ACP 生态中的位置

### 2.1 两种接入方式：原生支持 vs adapter

| 接入方式 | 例子（均出自官网 get-started/agents 表格原文） |
|---|---|
| Agent 原生支持 ACP | `opencode acp`（OpenCode）、`gemini --acp`（Gemini CLI）、`kiro-cli acp`（Kiro CLI）、`copilot --acp --stdio`（GitHub Copilot CLI）、`junie --acp true`（Junie by JetBrains）、`pool acp`（Poolside）、`cuga-acp`、`hermes acp`、`kimi acp`、`qoder --acp` |
| 通过 **ACP adapter** | **claude-agent-acp**（Claude Agent SDK）、**codex-acp**（Codex CLI）、**pi-acp**（Pi）、**bub-acp-server**（Bub）、**acp-llm-adapter**（"Adapter for DeepSeek, GLM, and Groq"） |

### 2.2 adapter 的官方定义与 Zed 博客原文

`https://agentclientprotocol.com/get-started/agents` 的 Manual setup 一节是 adapter 的定义性上下文（逐字）：

> Install the Agent or its ACP adapter, then give your Client the command that starts it. For example, to launch `opencode acp` in a Client with separate fields, enter `opencode` as the executable and `acp` as its argument.

即：Agent 原生支持 ACP 就直接把启动命令交给 Client；不支持就先安装它的 **ACP adapter**，再把 adapter 的启动命令交给 Client。

Zed 博客《Claude Code: Now in Beta in Zed》（Morgan Krey，September 3rd, 2025）原文：

> We built an adapter that wraps Claude Code's SDK and translates its interactions into ACP's JSON RPC format. This adapter bridges between Claude Code and ACP's standardized interface, allowing Claude Code to run as an independent process while Zed provides the user interface.

这段话把 adapter 的架构关系说清了：**adapter 包装 Claude Code 的 SDK，把它的交互翻译成 ACP 的 JSON-RPC；Claude Code 作为独立进程运行，Zed 提供用户界面（Client 角色）**。博客另有一句设计动机：「Rather than creating a tightly-coupled integration specific to Claude Code, we built this integration using the Agent Client Protocol.」该 adapter 以 Apache license 开源（博客现场链接 `https://github.com/zed-industries/claude-code-acp`，现 302 到 `https://github.com/agentclientprotocol/claude-agent-acp`）。

ACP 文档的 Token Usage RFD 给出配套术语：

> For an Agent that is an adapter, it is the underlying agent that the adapter wraps.

### 2.3 代表性 agent 与接入命令

下表从官网 get-started/agents 的 **61 行** 表格（Agent | Command or setup instructions）中挑代表性条目；完整清单见该页。

| Agent | 接入命令 / adapter | 备注 |
|---|---|---|
| **Claude Agent SDK** | **claude-agent-acp adapter** | repo `zed-industries/claude-agent-acp`（现 `agentclientprotocol/claude-agent-acp`），见 5.7 |
| **Codex CLI** | **codex-acp adapter** | repo `agentclientprotocol/codex-acp` |
| **Gemini CLI** | `gemini --acp` | |
| **GitHub Copilot CLI** | `copilot --acp --stdio` | |
| Cursor | 见 `https://cursor.com/docs/cli/acp` | 表格未给命令文本 |
| **Kiro CLI** | `kiro-cli acp` | |
| **Junie by JetBrains** | `junie --acp true` | |
| **OpenCode** | `opencode acp` | 官方 Manual setup 的示例 agent |
| Goose | 见 `https://block.github.io/goose/docs/guides/acp-clients` | 表格未给命令文本 |
| Cline | 见 `https://cline.bot/cli` | 表格未给命令文本 |
| Qwen Code | 见 `https://qwenlm.github.io/qwen-code-docs/en/users/integration-zed/` | 表格未给命令文本 |
| **Pi** | **pi-acp adapter** | repo `svkozak/pi-acp` |
| Poolside | `pool acp` | Zed 文档唯一给出启动命令的 agent（见 5.4） |
| Bub | **bub-acp-server adapter** | `bubbuild/bub-contrib` |
| acp-llm-adapter | **acp-llm-adapter**（"Adapter for DeepSeek, GLM, and Groq"） | `euri10/acp-llm-adapter` |
| Augment Code | `auggie --acp` | |
| Kimi CLI | `kimi acp` | |
| Qoder CLI | `qoder --acp` | |
| Mistral Vibe | `vibe-acp` | |
| Factory Droid | 见 `https://factory.ai/product/cli` | 表格未给命令文本 |
| Docker Agent (cagent) | 见 `https://docs.docker.com/ai/docker-agent/features/acp/` | 表格未给命令文本 |
| Grok Build | `grok agent stdio` | |

页面上 Add an Agent 的原文：

> Edit this directory to add a project in alphabetical order with its ACP command, setup guide, or adapter. To make an Agent installable from Clients, submit it to the ACP Registry.

（页面**未给作者字段**——作者 / 许可证可在 Registry 的 `registry.json` 里查。）

### 2.4 ACP Registry

相关页面：`https://agentclientprotocol.com/get-started/registry`、RFD `https://agentclientprotocol.com/rfds/acp-agent-registry`、仓库 `https://github.com/agentclientprotocol/registry`、Zed 博客 `https://zed.dev/blog/acp-registry`。没有独立站点。

**作用（官网原文）**：

> The ACP Registry is an easy way for developers to distribute their ACP-compatible agents to any client that speaks the protocol.

> This is a curated set of agents, including only the ones that support authentication.

RFD 的定位是「单一可信 registry」：让 client 能发现集成 / 自动配置，提供 canonical manifest 格式 + `agentclientprotocol/registry` 仓库 + 聚合发布的 catalog。Zed 博客《The ACP Registry is Live》（Ben Brandt，January 28th, 2026）把它称为 **distribution layer**："register their agent implementation once, and it will become available to every ACP-compatible client"；Zed 与 JetBrains IDE 已内置 registry 支持，Agent Extensions 未来会弃用（`extensions/agent-servers.md`：As of Zed `v1.5.0`, ACP extensions have been deprecated in favor of the ACP Registry）。

客户端可程序化拉取：

```bash
curl https://cdn.agentclientprotocol.com/registry/v1/latest/registry.json
```

实测该 JSON 顶层字段：`version`、`agents`、`extensions`；`agents` 当前 **46** 个。示例真条目：

- `claude-acp` / name `Claude Agent` / v0.119.2 / `"ACP wrapper for Anthropic's Claude"` / repo `agentclientprotocol/claude-agent-acp` / authors `["Anthropic","Zed Industries","JetBrains"]` / `license: "proprietary"` / `distribution.npx.package: "@agentclientprotocol/claude-agent-acp@0.119.2"` + 多平台 binary。
- `codex-acp` / name `Codex` / v2.18.0 / `"ACP adapter for OpenAI's coding assistant"` / repo `agentclientprotocol/codex-acp` / authors `["OpenAI","JetBrains s.r.o","Zed Industries"]` / `npx.package: "@agentclientprotocol/codex-acp@2.18.0"`。
- `pi-acp` / v0.0.36 / `"ACP adapter for pi coding agent"` / repo `svkozak/pi-acp` / `npx.package: "pi-acp@0.0.36"`。
- `amp-acp` 是 binary-only 示例（darwin/linux/windows + sha256 + cmd）。

**发布步骤（官网页原文）**：

1. Fork the registry repository on GitHub
2. Create a folder with your agent's ID (lowercase, hyphens allowed)
3. Add an `agent.json` file following the schema
4. Optionally add an `icon.svg` (16x16 recommended)
5. Submit a pull request

**`agent.json` 必填字段**：`id`（`^[a-z][a-z0-9-]*$`）、`name`、`version`（semver `x.y.z`）、`description`、`distribution`（至少一种）；实际上除 `dimcode` 特例外还必填 `license_url`。可选：`repository`、`website`、`authors`、`license`、`icon`、`preview`（预览通道）。

CONTRIBUTING.md 里的 `agent.json` 模板（原文）：

```json
{
  "id": "your-agent-id",
  "name": "Your Agent Name",
  "version": "1.0.0",
  "description": "Brief description of your agent",
  "repository": "https://github.com/your-org/your-repo",
  "website": "https://example.com/docs",
  "authors": ["Your Name <email@example.com>"],
  "license": "MIT",
  "license_url": "https://github.com/your-org/your-repo/blob/main/LICENSE",
  "distribution": {}
}
```

（原文模板的 `distribution` 里有一行注释 `// At least one distribution method required`；严格 JSON 不允许注释，这里改成空对象并把该提示保留在正文。）

**三种 distribution（原文片段）**：

```json
{"distribution": {"npx": {"package": "@your-scope/your-package@1.0.0", "args": ["--acp"]}}}
```

```json
{"distribution": {"uvx": {"package": "your-package", "args": ["serve", "--acp"]}}}
```

```json
{
  "distribution": {
    "binary": {
      "darwin-aarch64": {
        "archive": "https://github.com/.../darwin-arm64.tar.gz",
        "sha256": "e3b0c442...b7852b855",
        "cmd": "./your-binary",
        "args": ["acp"]
      }
    }
  }
}
```

binary 平台 key：`darwin-aarch64`、`darwin-x86_64`、`linux-aarch64`、`linux-aarch64-musl`、`linux-x86_64`、`linux-x86_64-musl`、`windows-aarch64`、`windows-x86_64`。归档格式仅 `.zip` / `.tar.gz` / `.tgz` / `.tar.bz2` / `.tbz2` / raw，不支持 `.dmg` / `.pkg` / `.deb` / `.rpm` / `.msi` / `.appimage`；URL 不允许 `/latest/`，package 不允许 `@latest`。

**CI 校验内容**：schema、ID 唯一 / 小写、semver、distribution 结构 / 平台 / 格式、URL 可访问（二进制 HTTP 200、npm 存在、PyPI 存在）、icon 规范、**认证能力**（检查 `initialize` 返回的 `authMethods`，至少一个 `type: "agent"` 或 `type: "terminal"`）。合并后版本**每小时自动更新**（从 npm latest / PyPI latest / GitHub Releases 抓）。本地校验：`uv run --with jsonschema .github/workflows/build_registry.py`。

### 2.5 官方 SDK 与社区 SDK

Libraries 侧栏 7 页：**Kotlin · Java · Python · Rust · TypeScript · Community · Testing**——**没有官方 Go 库页面**。

| 语言 | 库 / 包名 | 安装命令（原文） | GitHub 仓库 |
|---|---|---|---|
| Kotlin | `kotlin-sdk`，Maven `com.agentclientprotocol:acp:<version>` | `repositories { mavenCentral() }` + `dependencies { implementation("com.agentclientprotocol:acp:<version>") }` | https://github.com/agentclientprotocol/kotlin-sdk |
| Java | `java-sdk`，Maven `com.agentclientprotocol:acp-core`（+ `acp-json-jackson2` 或 `acp-json-jackson3`） | `<dependency><groupId>com.agentclientprotocol</groupId><artifactId>acp-core</artifactId><version>${acp.version}</version></dependency>` | https://github.com/agentclientprotocol/java-sdk |
| Python | `agent-client-protocol`（PyPI） | `pip install agent-client-protocol`（uv: `uv add agent-client-protocol`） | https://github.com/agentclientprotocol/python-sdk |
| Rust | crate `agent-client-protocol` | `cargo add agent-client-protocol --features stdio`（Agent）/ `--features process`（Client） | https://github.com/agentclientprotocol/rust-sdk |
| TypeScript | `@agentclientprotocol/sdk`（npm） | `npm install @agentclientprotocol/sdk` | https://github.com/agentclientprotocol/typescript-sdk |

各页要点（原文）:

- **Kotlin**："The kotlin-sdk provides implementations of both sides of the Agent Client Protocol… It currently supports JVM, other targets are in progress."
- **Java**："…in Java 17 or later, over stdio, Streamable HTTP or WebSocket."；注解式 agent 加 `acp-agent-support`（`@AcpAgent`, `@Prompt`），框架集成有 `acp-spring-boot-starter` / `acp-quarkus` / `acp-micronaut`。
- **Python**："packages Pydantic models, async base classes, and JSON-RPC plumbing…"
- **Rust**："No features are enabled by default, so turn on the transport you need"；"The agent-client-protocol crate powers the integration with external agents in the Zed editor."
- **TypeScript**：入口是 `agent()` / `client()` 函数（不是 `new Agent()` 类）："start with `agent({ name })`, register handlers with `onRequest(methods.agent.initialize, handler)` and the other method constants, then call `connect(stream)`"。

注意：**5 个官方库页面正文都只有安装命令 / 依赖配置代码块，没有给出 Agent 实现类示例**；示例代码在它们链接的示例仓库与 API 文档里（第 7 章照抄了三段原文示例）。

**社区**：Community 页（全部第三方、非官方）列出的 Go 库共 7 个——`coder/acp-go-sdk`、`ironpark/acp-go`、`eino-contrib/acp`、`spachava753/acp-sdk`、`Tangerg/acp`、`caelis-labs/acp-go-sdk`、`BrokkAi/acp-go`；同页还有 Cangjie / C++ / Crystal / Dart / .NET / Elixir / Emacs / React / Ruby / Swift / Vala 等。**Go 只有社区库，没有官方 SDK。**

**Testing**：`agentclientprotocol/acp-tck`（Test Compatibility Kit，把 agent 作为 stdio 子进程拉起并跑协议要求检查）；原文警告 "The TCK is experimental and does not cover the full protocol."（用法见 7.6。）

---

## 3. 协议核心：方法总览

### 3.1 全量方法表（含方向）

来源：`/protocol/v1/overview`（Baseline / Optional 分组）+ `/protocol/v1/schema` 标题交叉核对。

| 分组 | 方法 | 方向 | 基线 / 门槛 |
|---|---|---|---|
| Agent 侧（请求） | `initialize` | client → agent | 基线（必做，握手第一步） |
| Agent 侧（请求） | `authenticate` | client → agent | 基线（需要认证时） |
| Agent 侧（请求） | `session/new` | client → agent | 基线 |
| Agent 侧（请求） | `session/prompt` | client → agent | 基线 |
| Agent 侧（请求） | `session/load` | client → agent | 需 `loadSession` |
| Agent 侧（请求） | `session/resume` | client → agent | 需 `agentCapabilities.sessionCapabilities.resume` |
| Agent 侧（请求） | `session/close` | client → agent | 需 `…sessionCapabilities.close` |
| Agent 侧（请求） | `session/delete` | client → agent | 需 `…sessionCapabilities.delete` |
| Agent 侧（请求） | `session/list` | client → agent | 需 `…sessionCapabilities.list` |
| Agent 侧（请求） | `session/options` | client → agent | 需 `…sessionCapabilities.options` |
| Agent 侧（请求） | `session/set_mode` | client → agent | 会话模式（旧 API，将移除） |
| Agent 侧（请求） | `session/set_config_option` | client → agent | 会话配置项（推荐方式） |
| Agent 侧（请求） | `session/set_title` | client → agent | 需 `…sessionCapabilities.title` |
| Agent 侧（请求） | `logout` | client → agent | 需 `agentCapabilities.auth.logout` |
| Agent 侧（请求） | `auth/status` | client → agent | 需 `agentCapabilities.auth.status` |
| Agent 侧（通知） | `session/cancel` | client → agent | 取消正在进行的 prompt turn |
| Client 侧（请求） | `session/request_permission` | agent → client | **基线（Client 唯一基线方法）** |
| Client 侧（请求） | `fs/read_text_file` | agent → client | 需 `clientCapabilities.fs.readTextFile` |
| Client 侧（请求） | `fs/write_text_file` | agent → client | 需 `clientCapabilities.fs.writeTextFile` |
| Client 侧（请求） | `terminal/create` / `terminal/output` / `terminal/wait_for_exit` / `terminal/kill` / `terminal/release` | agent → client | 需 `clientCapabilities.terminal` |
| Client 侧（请求） | `elicitation/create` | agent → client | 需 `clientCapabilities.elicitation` 中匹配的 `form` / `url` 模式 |
| Client 侧（通知） | `session/update` | agent → client | 会话进度 / 状态更新（变体见 4.4） |
| Client 侧（通知） | `auth/status_update` | agent → client | 认证状态快照变化（需 `auth.status`） |
| Client 侧（通知） | `elicitation/complete` | agent → client | URL 模式带外交互完成（需 Client 广告 url 模式） |
| 协议级（双向） | `$/cancel_request` | 双向 | 通知，取消指定 request；被取消方须回正常响应或 `-32800` |

**三条必须记住的基线事实**：

1. **Client 唯一的基线方法是 `session/request_permission`**；其余 client 侧方法（fs / terminal / elicitation）都先要在 `clientCapabilities` 里声明，Agent 才能调用。
2. **Agent 的基线**是 `initialize` / `authenticate` / `session/new` / `session/prompt` + 通知 `session/cancel`、`session/update`。原文："As a baseline, all Agents **MUST** support `session/new`, `session/prompt`, `session/cancel`, and `session/update`."
3. **slash commands 没有独立方法**——命令通过 `session/prompt` 的普通文本（如 `/web agent client protocol`）发送，Agent 用 `available_commands_update`（`session/update` 变体）广告；session modes 用 `session/set_mode` + `current_mode_update`；config options 用 `session/set_config_option` / `session/options` + `config_option_update`。

请求 vs 通知的界定：带 `id` 的是请求-响应（`initialize` / `session/new` / `session/prompt` / `session/request_permission` / `fs/*` / `terminal/*` / `elicitation/create` / `session/set_*` 等）；`session/update`、`session/cancel`、`$/cancel_request`、`auth/status_update`、`elicitation/complete` 无 `id`，是单向通知——"Notifications never receive responses (success or error)"。

### 3.2 错误码

| 错误码 | 名称（原文） | 约定 |
|---|---|---|
| `-32700` | Parse error | |
| `-32600` | Invalid request | 初始化前收到的非 `initialize` 请求，Agent **SHOULD** 用 `-32600` 拒绝 |
| `-32601` | Method not found | 未知方法 / 被未广告能力门控的方法 **SHOULD** 回 `-32601` |
| `-32602` | Invalid params | 例如 `systemPrompt` 无法应用时推荐 `-32602` |
| `-32603` | Internal error | |
| `-32800` | Request cancelled | 被 `$/cancel_request` 取消、或内部取消（用户关 IDE、超时、上下文耗尽）时应回此码 |
| `-32000` | Authentication required | 即 auth_required：认证未完成时 `session/new` 可失败于此 |
| `-32002` | Resource not found | 未知 session 时把 `params.sessionId` 复制到 `data.sessionId` |

重载错误在此表之外应使用表外区间（`/protocol/v1/error` 原文）。v2 另有 `-32022`（版本不支持，见第 8 章）。

---

## 4. 握手与会话生命周期

### 4.1 initialize 握手

Client **MUST** 先用 `initialize` 初始化后才能建会话，请求里带：The latest protocol version supported / The capabilities supported；"They SHOULD also provide a name and version"。

**请求（原文逐字）**

```json
{
  "jsonrpc": "2.0",
  "id": 0,
  "method": "initialize",
  "params": {
    "protocolVersion": 1,
    "clientCapabilities": {
      "auth": { "terminal": true },
      "fs": { "readTextFile": true, "writeTextFile": true },
      "terminal": true
    },
    "clientInfo": { "name": "my-client", "title": "My Client", "version": "1.0.0" }
  }
}
```

**响应（原文逐字）**

```json
{
  "jsonrpc": "2.0",
  "id": 0,
  "result": {
    "protocolVersion": 1,
    "agentCapabilities": {
      "loadSession": true,
      "promptCapabilities": { "image": true, "audio": true, "embeddedContext": true },
      "mcpCapabilities": { "http": true, "sse": true }
    },
    "agentInfo": { "name": "my-agent", "title": "My Agent", "version": "1.0.0" },
    "authMethods": []
  }
}
```

**clientCapabilities 字段（原文）**：`auth.terminal: boolean`；`fs.readTextFile` / `fs.writeTextFile: boolean`；`terminal: boolean`；`elicitation: {form, url}`（省略 / null 表示不支持；`{}` 或 `{form:null,url:null}` 表示**不**广告任何模式，与 MCP 不同）；`plan: {}`（同时支持 `plan_update` 与 `plan_removed`）；`session.configOptions.boolean: {}`；`session.compaction: {}`；`session.notices: {}`；`subagents: {}`。

**agentCapabilities 字段**：`loadSession: boolean`；`promptCapabilities {image, audio, embeddedContext}`（基线必支持 `text` 与 `resource_link`）；`mcpCapabilities {http, sse}`（**所有 Agent MUST 支持 stdio MCP**）；`sessionCapabilities {list, delete, title, additionalDirectories, systemPrompt, options, resume, close}`（省略或 `null` = 不支持，`{}` = 支持；`systemPrompt` 有 `mode.override` 二级开关）；`auth {logout: {}, status: {}}`。

两条关键规则：

> All capabilities included in the `initialize` request are **OPTIONAL**… Clients and Agents **MUST** treat all capabilities omitted in the `initialize` request as **UNSUPPORTED**.

`clientInfo` / `agentInfo` 字段：`name`（必填）、`title`（可选）、`version`（必填）。

### 4.2 版本协商

`/protocol/v1/initialization#protocol-version`、`#version-negotiation` 的规则原文要点：

- `protocolVersion` 是**单个整数**，标识 **MAJOR** 协议版本；"This version is only incremented when breaking changes are introduced."（当前示例均为 `1`）。
- "Clients and Agents **MUST** agree on a protocol version and act according to its specification."
- "The `initialize` request **MUST** include the latest protocol version the Client supports."
- "If the Agent supports the requested version, it **MUST** respond with the same version. Otherwise, the Agent **MUST** respond with the latest version it supports."
- "If the Client does not support the version specified by the Agent in the `initialize` response, the Client **SHOULD** close the connection and inform the user about it."
- 新能力（capabilities）不算破坏性变更：省略一律按 UNSUPPORTED 处理；自定义能力走 `_meta`。
- 初始化前收到的非 `initialize` 请求，Agent **SHOULD** 用 `-32600` 拒绝（error 页）。

### 4.3 会话建立与恢复的四种方法

`session/new` 必须带「工作目录」和「Agent 应连接的 MCP 服务器列表」。

**请求（原文）**

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "session/new",
  "params": {
    "cwd": "/home/user/project",
    "mcpServers": [
      { "name": "filesystem", "command": "/path/to/mcp-server", "args": ["--stdio"], "env": [] }
    ]
  }
}
```

**响应（原文）**

```json
{ "jsonrpc": "2.0", "id": 1, "result": { "sessionId": "sess_abc123def456" } }
```

响应还可以（MAY）返回 `modes`（`SessionModeState`）与 `configOptions`。

四个方法的语义对比：

| 方法 | 参数 | 行为语义 | 门槛 |
|---|---|---|---|
| `session/new` | `{cwd, mcpServers, additionalDirectories?, systemPrompt?, configOptions?}` | 新建会话，响应 `sessionId`（MAY 附 `modes` / `configOptions`） | 基线 |
| `session/load` | `{sessionId, cwd, mcpServers}` | Agent **MUST** 用 `session/update` 回放全部历史，全部回放完再响应 `result: {}` | 需 `loadSession` |
| `session/resume` | 同 `load` | 同参，但 **MUST NOT** 回放历史 | 需 `agentCapabilities.sessionCapabilities.resume` |
| `session/close` | `{sessionId}` | `result: {}`；幂等，`-32002` 也应视作成功关闭 | 需 `…sessionCapabilities.close` |

`session/new` 字段细节：

- `cwd`：**必须是绝对路径**，与 agent 子进程在何处 spawn 无关，且 "**MUST** remain the base for relative-path resolution"；`effective root set = [cwd, ...additionalDirectories]`。
- `mcpServers` 三种传输：**stdio**（必支持：`name`、`command`、`args`、`env: EnvVariable[]{name,value}`）、**http**（需 `mcpCapabilities.http`：`type:"http"`, `name`, `url`, `headers[]{name,value}`）、**sse**（需 `mcpCapabilities.sse`，已被 MCP 规范废弃）。
- 可选 `additionalDirectories: string[]`（需 `sessionCapabilities.additionalDirectories`，只能用于 new / load / resume）。
- 可选 `systemPrompt: {mode: "append"|"override", content: ContentBlock[]}`（需 `sessionCapabilities.systemPrompt`；目前只支持 text；不可为空数组；load / resume 时客户端 SHOULD 重发；无法应用必须报错且不得建会话，推荐 `-32602`）。
- 可选 `configOptions: [{configId, value, type?:"boolean"}]`（需 `sessionCapabilities.options`），Agent 按顺序应用并在响应里回送实际生效的 `configOptions`。
- 认证未完成时 `session/new` 可失败于 `auth_required`（`-32000`）。

### 4.4 session/prompt 与 session/update

**`session/prompt` 请求（原文）**

```json
{
  "jsonrpc": "2.0",
  "id": 2,
  "method": "session/prompt",
  "params": {
    "sessionId": "sess_abc123def456",
    "prompt": [
      { "type": "text", "text": "Can you analyze this code for potential issues?" },
      {
        "type": "resource",
        "resource": {
          "uri": "file:///home/user/project/main.py",
          "mimeType": "text/x-python",
          "text": "def process_data(items):\n    for item in items:\n        print(item)"
        }
      }
    ]
  }
}
```

`sessionId`（`SessionId`，**required**）；`prompt`（`ContentBlock[]`，**required**，可用类型受 `initialize` 的 `promptCapabilities` 限制）。

**ContentBlock 五种变体**（`/protocol/v1/content`，与 MCP 2025-06-18 的 `ContentBlock` 兼容且为其超集，image 多一个可选 `uri`）：

```json
{"type":"text","text":"What's the weather like today?"}
```

```json
{"type":"image","mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB..."}
```

```json
{"type":"audio","mimeType":"audio/wav","data":"UklGRiQAAABXQVZFZm10IBAAAAABAAEAQB8AAAB..."}
```

```json
{"type":"resource","resource":{"uri":"file:///home/user/script.py","mimeType":"text/x-python","text":"def hello():\n    print('Hello, world!')"}}
```

```json
{"type":"resource_link","uri":"file:///home/user/document.pdf","name":"document.pdf","mimeType":"application/pdf","size":1024000}
```

要点：

| 变体 | 门槛 | 备注 |
|---|---|---|
| `text` | 基线 | 基线必支持 `text` |
| `image` | 需 `image` | |
| `audio` | 需 `audio` | |
| `resource` | 需 `embeddedContext` | 可用 `blob` 代替 `text`；是 @-mention 首选方式 |
| `resource_link` | 基线必支持 | |

所有变体都有可选 `annotations`。

**`stopReason` 五种**（"When an Agent stops a turn, it **MUST** specify the corresponding `StopReason`"）：

| `stopReason` | 含义 |
|---|---|
| `end_turn` | 模型正常答完，不再请求工具 |
| `max_tokens` | 触及 token 上限 |
| `max_turn_requests` | 单轮模型请求次数超限 |
| `refusal` | Agent 拒绝继续 |
| `cancelled` | Client 取消了本轮 |

```json
{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}
```

**`session/update` 变体总表（原文表格列出的变体，19 条）**

> 数量说明：artifact 的原文表格标题写「全部 21 个变体」，但该表逐行只有 **19** 条；另外 `/protocol/v1/schema` 的 H2 类型清单里还出现 `IdleStateUpdate` / `RunningStateUpdate` / `RequiresActionStateUpdate` / `UnknownStateUpdate` / `StateUpdate` 等状态相关类型（不进 `sessionUpdate` 判别式枚举）。本文按表内实际条目列出 19 条。原文对该表的声明是："This is the complete set of variants defined in the current `SessionUpdate` schema."

| `sessionUpdate` | Description（原文 / 中文） | 门槛 |
|---|---|---|
| `user_message_chunk` | A streamed chunk of a user message. | — |
| `agent_message_chunk` | A streamed chunk of the Agent's response. | — |
| `agent_thought_chunk` | A streamed chunk of the Agent's reasoning. | — |
| `subagent_update` | Announces a subagent session or updates its labels/directories/state | 需 `subagents` |
| `session_message` | Creates or updates a message addressed to another session | 需 `subagents` |
| `session_message_chunk` | Appends content to a session-directed message | 需 `subagents` |
| `tool_call` | A new tool call | — |
| `tool_call_update` | A change to a tool call's status or results | — |
| `plan` | The Agent's execution plan | — |
| `plan_update` | Replaces an identified plan | 需 Client `plan` |
| `plan_removed` | Removes an identified plan | 需 Client `plan` |
| `available_commands_update` | The set of available slash commands is ready or has changed | — |
| `current_mode_update` | The current session mode has changed | — |
| `config_option_update` | The session's configuration options have changed | — |
| `session_info_update` | Session metadata (title / last update time) changed | — |
| `usage_update` | 上下文窗口用量与累计成本 | — |
| `notice` | 非会话历史的实时用户提示 | 需 `session.notices` |
| `compaction_update` | Creates or updates a context compaction | 需 `session.compaction` |
| `compaction_summary_chunk` | Appends content to a compaction's retained summary | 需 `session.compaction` |

**代表性变体的原文 JSON**：

`plan`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"plan","entries":[
    {"content":"Check for syntax errors","priority":"high","status":"pending"},
    {"content":"Identify potential type issues","priority":"medium","status":"pending"},
    {"content":"Review error handling patterns","priority":"medium","status":"pending"},
    {"content":"Suggest improvements","priority":"low","status":"pending"}]}}}
```

`agent_message_chunk`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"agent_message_chunk","messageId":"msg_agent_c42b9",
  "content":{"type":"text","text":"I'll analyze your code for potential issues. Let me examine it..."}}}}
```

`messageId` 可选："The Agent MAY include an opaque, unique `messageId` on message chunks. Chunks with the same `messageId` belong to the same message."

`tool_call`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"tool_call","toolCallId":"call_001","title":"Analyzing Python code","kind":"other","status":"pending"}}}
```

`tool_call_update`（进行中）：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"tool_call_update","toolCallId":"call_001","status":"in_progress"}}}
```

`tool_call_update`（完成）：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"tool_call_update","toolCallId":"call_001","status":"completed",
  "content":[{"type":"content","content":{"type":"text","text":"Analysis complete:\n- No syntax errors found\n- Consider adding type hints..."}}]}}}
```

`usage_update`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"usage_update","used":53000,"size":200000,"cost":{"amount":0.045,"currency":"USD"}}}}
```

`available_commands_update`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"available_commands_update","availableCommands":[
    {"name":"web","description":"Search the web for information","input":{"hint":"query to search for"}},
    {"name":"test","description":"Run tests for the current project"},
    {"name":"plan","description":"Create a detailed implementation plan","input":{"hint":"description of what to plan"}}]}}}
```

`current_mode_update`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"current_mode_update","currentModeId":"code"}}}
```

`notice`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"notice","severity":"warning","title":"MCP server unavailable","description":"Continuing without it."}}}
```

`compaction_update` / `compaction_summary_chunk`：

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"compaction_update","compactionId":"cmp_001","status":"in_progress"}}}
```

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"compaction_summary_chunk","compactionId":"cmp_001",
  "content":{"type":"text","text":"## Retained context\n\n"}}}}
```

`compaction_update.status` 取值 `in_progress|completed|failed|cancelled`（开放枚举）。`usage_update` 中 `used` / `size` 必填；`cost` 可选，含二者则 `amount` + `currency` 必填。

`tool_call` 相关枚举（原文）：

- `kind`：`read|edit|delete|move|search|execute|think|fetch|switch_mode|other`
- `status`：`pending|in_progress|completed|failed`
- `ToolCallContent` 的 `type`：`content`（内嵌 content block）/ `diff`（`{path, oldText, newText}`）/ `terminal`（`{terminalId}`）/ `session`（`{sessionId}`，需 subagents）
- `locations: [{path, line}]`（line 1-based）

`plan entry`：`content`（string, required）、`priority` = `high|medium|low`、`status` = `pending|in_progress|completed`。每次更新必须发全部条目（客户端整体替换）。

### 4.5 session/request_permission

来自 `/protocol/v1/tool-calls#requesting-permission`。这是 **Client 唯一的基线方法**（Agent 向 Client 要授权）。

**请求（原文）**

```json
{
  "jsonrpc": "2.0",
  "id": 5,
  "method": "session/request_permission",
  "params": {
    "sessionId": "sess_abc123def456",
    "toolCall": { "toolCallId": "call_001" },
    "options": [
      { "optionId": "allow-once", "name": "Allow once", "kind": "allow_once" },
      { "optionId": "reject-once", "name": "Reject", "kind": "reject_once" }
    ]
  }
}
```

字段：`sessionId` **required**；`toolCall`（`ToolCallUpdate`）**required**；`options`（`PermissionOption[]`）**required**。

**响应：选中**

```json
{ "jsonrpc": "2.0", "id": 5, "result": { "outcome": { "outcome": "selected", "optionId": "allow-once" } } }
```

**响应：取消（prompt turn 被 cancel 时 MUST）**

```json
{ "jsonrpc": "2.0", "id": 5, "result": { "outcome": { "outcome": "cancelled" } } }
```

- `RequestPermissionOutcome` = `cancelled` 或 `selected` + `optionId`。
- `PermissionOption`：`optionId`（string, required）、`name`（string, required）、`kind`（required）∈ `allow_once` | `allow_always` | `reject_once` | `reject_always`。
- 关键约定（原文）："The Agent owns remembered decisions… `kind` is only a UI hint. The option `name` describes the scope." —— **是否记忆「永远允许 / 永远拒绝」是 Agent 自己的事，`kind` 只是给 Client 的 UI 提示**。

`/protocol/v1/session-modes` 还给出一个 `switch_mode` 权限请求示例（`toolCall: {toolCallId, title, kind:"switch_mode", status:"pending", content:[…]}`，`options` 三个，`optionId` 为 `code` / `ask` / `reject`，`kind` 为 `allow_always` / `allow_once` / `reject_once`）。

### 4.6 文件系统能力：fs/read_text_file 与 fs/write_text_file

**能力声明（`/protocol/v1/file-system`）**

```json
{
  "jsonrpc": "2.0",
  "id": 0,
  "method": "initialize",
  "params": { "protocolVersion": 1,
    "clientCapabilities": { "fs": { "readTextFile": true, "writeTextFile": true } } }
}
```

原文："If `readTextFile` or `writeTextFile` is `false` or not present, the Agent **MUST NOT** attempt to call the corresponding filesystem method."

**`fs/read_text_file` 请求 → 响应**

```json
{"jsonrpc":"2.0","id":3,"method":"fs/read_text_file","params":{
  "sessionId":"sess_abc123def456","path":"/home/user/project/src/main.py","line":10,"limit":50}}
```

```json
{"jsonrpc":"2.0","id":3,"result":{"content":"def hello_world():\n    print('Hello, world!')\n"}}
```

`sessionId` / `path` **required**；`line`（1-based 起始行）、`limit`（最大行数）可选。

**`fs/write_text_file` 请求**

```json
{"jsonrpc":"2.0","id":4,"method":"fs/write_text_file","params":{
  "sessionId":"sess_abc123def456","path":"/home/user/project/config.json",
  "content":"{\n  \"debug\": true,\n  \"version\": \"1.0.0\"\n}"}}
```

原文："**The Client MUST create the file if it doesn't exist.**"；成功返回空结果 `{}`。

### 4.7 终端能力：terminal/*

**能力声明**

```json
{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":1,
  "clientCapabilities":{"terminal":true}}}
```

若 `terminal` 为 `false` 或缺省，Agent **MUST NOT** 调用任何 terminal 方法。

**`terminal/create` 请求 → 结果**

```json
{"jsonrpc":"2.0","id":5,"method":"terminal/create","params":{
  "sessionId":"sess_abc123def456","command":"npm","args":["test","--coverage"],
  "env":[{"name":"NODE_ENV","value":"test"}],
  "cwd":"/home/user/project","outputByteLimit":1048576}}
```

```json
{"jsonrpc":"2.0","id":5,"result":{"terminalId":"term_xyz789"}}
```

`terminal/create` **立即返回**（命令在后台跑）。`command` **required**；`args` / `env` / `cwd`（绝对路径）/ `outputByteLimit` 可选；输出超过 `outputByteLimit` 时**从输出开头截断**，且必须截在字符边界。

**`terminal/output` 响应**

```json
{"jsonrpc":"2.0","id":6,"result":{"output":"Running tests...\n✓ All tests passed (42 total)\n",
 "truncated":false,"exitStatus":{"exitCode":0,"signal":null}}}
```

- `terminal/wait_for_exit` → `{"exitCode":0,"signal":null}`（`exitCode` 可为 `null`）。
- `terminal/kill`：终止命令但终端仍有效（可继续 `terminal/output` / `terminal/wait_for_exit`）。
- `terminal/release`：杀掉仍在运行的命令并释放资源；释放后 `terminalId` 对所有 `terminal/*` 失效。原文 NOTE："The Agent **MUST** release the terminal using `terminal/release` when it's no longer needed."

`terminal/output` / `wait_for_exit` / `kill` / `release` 的参数均为 `{sessionId, terminalId}`。工具调用内嵌终端：

```json
{"type":"terminal","terminalId":"term_xyz789"}
```

超时构造法（原文 5 步）：`terminal/create` → 起计时器 → 并发等待计时器或 `terminal/wait_for_exit` → 超时则 `terminal/kill` + `terminal/output` → `terminal/release`。

### 4.8 取消语义：session/cancel 与 $/cancel_request

**`session/cancel` 通知（无 id）**

```json
{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"sess_abc123def456"}}
```

规则（`/protocol/v1/prompt-turn#cancellation`）：

- Client **MAY** 随时取消；**SHOULD** 一发出就把本轮所有未完成 tool call 抢先标记为 `cancelled`。
- **Client MUST 对所有挂起的 `session/request_permission` 回以 `cancelled` outcome。**
- Agent **SHOULD** 尽快停止所有 LLM 请求与工具调用；"After all ongoing operations have been successfully aborted and pending updates have been sent, the Agent **MUST** respond to the original `session/prompt` request with the `cancelled` stop reason."
- 警告：底层库中止时常抛异常，Agent **MUST** 捕获并返回语义化的 `cancelled` stopReason（"cancellations … aren't considered errors"）。
- Agent **MAY** 在收到 cancel 后继续发 `session/update`，但 **MUST** 在回应 `session/prompt` 之前完成；Client **SHOULD** 仍接受这些更新。

**协议级 `$/cancel_request` 与 `-32800`**（`/protocol/v1/cancellation`）：通用 `$/cancel_request` 通知带 `requestId`；被取消方 **MUST** 回正常响应（如 `cancelled` stop reason / `cancelled` outcome）或错误码 `-32800`（Request cancelled）。内部取消（用户关 IDE、超时、上下文耗尽）**SHOULD** 用同样的 `-32800`。

**取消级联示例（cancellation 页原文时序）**：`session/prompt` in progress → Agent 并发发 `terminal/create`(id=2) 与 `session/request_permission`(id=3) → Client 发 `session/cancel`（并回 id=3 outcome=cancelled）→ [opt] Agent 发 `$/cancel_request`(requestId=2) → Client 回 id=2 错误 `-32800 "Request cancelled"` → Agent 回 id=1 `stopReason:"cancelled"`。原文强调该传播是可选的："Independently, the Client MUST answer pending permission requests with the `cancelled` outcome when it sends `session/cancel`… It does not wait for `$/cancel_request`."

### 4.9 生命周期四步与 prompt turn 时序

`/protocol/v1/overview#message-flow` 原文把一次会话分成几步：

| 步骤 | 内容 |
|---|---|
| 1. Initialization | Client → Agent `initialize`；若需要认证，Client 完成广告的认证流程（`authenticate` 请求，或 terminal 方式重新拉起并重连） |
| 2. Session Setup（二选一 / 多选多） | Client → Agent `session/new`（新建）或 `session/load`（恢复，需 `loadSession`）；另有 `session/resume`（不回放）与 `session/close` |
| 3. Prompt Turn | Client → Agent `session/prompt`（请求）；Agent → Client `session/update` 通知（流式内容、状态）；Agent → Client 按需发文件操作 / 权限**请求**；Client → Agent `session/cancel`（通知）中断；本轮以 `session/prompt` 的 result（`stopReason`）结束 |
| 4. 结束 | prompt turn 返回 `stopReason`；会话可继续下一轮、`session/close` 关闭、或关闭 stdin 结束子进程 |

**握手序列（initialization 页 mermaid 原文顺序）**：Connection established → `initialize` →（Agent 内部协商版本与能力）→ initialize response → Ready for session setup。

**session setup 序列（session-setup 页 mermaid 原文顺序）**：`session/new` → Agent 建上下文、连 MCP → response(sessionId)；或 `session/load` → 复原上下文、连 MCP → 逐个 `session/update` 回放 → response；或 `session/resume` → 复原、连 MCP → response（无回放）。

**prompt turn 时序（prompt-turn 页 mermaid 原文顺序）**：

```mermaid
sequenceDiagram
    participant C as Client (Zed)
    participant A as Agent (adapter)
    C->>A: session/prompt（user message）
    A-->>C: session/update（plan）
    A-->>C: session/update（agent_message_chunk）
    opt 需要工具
        A-->>C: session/update（tool_call）
        A->>C: session/request_permission（请求）
        C-->>A: Permission response
        A-->>C: session/update（tool_call status: in_progress）
        Note over A: 执行工具
        A-->>C: session/update（tool_call status: completed）
        Note over A: 结果回 LLM
    end
    opt 若取消
        C->>A: session/cancel
        Note over A: Agent 中止
        A-->>C: session/prompt response (cancelled)
    end
    A-->>C: session/prompt response（stopReason）
```

（时序为原文 mermaid 的等价转写；第 6 章会把这个 loop 展开成逐条 JSON-RPC 报文。）

---

## 5. Zed 编辑器如何通过 ACP 与 agent 交互

### 5.1 Zed 的角色与责任边界

`https://zed.dev/docs/ai/external-agents`（Markdown 原文 `external-agents.md`）的定义：

> External Agents are agents that integrate with Zed through the Agent Client Protocol (ACP). Zed hosts the thread in the Agent Panel and Threads Sidebar, while the External Agent usually owns its own runtime, auth, model selection, tools, and native configuration.

> External Agents run through their own process and provider relationship. Billing, legal terms, retention, and data handling are between you and the agent provider. Zed does not charge for External Agents.

要点：

- Zed 是 **Client** 角色，只负责 Agent Panel / Threads Sidebar 里的线程界面；External Agent 自己拥有**运行时、认证、模型选择、工具与原生配置**。
- **Zed 不计费**；billing、法律条款、数据留存都发生在用户与 agent provider 之间。
- 与 **Terminal Threads** 区分：Terminal Threads 用于直接在 terminal-backed thread 中运行 CLI / TUI。`agents.md` 把线程分成 **Zed Agent / External Agent / Terminal Threads** 三种类型。

### 5.2 进程模型：adapter 是 Zed 的子进程

Zed 把 adapter（或原生 ACP agent）作为**子进程**拉起，走 **stdio**：Zed 把每条 JSON-RPC 消息写成一行（`\n` 结尾）写到子进程 stdin，从它的 stdout 按行读取；子进程的 stderr 可写日志（见 1.4 的分帧与 stdout 洁净约定）。`agent_servers` 里的 `command` / `args` 就是拉起的命令行，`env` 注入环境变量。

当 agent 是「非 ACP 的 CLI」（如 Claude Code、Codex CLI）时，中间多一层 adapter：adapter 是对 Zed 说话的 ACP Agent，对内包装原始 Agent 的 SDK（见 2.2 的 Zed 博客原文）。Python SDK 文档给出的 Zed 配置示例也体现了这种「Zed 拉起一个命令」的模型：

```json
{
  "agent_servers": {
    "Echo Agent (Python)": {
      "type": "custom",
      "command": "uv",
      "args": ["run", "/abs/path/to/python-sdk/examples/echo_agent.py"]
    }
  }
}
```

### 5.3 agent_servers 配置

**原文示例 1：Custom Agent**（`external-agents.md` · Custom Agents，`all-settings.md` 同款）：

```json
{
  "agent_servers": {
    "my-agent": {
      "type": "custom",
      "command": "node",
      "args": ["~/projects/agent/index.js", "--acp"],
      "env": {}
    }
  }
}
```

**原文示例 2：Poolside**（`external-agents.md` · Poolside）：

```json
{
  "agent_servers": {
    "Poolside": {
      "command": "pool",
      "args": ["acp"],
      "type": "custom"
    }
  }
}
```

**All Settings → Agent Servers 原文**（`https://zed.dev/docs/reference/all-settings.md#agent-servers`）：

> - Description: External agents available in the Agent Panel, keyed by agent ID.
> - Setting: `agent_servers`
> - Default: `{}`
>
> Adding a custom agent from the **External Agents** page in Agent Settings writes an entry here.
> A custom agent runs a command that speaks the Agent Client Protocol (ACP):
>
> ```json
> {
>   "agent_servers": {
>     "my-agent": {
>       "type": "custom",
>       "command": "node",
>       "args": ["~/projects/agent/index.js", "--acp"],
>       "env": {}
>     }
>   }
> }
> ```
>
> Agents installed from the ACP Registry use `"type": "registry"` and accept only `env` overrides in place of `command` and `args`.
> Both types also accept:
>
> - `default_mode`: Mode that new threads start in, for agents that support modes.
> - `default_config_options`: Default values for the agent's session options, keyed by option ID.
> - `favorite_config_option_values`: Favorited values for the agent's session options, keyed by option ID.

字段表：

| 字段 | 适用 | 说明 |
|---|---|---|
| `type` | 两者 | `"custom"` 或 `"registry"`（源码另有 `extension` 别名用于迁移） |
| `command` | 仅 custom | 可执行文件路径 |
| `args` | 仅 custom | 命令行参数数组 |
| `env` | 两者 | 环境变量；**registry 仅支持 `env` 覆盖** |
| `default_mode` | 两者 | 新线程默认 mode，仅当 agent 支持 modes |
| `default_config_options` | 两者 | session options 的默认值，按 option ID → `String` 或 `Boolean` |
| `favorite_config_option_values` | 两者 | session options 的收藏值，按 option ID → value ID 列表 |

源码佐证：Zed 仓库 `crates/settings_content/src/agent.rs` 的 `CustomAgentServerSettings`：

```rust
#[serde(tag = "type", rename_all = "snake_case")]
pub enum CustomAgentServerSettings {
    Custom {
        #[serde(rename = "command")]
        path: PathBuf,
        args: Vec<String>,
        env: HashMap<String, String>,
        default_mode: Option<String>,
        default_config_options: HashMap<String, AgentConfigOptionValue>,
        favorite_config_option_values: HashMap<String, Vec<String>>,
    },
    // Used for the ACP extension migration
    #[serde(alias = "extension")]
    Registry {
        env: HashMap<String, String>,
        default_mode: Option<String>,
        default_config_options: HashMap<String, AgentConfigOptionValue>,
        favorite_config_option_values: HashMap<String, Vec<String>>,
    },
}
```

没有独立的 `favorite` 布尔字段；文档里的 `favorite` 实际对应 `favorite_config_option_values`。

### 5.4 从 UI 到协议：用户会碰到的每一个入口

| 入口 | 原文 / 说明 |
|---|---|
| **安装（Registry）** | "Open the registry with `zed: acp registry`, or open **Agent Settings** with `agent: open settings`, go to the **External Agents** page, click `Add Agent`, and choose `Install from Registry`." 装完 agent 出现在 new-thread 菜单里 |
| **安装（自定义）** | Agent Settings → **External Agents** → `Add Agent` → `Add Custom Agent`；Zed 打开 settings 文件并写入一个 `agent_servers` 条目 |
| **删除** | Agent Settings → External Agents → 点击 agent 旁的垃圾桶图标（tooltip：`Remove Registry Agent` / `Remove Custom Agent`）。**只移除 `agent_servers` 条目**，不卸载 agent 自己的工具也不登出 provider；下载的包可能留在磁盘 |
| **新建线程** | `cmd-n\|ctrl-n`，或空态左上角 agent selector / 面板工具栏右上 `+` 图标打开 "New Thread…" 菜单（`cmd-alt-shift-n\|ctrl-alt-shift-n`）；菜单里可选 **Zed Agent** 或任一已装 External Agent，或 **Terminal**。`agent: new external agent thread` 用指定的 External Agent id 新建线程（可为不同 agent 绑 keybinding） |
| **Agent Panel 入口** | Command Palette 的 `agent: new thread`，或状态栏 ✨ 图标 |
| **@-mention 上下文** | "Add context by typing `@` in the message editor. You can mention files, directories, symbols, previous threads, skills, diagnostics, branch diffs, and URLs to fetch." 从 buffer 复制多行代码选区时自动格式化为带文件上下文的 @-mentions；`cmd->\|ctrl->`、`agent: add selection to thread` 或 `+` 菜单的 "Selection" 也可加入上下文；图片可 @-mention 或拖拽 |
| **权限弹窗** | "When the agent requests permission, you'll see in the thread view a tool card with a menu that includes: **Allow once** / **Deny once** — One-time decision；**Always for \<tool\>** — Sets a tool-level default to allow or deny；**Always for \<pattern\>** — Adds an `always_allow` or `always_deny` pattern (when a safe pattern can be extracted)"。选 "Always for \<tool\>" 会写 `tools.\<tool\>.default`；pattern 能安全提取时选 "Always for \<pattern\>" 会为那个输入加 `always_allow` / `always_deny` 规则；**MCP 工具只支持 tool 级选项**。文档按钮文案是 Allow once / Deny once 与 Always for \<tool\> / Always for \<pattern\>，没有单写 "reject" |
| **Agent Options** | "When an agent offers model selection, mode, thinking effort, or a Fast Mode toggle, those controls appear in the message composer. Open **Agent Options** for the agent's other settings." |
| **slash commands** | 文档只出现例子——**Claude Agent 线程中运行 `/login`**；未给出通用 slash command 支持列表。协议上 slash commands 没有独立方法（见第 3 章） |
| **MCP 转发** | "Zed-configured MCP servers may be forwarded to External Agents over ACP. External Agents may also read their own native MCP configuration." |
| **线程历史导入** | "Zed connects to each selected agent over ACP and adds sessions that are not already in your history. Imported threads are archived entries; open one to restore it and continue where you left off." |
| **认证（各 agent 差异）** | Claude Agent：线程里跑 `/login`；Codex：用 Codex thread 自带的 login / logout flow；Gemini CLI：若进程有 `GEMINI_API_KEY` / `GOOGLE_AI_API_KEY` 则使用，否则 Zed 会把 Zed Google AI provider 的 API key 作为 `GEMINI_API_KEY` 传入 |

Common Agents（原文）：

> Common External Agents include: **Claude, Codex, OpenCode, Copilot, Cursor, Pi Coding Agent**
> This list is curated, not exhaustive. Open the ACP Registry in Zed for the current list of available agents.

当前文档对 Claude Agent / Codex / Gemini CLI / OpenCode / Copilot / Cursor / Pi 都**没有**给出命令行或 `npx` 启动示例，统一说 **Install ... from the ACP Registry**。唯一给出启动命令的是 Poolside：`pool acp setup --editor zed`，以及手动配置里的 `"command": "pool"`、`"args": ["acp"]`。

### 5.5 限制与边界

- **Steering 仅 Zed Agent**："Steering is only available for the Zed Agent, since Zed can't detect turn boundaries for external agents."
- **部分 Agent Panel 功能依赖 agent 集成**："some Agent Panel features may not be available for every External Agent. Restoring threads from history, token usage display, and similar features depend on the agent integration."
- **External Agent 的模型选择 / 代理设置与 Zed Agent profiles、Zed Skills 等不共享**（Configuration Boundaries）。
- **文档缺口**：没有 ACP 特性支持矩阵；`session modes` 只通过 `default_mode` 间接出现；`plan` 没有说明；`terminal` 作为 ACP 特性未出现（Terminal Threads 是另一条路径）。
- **Registry agent 的「更新」**：文档没有专门说明；只有 ACP Registry 博客说 Zed 内置 registry support，"always have the latest version of their favorite agents available"。
- **没有 `/agent` slash 命令**（`agent-panel.md` 中未出现）。
- **`MCP logs` 命令未找到**；可确认的调试命令是 `dev: open acp logs`。

### 5.6 调试

> Use `dev: open acp logs` from the Command Palette to inspect messages between Zed and an External Agent.
> Include ACP logs when reporting issues with External Agents.

`all-actions.md` 确认的 keymap 名：`dev: open acp logs`（`dev::OpenAcpLogs`）、`zed: acp registry`（`zed::AcpRegistry`，"Opens the ACP registry."）、`agent: new external agent thread`（`agent::NewExternalAgentThread`）、`agent: open settings`（`agent::OpenSettings`）。

`agent-panel.md` 的 Errors and Debugging 另有：

> open the thread as Markdown with `agent: open active thread as markdown`

### 5.7 claude-agent-acp 的具体事实

- npm 包名 `@agentclientprotocol/claude-agent-acp`；README 的安装命令为 **`npm install @agentclientprotocol/claude-agent-acp@preview`**（预览通道）。
- 旧包 `@zed-industries/claude-code-acp` 已改名：npm latest（0.16.2）的 `deprecated` 字段为 `This package has been renamed to @agentclientprotocol/claude-agent-acp. Please migrate to continue receiving updates.`，bin 名 `claude-code-acp`。
- standalone 可执行文件（executables）包含**两个文件**：`claude-agent-acp` 与 `claude`；也能用 `npm install --omit=optional ...` 加 **`CLAUDE_CODE_EXECUTABLE`** 复用已安装的 Claude Code。
- **`CLAUDE_AGENT_ACP_PROTOCOL=v1|v2|auto`** 限制协议版本；`auto` 默认同时服务 v1 与 v2（在 `initialize` 里协商，见 8.5）。
- **认证**：terminal auth 方法 `claude-ai-login`（`--cli auth login --claudeai`）与 `console-login`（`--cli auth login --console`）；远程环境用 `claude /login`（`src/auth-methods.ts`）。
- **env 变量**在 `src/providers.ts` 组装：`ANTHROPIC_API_KEY`、`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_BASE_URL`、`ANTHROPIC_CUSTOM_HEADERS`、`ANTHROPIC_BEDROCK_REGION_PREFIX` 等；`CLAUDE_MODEL_CONFIG` 见 `docs/model-configuration.md`。
- Registry 条目 `claude-acp`：name `Claude Agent`、v0.119.2、`"ACP wrapper for Anthropic's Claude"`、authors `["Anthropic","Zed Industries","JetBrains"]`、`license: "proprietary"`、`distribution.npx.package: "@agentclientprotocol/claude-agent-acp@0.119.2"`。
- 线程导入：Zed 的导入流程使用 `session/list` 拉取 agents 侧的会话元数据，打开归档线程时再走 `load_session`（确切调用点在本次材料中未逐文件定位，见第 10 章）。

**材料未取证**：claude-agent-acp 内部「Claude 工具名 → ACP `tool_call.kind` 枚举」的映射表细节，本次只到 README / 源码文件级线索，没有逐条映射证据。

---

## 6. 端到端示例：在 Zed 里对 agent 说「帮我检查 main.py 有没有问题」

**重要声明**：本章的 16 条报文是按第 4 章**原文 JSON 的结构**（字段名、`kind` / `status` 枚举、content 的 `type` 判别式）**组装的示意**，不是某次真实抓包。`id`、`sessionId`、路径、文本内容等取值是为场景服务的示意值；协议结构全部来自第 4 章的原文。

场景：用户在 `/Users/demo/project` 打开 Zed，已按 5.3 的 `agent_servers` 配好 `my-agent`，新建线程并向它提问「帮我检查 main.py 有没有问题」（main.py 通过 @-mention 放进上下文）。

### 6.1 第 0 步：配置与进程启动

Zed `settings.json`（照 5.3 的 Custom Agent 原文结构）：

```json
{
  "agent_servers": {
    "my-agent": {
      "type": "custom",
      "command": "node",
      "args": ["~/projects/agent/index.js", "--acp"],
      "env": {}
    }
  }
}
```

等价命令行（Zed 作为 Client 拉起子进程）：

```bash
node ~/projects/agent/index.js --acp
```

之后双方按 1.4 的 stdio 约定通信：每行一条 JSON-RPC 消息（`\n` 分帧、不得有嵌入换行），Agent 的 stdout 只允许合法的 ACP 消息，日志走 stderr。

### 6.2 逐条报文流

**① Zed → Agent · `initialize` 请求（`id: 0`）**

```json
{
  "jsonrpc": "2.0",
  "id": 0,
  "method": "initialize",
  "params": {
    "protocolVersion": 1,
    "clientCapabilities": {
      "auth": { "terminal": true },
      "fs": { "readTextFile": true, "writeTextFile": true },
      "terminal": true
    },
    "clientInfo": { "name": "zed", "title": "Zed", "version": "1.0.0" }
  }
}
```

**② Agent → Zed · `initialize` 响应（`id: 0`）**

```json
{
  "jsonrpc": "2.0",
  "id": 0,
  "result": {
    "protocolVersion": 1,
    "agentCapabilities": {
      "loadSession": true,
      "promptCapabilities": { "image": true, "audio": true, "embeddedContext": true },
      "mcpCapabilities": { "http": true, "sse": true }
    },
    "agentInfo": { "name": "my-agent", "title": "My Agent", "version": "1.0.0" },
    "authMethods": []
  }
}
```

双方 `protocolVersion` 都是 1（4.2：Agent 支持请求版本则回同值），进入 session setup。

**③ Zed → Agent · `session/new` 请求（`id: 1`）**

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "session/new",
  "params": {
    "cwd": "/Users/demo/project",
    "mcpServers": [
      { "name": "filesystem", "command": "/path/to/mcp-server", "args": ["--stdio"], "env": [] }
    ]
  }
}
```

`cwd` 必须是绝对路径（4.3）。

**④ Agent → Zed · `session/new` 响应（`id: 1`）**

```json
{ "jsonrpc": "2.0", "id": 1, "result": { "sessionId": "sess_abc123def456" } }
```

**⑤ Zed → Agent · `session/prompt` 请求（`id: 2`）**

```json
{
  "jsonrpc": "2.0",
  "id": 2,
  "method": "session/prompt",
  "params": {
    "sessionId": "sess_abc123def456",
    "prompt": [
      { "type": "text", "text": "帮我检查 main.py 有没有问题" },
      {
        "type": "resource",
        "resource": {
          "uri": "file:///Users/demo/project/main.py",
          "mimeType": "text/x-python",
          "text": "def process_data(items):\n    for item in items:\n        print(item)"
        }
      }
    ]
  }
}
```

`text` 是用户输入；`resource` 是 @-mention 带来的 embedded context（Client 已在 ① 声明 `embeddedContext`）。

**⑥ Agent → Zed · `session/update`：`plan`（通知）**

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"plan","entries":[
    {"content":"Check for syntax errors","priority":"high","status":"pending"},
    {"content":"Identify potential type issues","priority":"medium","status":"pending"},
    {"content":"Review error handling patterns","priority":"medium","status":"pending"},
    {"content":"Suggest improvements","priority":"low","status":"pending"}]}}}
```

（与 4.4 的 `plan` 原文 JSON 一致。）

**⑦ Agent → Zed · `session/update`：`agent_message_chunk`（通知）**

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"agent_message_chunk","messageId":"msg_agent_c42b9",
  "content":{"type":"text","text":"I'll analyze your code for potential issues. Let me examine it..."}}}}
```

**⑧ Agent → Zed · `session/update`：`tool_call`（通知，`kind: "read"`、`status: "pending"`）**

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"tool_call","toolCallId":"call_001","title":"Reading main.py","kind":"read","status":"pending"}}}
```

`kind` 取 4.4 的枚举 `read|edit|delete|move|search|execute|think|fetch|switch_mode|other` 中的 `read`；`status` 取 `pending|in_progress|completed|failed` 中的 `pending`。

**⑨ Agent → Zed · `session/request_permission` 请求（`id: 3`）**

```json
{
  "jsonrpc": "2.0",
  "id": 3,
  "method": "session/request_permission",
  "params": {
    "sessionId": "sess_abc123def456",
    "toolCall": { "toolCallId": "call_001" },
    "options": [
      { "optionId": "allow-once", "name": "Allow once", "kind": "allow_once" },
      { "optionId": "reject-once", "name": "Reject", "kind": "reject_once" }
    ]
  }
}
```

Zed 会把它渲染成 thread view 里的权限弹窗（5.4：Allow once / Deny once / Always for …）。

**⑩ Zed → Agent · `session/request_permission` 响应（`id: 3`，用户选 allow-once）**

```json
{ "jsonrpc": "2.0", "id": 3, "result": { "outcome": { "outcome": "selected", "optionId": "allow-once" } } }
```

**⑪ Agent → Zed · `fs/read_text_file` 请求（`id: 4`）**

```json
{"jsonrpc":"2.0","id":4,"method":"fs/read_text_file","params":{
  "sessionId":"sess_abc123def456","path":"/Users/demo/project/main.py","line":1,"limit":200}}
```

`line`（1-based 起始行）与 `limit`（最大行数）是可选的，这里两个都给了。

**⑫ Zed → Agent · `fs/read_text_file` 响应（`id: 4`）**

```json
{"jsonrpc":"2.0","id":4,"result":{"content":"def process_data(items):\n    for item in items:\n        print(item)\n"}}
```

**⑬ Agent → Zed · `session/update`：`tool_call_update`（`status: "in_progress"`）**

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"tool_call_update","toolCallId":"call_001","status":"in_progress"}}}
```

**⑭ Agent → Zed · `session/update`：`tool_call_update`（`status: "completed"` + content）**

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"tool_call_update","toolCallId":"call_001","status":"completed",
  "content":[{"type":"content","content":{"type":"text","text":"Read main.py: 3 lines, no syntax errors found."}}]}}}
```

**⑮ Agent → Zed · `session/update`：`agent_message_chunk`（结论）**

```json
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess_abc123def456","update":{
  "sessionUpdate":"agent_message_chunk","messageId":"msg_agent_c42b9",
  "content":{"type":"text","text":"main.py 检查完了：没有语法错误，处理逻辑正常。"}}}}
```

**⑯ Agent → Zed · `session/prompt` 响应（`id: 2`）**

```json
{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}
```

### 6.3 报文流一览

| 编号 | 方向 | 报文 | 类型 |
|---|---|---|---|
| ① | Zed → Agent | `initialize` | 请求（id 0） |
| ② | Agent → Zed | `initialize` 响应（protocolVersion / agentCapabilities） | 响应（id 0） |
| ③ | Zed → Agent | `session/new`（cwd、mcpServers） | 请求（id 1） |
| ④ | Agent → Zed | `session/new` 响应 `{sessionId}` | 响应（id 1） |
| ⑤ | Zed → Agent | `session/prompt`（text + resource） | 请求（id 2） |
| ⑥ | Agent → Zed | `session/update`：`plan` | 通知 |
| ⑦ | Agent → Zed | `session/update`：`agent_message_chunk` | 通知 |
| ⑧ | Agent → Zed | `session/update`：`tool_call`（pending） | 通知 |
| ⑨ | Agent → Zed | `session/request_permission` | 请求（id 3） |
| ⑩ | Zed → Agent | `session/request_permission` 响应（selected） | 响应（id 3） |
| ⑪ | Agent → Zed | `fs/read_text_file` | 请求（id 4） |
| ⑫ | Zed → Agent | `fs/read_text_file` 响应 `{content}` | 响应（id 4） |
| ⑬ | Agent → Zed | `session/update`：`tool_call_update`（in_progress） | 通知 |
| ⑭ | Agent → Zed | `session/update`：`tool_call_update`（completed + content） | 通知 |
| ⑮ | Agent → Zed | `session/update`：`agent_message_chunk`（结论） | 通知 |
| ⑯ | Agent → Zed | `session/prompt` 响应 `{stopReason}` | 响应（id 2） |

### 6.4 如果用户中途点了 Stop

假设用户在第 ⑧ 条之后、第 ⑩ 条之前按下 Stop，Zed 按 4.8 的约定走取消链路：

**⑰ Zed → Agent · `session/cancel` 通知**

```json
{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"sess_abc123def456"}}
```

**⑱ Zed → Agent · 挂起中的 `session/request_permission` 回 `cancelled`**（Client **MUST**）

```json
{ "jsonrpc": "2.0", "id": 3, "result": { "outcome": { "outcome": "cancelled" } } }
```

**可选：Agent 用 `$/cancel_request` 取消自己挂在 Client 上的请求**（假设此时另有 id=4 的请求在途；字段名 `requestId` 按 4.8 的文字，报文按结构组装）：

```json
{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":4}}
```

Client 回错误码 `-32800`（Request cancelled）：

```json
{"jsonrpc":"2.0","id":4,"error":{"code":-32800,"message":"Request cancelled"}}
```

**⑲ Agent → Zed · `session/prompt` 响应（`id: 2`）**

```json
{"jsonrpc":"2.0","id":2,"result":{"stopReason":"cancelled"}}
```

注意（4.8 原文）：Agent 必须捕获底层中止抛出的异常，并返回语义化的 `cancelled` stopReason——"cancellations … aren't considered errors"。

---

## 7. 写一个 ACP adapter（最小实现）

### 7.1 SDK 选择表

| 语言 | 包 | 安装命令（原文） |
|---|---|---|
| Kotlin | Maven `com.agentclientprotocol:acp:<version>` | `repositories { mavenCentral() }` + `dependencies { implementation("com.agentclientprotocol:acp:<version>") }` |
| Java | Maven `com.agentclientprotocol:acp-core`（+ `acp-json-jackson2` / `acp-json-jackson3`） | `<dependency><groupId>com.agentclientprotocol</groupId><artifactId>acp-core</artifactId><version>${acp.version}</version></dependency>` |
| Python | `agent-client-protocol`（PyPI） | `pip install agent-client-protocol`（uv: `uv add agent-client-protocol`） |
| Rust | crate `agent-client-protocol` | `cargo add agent-client-protocol --features stdio`（Agent 侧）/ `--features process`（Client 侧） |
| TypeScript | `@agentclientprotocol/sdk`（npm） | `npm install @agentclientprotocol/sdk` |

Go 没有官方 SDK，社区库见 2.5（`coder/acp-go-sdk` 等 7 个）。

### 7.2 TypeScript 最小示例

5 个官方库页面正文都**没有**给出实现类示例，这一段来自它们链接的示例仓库：`https://github.com/agentclientprotocol/typescript-sdk/blob/main/src/examples/agent.ts`（原文，含省略号）。

```ts
import * as acp from "../v1/stable/acp.js";
...
class ExampleAgent {
  private sessions: Map<string, AgentSession>;
  constructor() { this.sessions = new Map(); }

  async initialize(_params: acp.InitializeRequest): Promise<acp.InitializeResponse> {
    return { protocolVersion: acp.PROTOCOL_VERSION, agentCapabilities: { loadSession: false } };
  }
  async newSession(params: acp.NewSessionRequest): Promise<acp.NewSessionResponse> {
    if (!isAbsolute(params.cwd)) { throw acp.RequestError.invalidParams({ cwd: params.cwd }, `cwd must be an absolute path: ${params.cwd}`); }
    const sessionId = ...;
    this.sessions.set(sessionId, { pendingPrompt: null });
    return { sessionId };
  }
  async prompt(params: acp.PromptRequest, cx: acp.AgentContext): Promise<acp.PromptResponse> {
    const session = this.sessions.get(params.sessionId);
    if (!session) { throw acp.RequestError.sessionNotFound(params.sessionId); }
    session.pendingPrompt?.abort();
    const pendingPrompt = new AbortController();
    session.pendingPrompt = pendingPrompt;
    ...
    if (pendingPrompt.signal.aborted) { return { stopReason: "cancelled" }; }
    session.pendingPrompt = null;
    return { stopReason: "end_turn" };
  }
  async cancel(params: acp.CancelNotification): Promise<void> {
    this.sessions.get(params.sessionId)?.pendingPrompt?.abort();
  }
}

const input = Writable.toWeb(process.stdout);
const output = Readable.toWeb(process.stdin) as ReadableStream<Uint8Array>;

const stream = acp.ndJsonStream(input, output);
const agent = new ExampleAgent();

acp
  .agent({ name: "example-agent" })
  .onRequest("initialize", (ctx) => agent.initialize(ctx.params))
  .onRequest("session/new", (ctx) => agent.newSession(ctx.params))
  .onRequest("authenticate", (ctx) => agent.authenticate(ctx.params))
  .onRequest("session/set_mode", (ctx) => agent.setSessionMode(ctx.params))
  .onRequest("session/prompt", (ctx) => agent.prompt(ctx.params, ctx.client))
  .onNotification("session/cancel", (ctx) => agent.cancel(ctx.params))
  .connect(stream);
```

几个要点呼应第 4 章：

- `initialize` 返回 `protocolVersion: acp.PROTOCOL_VERSION` + `agentCapabilities`（示例里 `loadSession: false`）。
- `newSession` 校验 `cwd` 必须绝对路径，否则 `throw acp.RequestError.invalidParams(...)`——正对应 4.3 的 MUST。
- `prompt` 用 `AbortController` 记「本轮」；被 `cancel` 中止后返回 `{ stopReason: "cancelled" }`——正对应 4.8 的「MUST 捕获异常并返回 cancelled」。
- 入口是函数 `acp.agent({ name })` + `onRequest(...)` / `onNotification(...)` + `connect(stream)`，流来自 `acp.ndJsonStream(stdout, stdin)`（NDJSON，即 1.4 的 `\n` 分帧）。
- 发 `session/update` 的写法（artifact 页文本示例）：`cx.notify(acp.methods.client.session.update, { sessionId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "…" } } })`。

### 7.3 Python 最小示例：StatusAgent

来自 Python SDK quickstart（`https://agentclientprotocol.github.io/python-sdk/quickstart/`，原文）：

```python
import asyncio
from typing import Any
from uuid import uuid4

from acp import PROTOCOL_VERSION, Agent, InitializeResponse, NewSessionResponse, PromptResponse, run_agent
from acp.interfaces import Client
from acp.schema import AgentMessageChunk, TextContentBlock, ToolCallProgress, ToolCallStart


class StatusAgent(Agent):
    def on_connect(self, conn: Client) -> None:
        self._conn = conn

    async def initialize(self, protocol_version: int, **kwargs: Any) -> InitializeResponse:
        return InitializeResponse(protocol_version=PROTOCOL_VERSION)

    async def new_session(self, cwd: str, **kwargs: Any) -> NewSessionResponse:
        return NewSessionResponse(session_id=uuid4().hex)

    async def prompt(self, session_id: str, prompt: list[Any], **kwargs: Any) -> PromptResponse:
        await self._conn.session_update(
            session_id=session_id,
            update=ToolCallStart(tool_call_id="call-1", title="Inspect workspace", kind="read", status="in_progress"),
        )
        await self._conn.session_update(
            session_id=session_id,
            update=ToolCallProgress(tool_call_id="call-1", status="completed"),
        )
        await self._conn.session_update(
            session_id=session_id,
            update=AgentMessageChunk(content=TextContentBlock(text="Workspace check complete.")),
        )
        return PromptResponse(stop_reason="end_turn")


if __name__ == "__main__":
    asyncio.run(run_agent(StatusAgent()))
```

这个最小实现演示的正是 4.4 的三种 `session/update`：`tool_call` → `tool_call_update` → `agent_message_chunk`，然后以 `stop_reason="end_turn"` 结束。

### 7.4 Rust 最小示例：simple_agent.rs

`https://github.com/agentclientprotocol/rust-sdk/blob/main/src/agent-client-protocol/examples/simple_agent.rs`（全文原文）：

```rust
//! A minimal ACP v1 agent that answers `initialize` requests over stdio.

use agent_client_protocol::v1::schema::{AgentCapabilities, InitializeRequest, InitializeResponse};
use agent_client_protocol::{Agent, Result, Stdio};

#[tokio::main]
async fn main() -> Result<()> {
    Agent
        .v1()
        .name("my-agent") // for debugging
        .on_receive_request(
            async move |initialize: InitializeRequest, responder, _connection| {
                // Respond to initialize successfully
                responder.respond(
                    InitializeResponse::new(initialize.protocol_version)
                        .agent_capabilities(AgentCapabilities::new()),
                )
            },
            agent_client_protocol::on_receive_request!(),
        )
        .connect_to(Stdio::new())
        .await
}
```

### 7.5 在 Zed 里挂上自己的 adapter

把 5.3 的 `my-agent` 原文配置写进 Zed `settings.json`（或走 Agent Settings → External Agents → Add Agent → Add Custom Agent 让它替你写）：

```json
{
  "agent_servers": {
    "my-agent": {
      "type": "custom",
      "command": "node",
      "args": ["~/projects/agent/index.js", "--acp"],
      "env": {}
    }
  }
}
```

之后在 Agent Panel 的 new-thread 菜单里就能选到 `my-agent`（5.4）。Python SDK 页给出的 `Echo Agent (Python)` 配置（5.2）是同一模式的另一种写法（`command: uv` + `args: ["run", ".../echo_agent.py"]`）。

### 7.6 验收：ACP TCK

`agentclientprotocol/acp-tck`（`https://github.com/agentclientprotocol/acp-tck`）——Test Compatibility Kit，把 agent 作为 stdio 子进程拉起并跑协议要求检查。原文警告：

> The TCK is experimental and does not cover the full protocol.

此外 Registry 的 CI 会校验 `initialize` 返回的 `authMethods`（至少一个 `type: "agent"` 或 `type: "terminal"`），见 2.4。**TCK 的具体命令行与通过标准在本次材料中没有取证**（材料只给了仓库链接与上述定性描述）；v2 部分另提到「TCK 有 opt-in 的 v2 suite」。

---

## 8. v2 Preview 与双栈

### 8.1 v2 公告要点

`https://agentclientprotocol.com/announcements/acp-v2-preview`——**ACP v2 is available in Preview**，Published: **November 20, 2026**，作者 Ben Brandt（Zed Industries / ACP Lead Maintainer）。

- 状态："Today v2 moves to Preview."（四个月前发的 Draft；"Preview is the same stage our RFDs go through before we complete them… it is not frozen."）。期间有 17 个 alpha releases，Rust / TypeScript / Kotlin / Python SDK 都加了 v2 API。
- **v2 与 v1 的关系（原文）**：

> Agents can serve v2 to any Client that asks for it. Version negotiation still decides what each connection speaks, so a v1 Client sees no difference. Clients choose when to ask, and we suggest keeping that choice opt-in for your users while Preview feedback comes in.

- **如何同时服务 v1 / v2（原文）**：

> Adding v2 support still should not mean dropping v1. v1-only Agents and Clients will be common for some time. The Rust and TypeScript SDKs now have protocol routers that negotiate the version and send each connection to your v1 or v2 implementation, and the migration guide shows how to support both side by side.

- **v2 变更要点（自 Draft 以来）**：
  - prompt 生命周期补全：`session/prompt` 响应返回 `messageId`，**不再结束 turn**；完成由 `state_update` 的 idle 状态 + stopReason 表达；
  - background work：`background` 列表、`paused` 工具状态、`tool_call/cancel`、`terminal/cancel`；
  - subagents 进基线（`subagent_update`、child session）；
  - 重连：`replay_complete` / `idempotencyKey` / retry classes；
  - 更严格 wire format：不再有 JSON-RPC batch，request ID 不能 null，`-32601` / `-32002` / `-32600` 必须，**新增 `-32022`（版本不支持）**，`_meta` 改为 patch。
  - 同时在 v1 与 v2 稳定的 8 个特性：elicitation、terminal authentication、tool call names、session notices、session compaction、client-provided system prompts、plan operations、subagent sessions。
- **Preview 未包含**：remote transports（Streamable HTTP / WebSocket RFD）、prompts 的 steering / queueing。

### 8.2 SDK 打包位置差异

原文：

- "Rust has v2 behind the `unstable_protocol_v2` feature"；
- "TypeScript has it under `@agentclientprotocol/sdk/experimental/v2`"；
- "Kotlin and Python have v2 APIs too"；
- "SDK authors can generate from the v2 JSON schemas, published in the repository releases tagged `schema-v2.0.0-beta.N`."

Migration guide：稳定 v2 基线是 `schema/v2/schema.json`；`schema/v2/schema.unstable.json` 叠加 experimental；`protocolVersion: 2`。

TS SDK README 的入口表：

| 入口 | 说明 |
|---|---|
| `@agentclientprotocol/sdk` | Stable ACP v1（默认） |
| `@agentclientprotocol/sdk/unstable` | v1 + unstable |
| `@agentclientprotocol/sdk/experimental/v2` | ACP v2（Preview） |
| `@agentclientprotocol/sdk/experimental/v2/unstable` | v2 + unstable |

### 8.3 protocol router：v1 与 v2 双栈

migration 页 "Supporting v1 and v2 side by side" 原文：

> "Supporting both versions is the recommended path, not an edge case… keep two thin protocol layers behind shared application logic and select one after `initialize`."

> "For an Agent supporting both v1 and v2, a v1 request selects v1, a v2 request selects v2, and a request for a newer unsupported version selects v2."

> "These routers select a version-specific implementation and normalize initialization parameters for it. They do not translate later requests, notifications, or responses."

TypeScript（原文）：

```typescript
import * as v2 from "@agentclientprotocol/sdk/experimental/v2";

// v1Agent and v2Agent implement their respective protocol versions.
v2.agentProtocolRouter().withV1(v1Agent).withV2(v2Agent).connect(stream);
```

Rust（原文）：

```rust
use agent_client_protocol::Agent;

let agent = Agent
    .protocol_router()
    .with_v1(v1_agent)
    .with_v2(v2_agent);
```

其他：双版本示例 `typescript-sdk/src/examples/dual-version-agent.ts`；Rust v2 guide 的 `#version-routing` 段（`https://agentclientprotocol.github.io/rust-sdk/protocol-v2.html#version-routing`）。

迁移清单的大小写：prompt completion 语义、conversation updates、Client tools（v1 用 Client 的 fs / terminal API，v2 用 MCP servers）分别由版本专用 adapter 处理——原文："General-purpose v1↔v2 struct conversions cannot implement these lifecycle differences… Prefer adapters over blanket conversions."

### 8.4 v2-only 端点对 v1 请求回 -32022

v2-only 端点对 v1 请求返回 `-32022` + `data: { "requested": 1, "supported": [2] }`。

### 8.5 现成参考：claude / codex adapter 已同时服务 v1 + v2

原文："The Claude and Codex adapters both serve v2 next to v1."（claude-agent-acp repo、codex-acp repo）

claude-agent-acp README 进一步说明：

> a client that asks for protocol version 2 or later in initialize gets v2, and every other client gets v1

环境变量 `CLAUDE_AGENT_ACP_PROTOCOL`：`auto`（默认，服务两者）/ `v1` / `v2`；"v2 is served by the v2 agent in src/v2/, which runs straight on Claude Code instead of translating to v1."

---

## 9. 参考链接

### 9.1 ACP 官网

**Get Started / 治理 / 总览**

- https://agentclientprotocol.com/get-started/introduction
- https://agentclientprotocol.com/get-started/agents
- https://agentclientprotocol.com/get-started/registry
- https://agentclientprotocol.com/get-started/clients.md
- https://agentclientprotocol.com/community/governance
- https://agentclientprotocol.com/llms.txt
- https://agentclientprotocol.com/llms-full.txt

**Protocol v1（24 页）**

- https://agentclientprotocol.com/protocol/v1/overview
- https://agentclientprotocol.com/protocol/v1/initialization
- https://agentclientprotocol.com/protocol/v1/authentication
- https://agentclientprotocol.com/protocol/v1/session-setup
- https://agentclientprotocol.com/protocol/v1/session-list
- https://agentclientprotocol.com/protocol/v1/session-delete
- https://agentclientprotocol.com/protocol/v1/session-titles
- https://agentclientprotocol.com/protocol/v1/prompt-turn
- https://agentclientprotocol.com/protocol/v1/content
- https://agentclientprotocol.com/protocol/v1/tool-calls
- https://agentclientprotocol.com/protocol/v1/agent-plan
- https://agentclientprotocol.com/protocol/v1/elicitation
- https://agentclientprotocol.com/protocol/v1/file-system
- https://agentclientprotocol.com/protocol/v1/terminals
- https://agentclientprotocol.com/protocol/v1/session-config-options
- https://agentclientprotocol.com/protocol/v1/session-modes
- https://agentclientprotocol.com/protocol/v1/slash-commands
- https://agentclientprotocol.com/protocol/v1/subagents
- https://agentclientprotocol.com/protocol/v1/transports
- https://agentclientprotocol.com/protocol/v1/cancellation
- https://agentclientprotocol.com/protocol/v1/error
- https://agentclientprotocol.com/protocol/v1/extensibility
- https://agentclientprotocol.com/protocol/v1/security
- https://agentclientprotocol.com/protocol/v1/schema

**v2 / RFD / 公告**

- https://agentclientprotocol.com/protocol/v2/migration
- https://agentclientprotocol.com/announcements/acp-v2-preview
- https://agentclientprotocol.com/rfds/acp-agent-registry
- https://agentclientprotocol.com/rfds/token-usage
- https://agentclientprotocol.com/rfds/streamable-http-websocket-transport

**Libraries**

- https://agentclientprotocol.com/libraries/kotlin
- https://agentclientprotocol.com/libraries/java
- https://agentclientprotocol.com/libraries/python
- https://agentclientprotocol.com/libraries/rust
- https://agentclientprotocol.com/libraries/typescript
- https://agentclientprotocol.com/libraries/community
- https://agentclientprotocol.com/libraries/testing

### 9.2 Zed 文档与博客

**文档**

- https://zed.dev/docs/ai/external-agents
- https://zed.dev/docs/ai/external-agents.md
- https://zed.dev/docs/ai/agent-panel.md
- https://zed.dev/docs/ai/agent-settings.md
- https://zed.dev/docs/ai/tool-permissions.md
- https://zed.dev/docs/ai/agents.md
- https://zed.dev/docs/ai/by-company.md
- https://zed.dev/docs/ai/zed-agent.md
- https://zed.dev/docs/extensions/agent-servers.md
- https://zed.dev/docs/reference/all-settings.md#agent-servers
- https://zed.dev/docs/all-actions.md
- https://zed.dev/docs/llms.txt
- https://zed.dev/acp

**博客**

- https://zed.dev/blog/claude-code-via-acp （Claude Code: Now in Beta in Zed，Morgan Krey，2025-09-03）
- https://zed.dev/blog/acp-registry （The ACP Registry is Live，Ben Brandt，2026-01-28）

**Zed 源码（字段核对用）**

- https://raw.githubusercontent.com/zed-industries/zed/main/crates/settings_content/src/agent.rs
- https://raw.githubusercontent.com/zed-industries/zed/main/crates/project/src/agent_server_store.rs
- https://raw.githubusercontent.com/zed-industries/zed/main/assets/settings/default.json

### 9.3 SDK 与示例仓库

- https://github.com/agentclientprotocol/kotlin-sdk （sample：`samples/kotlin-acp-client-sample`）
- https://github.com/agentclientprotocol/java-sdk / https://github.com/markpollack/acp-java-tutorial
- https://github.com/agentclientprotocol/python-sdk / https://agentclientprotocol.github.io/python-sdk/ / https://agentclientprotocol.github.io/python-sdk/quickstart/
- https://github.com/agentclientprotocol/rust-sdk / https://crates.io/crates/agent-client-protocol / https://agentclientprotocol.github.io/rust-sdk/protocol-v2.html#version-routing
- https://github.com/agentclientprotocol/typescript-sdk / https://www.npmjs.com/package/@agentclientprotocol/sdk / https://agentclientprotocol.github.io/typescript-sdk / https://agentclientprotocol.github.io/typescript-sdk/functions/agent.html
- https://github.com/agentclientprotocol/typescript-sdk/blob/main/src/examples/agent.ts
- https://github.com/agentclientprotocol/typescript-sdk/tree/main/src/examples （含 `dual-version-agent.ts`）
- https://github.com/agentclientprotocol/rust-sdk/blob/main/src/agent-client-protocol/examples/simple_agent.rs
- https://github.com/agentclientprotocol/python-sdk/tree/main/examples
- https://github.com/google-gemini/gemini-cli/tree/main/packages/cli/src/acp （Gemini CLI 生产实现，TypeScript 示例仓库另推荐）
- https://github.com/agentclientprotocol/acp-tck

### 9.4 其他

- https://cdn.agentclientprotocol.com/registry/v1/latest/registry.json
- https://github.com/agentclientprotocol/registry
- https://raw.githubusercontent.com/agentclientprotocol/registry/main/agent.schema.json
- https://raw.githubusercontent.com/agentclientprotocol/registry/main/CONTRIBUTING.md
- https://github.com/agentclientprotocol/claude-agent-acp （原 https://github.com/zed-industries/claude-code-acp，302）
- https://raw.githubusercontent.com/agentclientprotocol/claude-agent-acp/main/README.md
- https://registry.npmjs.org/@zed-industries/claude-code-acp/latest
- https://github.com/agentclientprotocol/codex-acp
- https://github.com/svkozak/pi-acp

---

## 10. 材料缺口

以下内容本次材料**没有取证**（或只有线索、无原文证据），写作时未自行补全：

1. **claude-agent-acp 的 tool kind 映射**：claude-agent-acp 内部「Claude 工具名 → ACP `tool_call.kind` 枚举」的源码级映射表未逐条取证（只有 README / 文件级线索：`src/auth-methods.ts`、`src/providers.ts`、`src/v2/`、`docs/model-configuration.md`）。
2. **Zed 无 ACP 特性支持矩阵**：官方文档没有 matrix；`session modes` 只通过 `default_mode` 间接出现；`plan` 无说明；ACP `terminal` 未出现（Terminal Threads 是另一条路径）。
3. **Registry agent 的手动更新流程**：文档未说明；只有 ACP Registry 博客称会提供 latest version、CI 合并后版本每小时自动更新。
4. **`/agent` slash 命令未确认**：`agent-panel.md` 中没有它；文档出现的 slash 命令只有 Zed Agent 的 `/compact` 与 Claude Agent 的 `/login`。
5. **`MCP logs` 命令未找到**：可确认的调试命令只有 `dev: open acp logs`（`dev::OpenAcpLogs`）与 `agent: open active thread as markdown`。
6. **ACP TCK 的具体用法**：没有取证到命令行参数与通过标准，仅有仓库链接、「experimental 且不覆盖全协议」的描述，以及「v2 suite 是 opt-in」。
7. **Zed `load_session` 调用点**：打开归档线程（Imported thread）时调用 `load_session` 的确切调用点未逐文件定位；`thread_import.rs` 只做了 `session/list` + 元数据保存。
8. **`$/cancel_request` 无原文 JSON 示例**：协议页只以文字给出「通知，带 `requestId`」；第 6.4 节的 `$/cancel_request` 报文是按其文字结构组装的。
9. **`CLAUDE_CODE_EXECUTABLE` 的版本门槛**：claude-agent-acp README 中的一句话在本次材料里被截断（"要求 Clau…"），未取证具体数值。
10. **第 6 章的示意值**：报文编号 / `id` / `sessionId` / 路径（`/Users/demo/project`）/ 文案（如 `Reading main.py`、`main.py 检查完了…`）是场景化示意值；`clientInfo.name = "zed"` 亦是示意。这些不来自真实抓包，也不来自 Zed 源码。
11. **`promptCapabilities` / `authMethods` 的实际取值**：`image: true` / `audio: true` / `embeddedContext: true` 与 `authMethods: []` 沿用协议页原文示例，Zed 实际发出的 `clientCapabilities` 未取证。
12. **v2 的 `state_update` 等新类型细节**：公告只给了要点（idle 状态 + stopReason 等），没有逐字段 schema；v2 页面（22 页）未逐页精读。

（正文完）

