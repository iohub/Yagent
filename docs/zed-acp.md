# 在 Zed 中通过 ACP 使用 yagent

`yagent acp` 是一个 ACP（Agent Client Protocol）Agent：Zed 以 ACP Client 的身份把它拉起为
子进程，通过 stdin/stdout 上的 JSON-RPC 驱动它。协议版本 **v1**，SDK 是
`github.com/coder/acp-go-sdk`（`go.mod` 里固定 v0.20.0），装配在根目录的 `cmd_acp.go`。

> 协议与生态调研（方法表、报文形状、Zed 侧事实）见 [acp-adapter-research.md](acp-adapter-research.md)；
> 实现边界与硬约束（改动前必读）见 [internal/acp/AGENTS.md](../internal/acp/AGENTS.md)。

---

## 1. 前置条件

### 1.1 构建

在仓库根：

```bash
cd /path/to/yagent
go build -o yagent .
```

下文统一把这份二进制记作 `/path/to/yagent/yagent`（Zed 配置里请写**绝对路径**）。

### 1.2 配置文件

`yagent acp` 与 TUI / HTTP / 单轮模式加载**同一份**配置，默认路径
`~/.yagent/config/config.toml`。

- 还没配过：先跑 `./yagent setup`（在终端里打开交互式配置向导，写的是同一份 config.toml，
  配完就退出，不装配 Agent / MCP），或直接 `./yagent` 走 TUI 首次启动的引导页。`yagent acp`
  自己不会开引导页（它没有终端界面）：配置不可用时它直接报错退出，见下。
- 换路径或换档：`-c <path>` / `--config`，`-P <profile>` / `--profile`（注意是大写 `P`：
  `-p` 已经是 `--prompt`）。它们是 root 的全局 flag，`yagent acp -c ...` 可以直接用。
- 配置不可用时（模板里的 `api_key = "your-key"` 没改、TOML 解析失败等），`yagent acp`
  **不会**带着坏配置起协议循环：它把原因打到 stderr 并以退出码 **2** 结束。在 Zed 侧的表现
  就是这个 agent 进程一启动就退。

### 1.3 Zed

需要支持 External Agents 的 Zed（Agent Panel + 设置里的 `agent_servers`）。Zed 的 External
Agents 文档：<https://zed.dev/docs/ai/external-agents>。

---

## 2. 在 Zed 中配置

### 2.1 settings.json 里的最小条目

在 Zed 的 `settings.json` 里加一个 `agent_servers` 条目（下面是推荐写法，理由见 2.2）：

```json
{
  "agent_servers": {
    "yagent": {
      "type": "custom",
      "command": "/bin/sh",
      "args": [
        "-c",
        "cd /Users/you/projects/myapp && exec /Users/you/bin/yagent acp"
      ],
      "env": {}
    }
  }
}
```

字段含义（Zed 侧定义）：

| 字段 | 说明 |
|---|---|
| `type` | `"custom"` —— 由你给出 `command` / `args` 的 agent（`"registry"` 是 ACP Registry 装的那种） |
| `command` | 可执行文件路径。**写绝对路径**，GUI 应用启动的子进程 PATH 不一定和 shell 里一样 |
| `args` | 命令行参数数组 |
| `env` | 追加的环境变量（例如 `{"YAGENT_LOG_LEVEL": "DEBUG"}`，见第 6 章） |

> `default_mode` / `default_config_options` / `favorite_config_option_values` 这些字段只对
> 广告了 session modes / config options 的 agent 有意义；yagent 两样都不广告（见第 4 章）。

### 2.2 ⚠️ 工作区根 = 子进程启动时的 cwd

`yagent acp` 的工作区根取的是**进程工作目录**（`app.Yagent.Init` 内部的 `os.Getwd()`，而且
`Init` 是 `sync.Once`，进程里只发生一次）。`session/new` 带进来的 `cwd` 只用作每轮任务的
项目目录（`WithProjectDir`），改不动已经挂上的工作区根。

也就是说：**Zed 从哪个目录拉起 `yagent acp`，那个目录就是这一整个进程的工作区。** 不指定
的话，子进程的 cwd 由 Zed 决定，通常不是你想让 agent 干活的项目。

所以用 `/bin/sh -c 'cd /你的/项目 && exec ... acp'` 包一层：先 `cd`，再 `exec` 把当前进程
替换成 yagent（不留下一个多余的 shell 父进程，信号也直达 yagent）。

如果 Zed 的启动 cwd 恰好就是你想要的项目（例如 Zed 本身以该目录为 cwd 启动），可以不包装：

```json
{
  "agent_servers": {
    "yagent": {
      "type": "custom",
      "command": "/Users/you/bin/yagent",
      "args": ["acp"],
      "env": {}
    }
  }
}
```

代价是你得自己确认 cwd 真的是项目根 —— 这也是为什么推荐 2.1 的包装写法。

### 2.3 可选参数：yolo 与配置档

| 写法 | 效果 |
|---|---|
| `"args": ["acp", "-y"]` | `--yolo`：自动批准所有危险操作，不再弹权限确认（WorkspaceGuard 不再问） |
| `"args": ["acp", "-Y"]` | `--full-yolo`：隐含 `-y`，并且从所有 Agent 移除 `ask_user_for_help`，Agent 完全自主决策 |
| `"args": ["acp", "-P", "work"]` | 加载 `work` 配置档（每档是一整份 config.toml） |

包装写法同理：`cd /你的/项目 && exec /绝对路径/yagent acp -y`。

### 2.4 也可以走 Zed 的 UI

Agent Settings → **External Agents** → **Add Agent** → **Add Custom Agent**（Command Palette
里是 `agent: open settings`）会把一个同样的 `agent_servers` 条目写进 `settings.json`。但**要
固定工作区根，仍然得按 2.2 把 `command` 设成 `/bin/sh`、`args` 设成 `["-c", "cd ... && exec
... acp"]` 的包装写法**。

---

## 3. 开始使用

### 3.1 新建线程

`cmd-n`（Linux/Windows：`ctrl-n`）新建线程，在 agent selector 里选 **yagent**（或 Command
Palette 的 `agent: new external agent thread`）。Zed 这时才拉起 `yagent acp` 子进程，并完成
`initialize` → `session/new` 握手。

`session/new` 的 `cwd` 必须是绝对路径，否则返回 `-32602`（详见第 4 章错误码表）。

### 3.2 @-mention 与 prompt 内容块

在消息编辑器里用 `@` 加文件 / 目录 / 符号 / 选区，Zed 把它们作为 ACP prompt 的**内容块**
发过来。yagent 把这些块拼成一条用户消息（`internal/acp/session.go` 的 `blocksToText`）：

| 内容块 | 处理方式 |
|---|---|
| `text` | 原文进 prompt |
| `resource`（嵌入的文件内容） | 文本体前加一行 `[文件名]` 头（文件名取 uri 最后一段）；没有文本体的二进制 blob 直接忽略 |
| `resource_link` | 写成 `[name](uri)`；只有 uri 写 uri，只有 name 写 name |
| `image` / `audio` | **忽略** —— Initialize 刻意不广告这两种能力，内部也没有多模态通道 |

多块之间用空行（`\n\n`）连接。拼完之后若为空或只有空白（例如只发了一个图片块），这一轮
`session/prompt` 返回 `-32602`。

### 3.3 流式输出：文本、思考块、工具卡片

一轮 `session/prompt` 跑起来后，yagent 事件总线上的事件被翻成 ACP `session/update` 通知
（`internal/acp/session.go` 的 `eventToUpdate`）：

| yagent 事件 | ACP `session/update` | 说明 |
|---|---|---|
| `ai_chunk` | `agent_message_chunk`（正文文本） | 只转发 `agent == "director"` 的 |
| `thinking` | `agent_thought_chunk`（思考块） | 同上，只转发 director |
| `tool_call_start` | `tool_call`（`status: in_progress`、`kind`、`title` = 工具名、`rawInput`） | 参数是合法 JSON 就按 JSON 对象给，否则按字符串给；`tool_name` 为空时 `title` 是 `tool` |
| `tool_call_result` | `tool_call_update`（`status: completed`，content 一块文本） | 文本超过 4KB 截断（见 3.6） |
| `ai_response` | `agent_message_chunk` | 只在本轮**还没流过正文**时补发（非流式引擎的收尾补发） |

**只转发 director 的流**：子 Agent（`Coding`、`Repo` 等）的 chunk 不进 ACP —— IDE 的线程里
没有它们的展示位，转发过去就是"你的对话里出现了别人的话"。

`tool_call` 的 `kind` 决定 IDE 给这个工具显示什么图标（`toolKind` 的映射表）：

| kind | yagent 工具 |
|---|---|
| `read` | `read_file`、`list_dir`、`print_dir_tree` |
| `search` | `search_by_regex`、`semantic_search`、`query_code_skeleton`、`query_code_snippet`、`find_function_callee`、`find_function_caller`、`query_call_graph`、`list_notes`、`read_note`、`read_artifact`、`read_blueprint`、`load_tool` |
| `edit` | `create_file`、`search_replace_in_file` |
| `delete` | `delete_file` |
| `move` | `rename_file` |
| `execute` | `run_bash` |
| `think` | `thinking`、`micro_agent`、`deepthinking`、`design` |
| `fetch` | 任何 `browser_*` 前缀的工具（唯一的前缀规则） |
| `other` | 其余所有工具（表里没有就落这里） |

这张表在 `internal/acp/session.go` 的 `toolKindByName`：新增工具时没同步更新它，卡片就会
显示成 `other`，不影响功能。

### 3.4 权限弹窗

yagent 需要用户点头时（WorkspaceGuard 授权流，或 `ask_user_for_help` 提问），ACP 侧会发一条
`session/request_permission` 给 Zed。两条流产出的选项不一样，判据是 content 里有没有
`tool_name`（`internal/acp/permission.go`）。

**WorkspaceGuard 授权（content 带 `tool_name`）** —— 固定三档：

| optionId | 显示 name | kind | 回给 yagent 的 response | 语义 |
|---|---|---|---|---|
| `allow` | `Allow once` | `allow_once` | `allow` | 放行这一次 |
| `allow_session` | `Allow for session` | `allow_always` | `allow_session` | 按工具名记进本会话允许表：同一会话里同名工具不再问 |
| `reject` | `Reject` | `reject_once` | `deny` | 拒绝 |

**`ask_user_for_help`（提问）** —— `options` 逐条翻成选项：`optionId = option-<i>`、
`name` = 选项原文、`kind = allow_once`，`response` 也是选项原文（模型的提问选项就是它的词表），
末尾再补一条 `Reject`。`interaction_type == "input"`（要用户自由输入）或者压根没给 `options`
的提问在 ACP 里**问不出来** —— IDE 的权限卡片没有输入框，这一条会被直接回 `cancelled`，工具
侧的等待立刻返回，而不是挂到用户放弃整轮。

用户的选择怎么回到 yagent：

- 选中的 `optionId` 在表里 → 用该选项的 `response` 投回事件总线（`user_help_response`，
  content 带 `request_id` / `response` / `cancelled`），`UserConfirmManager` 靠 `request_id`
  与原提问配对；
- `optionId` 不在表里（客户端回了我们没给过的 id）→ 按 `deny` 处理，不猜它的意思；
- 取消（`outcome: cancelled`）或 `RequestPermission` 请求本身失败 → `cancelled=true`。

请求里带的 `toolCall` 不是真的工具调用：`toolCallId` 是 `acp-permission-<request_id>`，
`title` 是问题文本，`status: pending`，`kind: other`。

> Zed 侧的权限卡片按 option 的 `kind` 渲染，按钮文案由 Zed 决定（Zed 文档里是 Allow once /
> Deny once，以及 `Always for <tool>` 之类的记忆选项）。本实现只提供上表的 `optionId` /
> `name` / `kind`，并把用户的选择映射回 yagent 自己的词表。**尚未做 Zed 真机 UI 联调**。

### 3.5 取消

线程里点 **Stop** → Zed 发 `session/cancel` 通知 → 这一轮的上下文被取消，`session/prompt`
以 `stopReason: "cancelled"` 收尾（取消在协议里不是错误）。等 turn 锁期间被取消也是
`cancelled`。

信号同理：第一次 SIGINT/SIGTERM 取消在飞的轮次并在 stderr 打一行提示，第二次直接退出。

### 3.6 工具结果 4KB 截断

`tool_call_result` 进 ACP 的文本上限是 **4096 字节**：超出就截断，末尾补一行
`… [truncated]`。截断按 UTF-8 字符边界做，不会切断多字节字符。

这是 **ACP 展示层**的行为（IDE 渲染全文比 TUI 更贵，摘要足够看清"这个工具回了什么"）；
yagent 自己的 TUI、日志与 rollout 里是完整结果。

### 3.7 一轮的内部顺序（想看懂日志时有用）

每次 `session/prompt`：

1. 先查会话存在性（不存在 → `-32002`）与内容块（空 → `-32602`），再拿进程级 turn 锁；
2. 建任务 ctx：`http.NewTaskContext(0)`，与 TUI / HTTP 同一套（暂停闸门、steering 邮箱、
   supervise 域、`shutdown.Root()` 都在这里挂上）；
3. 建一个默认容量的消息 dispatcher，注册两个消费者：本会话的 `Session`（事件 → session/update）
   与权限回路（`permissionConsumer`）；
4. `IntegrateMessaging` 换掉全局 publisher 的 dispatcher 引用；
5. 以会话自己的 `ConversationMemory`（容量 300 条）跑 `ProcessConversation`；
6. 收尾三件套：`dispatcher.Shutdown()` → `dispatcher.WarnDropped("acp/turn")` →
   `supervise.Drain(5s)`；
7. 非流式引擎（本轮没有发过 `agent_message_chunk`）由收尾补发 `ai_response` 正文；
8. 返回 `stopReason: "end_turn"`（被取消则是 `cancelled`）。

---

## 4. 支持的能力矩阵

### 4.1 已支持

| 能力 | 状态与说明 |
|---|---|
| `initialize` | ✅ 协议版本恒回 **1**（客户端要别的版本也回 1，由客户端按协议决定是否断开）；`agentInfo = {name: "yagent", title: "Yagent", version: "0.1.0"}`；`authMethods: []` |
| `authenticate` | ✅ no-op（`authMethods` 是空表，没有可选认证方式） |
| `session/new` | ✅ 校验 `cwd` 为绝对路径；返回 `sessionId = sess_<32 hex>`；不返回 modes / configOptions |
| `session/prompt` | ✅ 以 `stopReason` 收尾：`end_turn` / `cancelled` |
| `session/cancel`（通知） | ✅ 取消正在跑的那一轮（两条触发路径，幂等） |
| `session/request_permission` | ✅ 这是 **Client 唯一的基线方法**（Agent → Client）；yagent 会发，见 3.4 |
| `session/update` 变体 | ✅ `agent_message_chunk`、`agent_thought_chunk`、`tool_call`、`tool_call_update` |

广告出去的能力（`initialize` 的 `agentCapabilities`）：

- `promptCapabilities.embeddedContext: true`（`resource` 块）；
- `loadSession: false`、不广告 `image` / `audio`、不广告 modes / configOptions、`sessionCapabilities` 为空。

### 4.2 不支持

以下方法一律返回 **`-32601` Method not found**（`data.method` 带方法名）：

| 方法 | 备注 |
|---|---|
| `session/load` | 没有 ACP 语义下的会话重放（历史在 yagent 自己的 memory / rollout 里） |
| `session/list` | 没有会话列表 |
| `session/resume` | 同上，无会话持久化 |
| `session/close` | 会话只在进程内存里，进程退出即消失 |
| `session/delete` | 同上 |
| `session/set_mode` | 没有会话模式 |
| `session/set_config_option` | 没有会话级配置项 |
| `logout` | 没有认证态 |

另外：**不使用** Client 的 `fs/read_text_file` / `fs/write_text_file` / `terminal/*` 能力 ——
yagent 有自己的工具与权限体系（`read_file` / `create_file` / `run_bash` … + WorkspaceGuard），
IDE 侧的文件系统与终端能力一概不调用。

### 4.3 错误码

| 码 | 何时 |
|---|---|
| `-32002` | 会话不存在（`session/prompt` 的 `sessionId` 未知）。`data.sessionId` 带原样的 id |
| `-32602` | `session/new` 的 `cwd` 为空或不是绝对路径；`session/prompt` 拼不出可用内容块（空 / 只有 image、audio） |
| `-32601` | 未实现的方法（见 4.2） |
| `-32603` | 内部错误（其它未归类的失败；`context.Canceled` 会变成 `-32800` Request cancelled） |

### 4.4 关于 turn 串行

**同一时刻整个进程只跑一轮 `session/prompt`**（容量 1 的 turn 令牌，不是每会话一把锁）。这是
刻意的：yagent 的事件 dispatcher 是**全局单例引用**，两个会话的轮次同时跑会把 A 会话的事件
投到 B 会话上 —— 现场是"回答跑进了别人的对话"，而且不报错。所以：

- Zed 里同时开多个 yagent 线程，提问会**排队**，前一轮结束（或被取消）后下一轮才开始；
- 排队期间被取消的那一轮直接以 `stopReason: cancelled` 返回，不占用执行时间。

---

## 5. 已知限制

- **工作区根锁定在进程 cwd。** `app.Yagent.Init` 是 `sync.Once`，`session/new` 的 `cwd` 改不动
  它（见 2.2）。要换项目就换 Zed 的启动命令。
- **turn 进程级串行。** 多线程同时提问会排队（见 4.4）。
- **`input` 类提问无法回答。** `ask_user_for_help` 的 `interaction_type == "input"`（要自由输入）
  没有选项表可翻，直接回 `cancelled`。
- **image / audio 不支持。** 不广告这两种 prompt 能力，发过来也会被忽略。
- **没有会话持久化 / 恢复。** 每个 Zed 线程在 yagent 侧是一个**内存**会话（`sess_<32 hex>` +
  300 条 `ConversationMemory`），进程退出即消失。yagent 不持久化会话，进程退出后旧的
  `sessionId` 就失效了：Zed 若为恢复旧线程而调 `session/load` 之类的方法，会拿到 `-32601`，
  要继续用就在新线程里重来。
- **未做 Zed 真机 UI 联调。** 权限卡片的实际按钮文案、工具卡片的渲染细节由 Zed 决定，这里只
  保证了协议字段与映射（见 3.3 / 3.4）。

---

## 6. 故障排查

### 6.1 看 ACP 报文：`dev: open acp logs`

Zed 的 Command Palette 里执行 **`dev: open acp logs`**，能看到 Zed 与 External Agent 之间的
往来消息（Zed 文档推荐的排障入口；报 External Agent 的问题时建议一并附上）。

### 6.2 看 yagent 侧日志

日志只写文件，不碰 stdout：

```
~/.yagent/logs/app-YYYY-MM-DD.log
```

提高日志级别：设环境变量 `YAGENT_LOG_LEVEL=DEBUG`（**区分大小写**，只认
`DEBUG` / `INFO` / `WARN` / `ERROR`，小写会静默回落 INFO）。在 Zed 里就在 `agent_servers`
条目的 `env` 里加：

```json
"env": { "YAGENT_LOG_LEVEL": "DEBUG" }
```

日志里能直接看到进程启动时的配置加载记录（`Loading configuration config_path=... profile=...`）
和连接关闭（`connection closed`）等。

### 6.3 stdout 是 JSON-RPC 通道

`yagent acp` 的 stdout 一个字节都不许脏：**任何多余输出都会让客户端解析失败**。本实现的日志
走 `logging.ModeTUI`（只写文件），stderr 留给信号提示（`yagent: received ... — cancelling
running tasks`）。所以：

- 如果你往 `yagent acp` 里加了会 `fmt.Println` 的东西，Zed 会直接断掉；
- 不要指望在 stdout 上打调试信息 —— 用日志文件。

### 6.4 进程一启动就退（什么都没发生）

多半是配置不可用：`yagent acp` 在 stderr 打印原因并**以退出码 2 结束**（`reason:` / `file:` /
`profile:` / `fix:` 四行）。在终端里跑一次 `yagent acp </dev/null` 就能看到同样的输出；按
`fix:` 那一行的提示（`yagent setup` 或直接编辑配置文件）修好再回 Zed。

### 6.5 手动冒烟：一行式管道

先绕开 Zed，在终端确认 `yagent acp` 本身能说协议（配置就绪的前提下）：

```bash
cd /path/to/your/project
printf '%s\n%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}' \
  '{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/path/to/your/project","mcpServers":[]}}' \
  | /path/to/yagent/yagent acp
```

正常会得到两行 JSON-RPC 响应，类似（**按 `id` 关联，不保证顺序** —— 实测
`initialize` 可能在后）：

```json
{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sess_9e34158b60d2104c35a8c55262a1fb17"}}
{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"auth":{},"mcpCapabilities":{},"promptCapabilities":{"embeddedContext":true},"sessionCapabilities":{}},"agentInfo":{"name":"yagent","title":"Yagent","version":"0.1.0"},"authMethods":[],"protocolVersion":1}}
```

注意点：

- `session/new` 的 `mcpServers` 是协议必填字段（可以空数组 `[]`），缺了是 `-32602`；`cwd` 必须是
  绝对路径；
- 管道 EOF 后进程自行退出（退出码 0），stderr 为空；
- 想看错误码：`session/prompt` 带一个没建过的 `sessionId` → `-32002`；`session/set_mode` /
  `session/load` / `session/list` / `logout` → `-32601`；空 `prompt` → `-32602`。

---

## 7. 开发者参考

### 7.1 `internal/acp/` 包结构

| 文件 | 职责 |
|---|---|
| `agent.go` | `acpsdk.Agent` 的 12 个方法实现：`Initialize` 能力表、`NewSession`、`Prompt`（固定的步骤顺序是契约）、`Cancel`、以及一串 method-not-found 的未广告方法；`turnToken` / `sendMu` 两张闸门 |
| `session.go` | 会话状态 + 事件 → `session/update` 的纯函数映射（`eventToUpdate` / `toolKind` / `blocksToText` / `truncateBytes`）；4KB 截断也在这里 |
| `permission.go` | 权限回路：`user_help_needed` → `session/request_permission` → `user_help_response`；纯函数 `permissionOptions` / `permissionOutcome` / `parseOptionList` |
| `runner.go` | `Runner` 接口 seam + `appRunner`（真进程：每轮建 dispatcher、注册消费者、`IntegrateMessaging`、收尾三件套） |
| `AGENTS.md` | 硬约束 12 条（改动前必读） |
| 根 `cmd_acp.go` | `yagent acp` 子命令装配：`logging.Init(ModeTUI)` → `initApp` → 配置 → `app.NewYagent` → `shutdown.Install` → `acpsdk.NewAgentSideConnection(agent, os.Stdout, os.Stdin)` → `<-conn.Done()` |

### 7.2 测试

```bash
go test ./internal/acp/... -count=1
```

`acp_test.go` 经 `net.Pipe()` 把 SDK 的真实两端接起来（agent 端 / client 端各执一端），
`fakeRunner` 直接往 `Session.HandleEvent` 灌合成事件，不碰 LLM：覆盖 `initialize` → `newSession`
→ `prompt` 的 update 序列与 `end_turn`、未知会话 `-32002`、`session/cancel`、权限回路往返。
纯函数映射是表驱动测试（`session_test.go` / `permission_test.go`）。

### 7.3 协议调研与外部参考

- [docs/acp-adapter-research.md](acp-adapter-research.md) —— 方法总览、错误码、握手与生命周期、
  Zed 侧 `agent_servers` 字段、调试命令、最小实现示例、参考链接（协议官网 <https://agentclientprotocol.com/>）。
- ACP 官网：<https://agentclientprotocol.com/>；Zed External Agents 文档：
  <https://zed.dev/docs/ai/external-agents>。

### 7.4 任何 ACP Client 都能用

`yagent acp` 不认识 Zed：它只说 ACP v1。任何能把命令当 External Agent 拉起的 ACP Client（IDE、
终端里的 ACP 客户端、测试夹具）都可以直接跑它 —— 前提同样是 2.2 的工作区根约定：**从项目根启动**。

---

## 8. 相关文件速查

| 你想要的 | 去哪里 |
|---|---|
| 工作区根 / cwd 的规则 | 本文 2.2，`internal/acp/AGENTS.md` 硬约束 9 |
| 权限选项与 yagent 词表的对应 | 本文 3.4，`internal/acp/permission.go` |
| 工具卡片 kind 表 | 本文 3.3，`internal/acp/session.go` 的 `toolKindByName` |
| 未实现的方法与错误码 | 本文第 4 章，`internal/acp/agent.go` |
| Zed 侧字段与调试命令出处 | [docs/acp-adapter-research.md](acp-adapter-research.md) 第 5 章 |
