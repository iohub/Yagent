# LLM 故障转移（Fallback）配置指南

> **schema v2**：provider 全部挂在 `[llm]` 树下（`[llm.providers.<name>]` / `[llm.agents]` / `[llm.routing]`）。
> 旧路径 `[global.llm]`、`[agents.llm.*]` 与旧开关 `enable_fallback` / `fallback_max_retries` 均已删除，
> 残留时启动会逐条点名（见 [config-guide.md](./config-guide.md) §7）。

当主 LLM Provider 因限流（429）、服务器故障（5xx）、网络超时等原因调用失败时，Yagent 会自动把请求切换到
备选 Provider，保障 Agent 任务不中断。

> **关于 `EnableFallback`**：`internal/llm/llm.go` 用它做 failover 的总闸门，但它**不是配置项**
> （没有 TOML 键）——加载期 `normalizeLLM`（`internal/config/raw.go` 的 `anyFallbackProviders`）
> 从「任一 provider 配了非空 `fallback_providers`」推导出它。所以**配了 `fallback_providers`
> 就等于启用了 failover**，不需要也不能再写别的开关。

---

## 快速开始

**第 1 步**：在 `[llm]` 里指定主 provider，并在它自己的表里声明备选列表

```toml
[llm]
use_provider = "aliyun"

[llm.providers.aliyun]
model = "qwen3-coder-plus"
api_base_url = "https://dashscope.aliyuncs.com/compatible-mode/v1"
api_key = "your-key"
# ✅ 添加这一行 —— 有它就等于启用了 fallback
fallback_providers = ["deepseek_v4_pro", "local"]
```

**第 2 步**：确保备选 provider 已定义（同样是 `[llm.providers.<name>]`）

```toml
[llm.providers.deepseek_v4_pro]
model = "deepseek-v4-pro"
api_base_url = "https://api.deepseek.com/v1"
api_key = "your-key"

[llm.providers.local]
model = "Qwen3-30B-A3B"
api_base_url = "http://127.0.0.1:8000/v1"
api_key = "dummy-key"
```

至此启用完成。当 `aliyun` 调用失败时，系统自动按 `deepseek_v4_pro` → `local` 的顺序尝试。

**没有全局开关**：`fallback_providers` 写在哪个 provider 上，那个 provider 就有 fallback；不写就没有。
旧的 `[llm] enable_fallback` / `fallback_max_retries` 已删除。

---

## 配置详解

### Provider 级降级列表

在任意 `[llm.providers.<name>]` 中添加 `fallback_providers`。整个键是 `FallbackProvider` 数组，
由 `internal/llm/fallback.go` 消费。

#### 格式一：简写（推荐）

```toml
fallback_providers = ["deepseek_v4_pro", "local", "backup"]
```

按书写顺序逐个尝试。适合大多数场景。

#### 格式二：完整（带权重）

```toml
fallback_providers = [
    { provider = "deepseek_v4_pro", weight = 10 },
    { provider = "local",           weight = 5  },
]
```

权重越大越优先，与书写顺序无关。适合需要精确控制优先级的多 Provider 场景。

> **两种格式可以混用吗？** 可以：同一数组里可以既有裸字符串（等价 `weight = 0`）又有表项，
> 排序是稳定排序，权重相同的条目保持书写顺序。

### 重试次数

| 字段 | 说明 |
|:---|:---|
| `[llm] max_retries` | 一次调用的重试次数（默认 `5`）。主 provider 与 fallback provider **共用**这一个值 |
| ~~`fallback_max_retries`~~ | 已删除。加载期 `normalizeLLM` 把内部字段 `FallbackMaxRetries` 设成 `max_retries`，所以备选的重试预算就是 `max_retries` |

---

## 故障转移流程

```
Agent 发起 LLM 调用
        │
        ▼
┌───────────────────┐
│  主 Provider      │  ← 内部重试 max_retries 次
│  (如 aliyun)      │
└──────┬────────────┘
       │ 成功 → ✅ 返回结果
       │ 失败（429/5xx/超时）
       ▼
┌───────────────────┐
│  FallbackEngine   │
│                   │
│  1. 过滤非法条目  │  ← 跳过不存在的、自引用的 provider
│  2. 排序候选列表  │  ← 按 weight 稳定降序（全为 0 时保持书写顺序）
│  3. 逐个尝试      │
└──────┬────────────┘
       │
       ▼
┌───────────────────┐
│  备选 #1          │  ← 内部重试同样受 max_retries 约束
│  deepseek_v4_pro  │
└──────┬────────────┘
       │ 成功 → ✅ 返回结果（记录日志）
       │ 失败
       ▼
┌───────────────────┐
│  备选 #2          │
│  local            │
└──────┬────────────┘
       │ 成功 → ✅ 返回结果
       │ 失败
       ▼
❌ 全部失败：返回聚合错误
```

---

## 完整配置示例

```toml
# ══════════════════════════════════════════════
# 推理默认值（原来的 [global.llm] 与根级 task_timeout 都合并进了 [llm]）
# ══════════════════════════════════════════════
[llm]
use_provider = "aliyun"
timeout = "5m"
max_retries = 5            # 主 provider 与每个 fallback provider 共用

# ══════════════════════════════════════════════
# Provider 定义
# ══════════════════════════════════════════════

# --- 主 Provider ---
[llm.providers.aliyun]
model = "qwen3-coder-plus"
max_tokens = 28000
api_base_url = "https://dashscope.aliyuncs.com/compatible-mode/v1"
api_key = "sk-your-key"
# 故障转移链：先尝试 deepseek（质量高），失败则切 local（成本低）
fallback_providers = ["deepseek_v4_pro", "local"]

# --- 备选 #1（带 thinking 模式）---
[llm.providers.deepseek_v4_pro]
model = "deepseek-v4-pro"
max_tokens = 3000
api_base_url = "https://api.deepseek.com/v1"
api_key = "sk-your-key"
reasoning_effort = "max"

# --- 备选 #2（本地模型，兜底）---
[llm.providers.local]
model = "Qwen3-30B-A3B"
max_tokens = 3000
api_base_url = "http://127.0.0.1:8000/v1"
api_key = "dummy-key"

# --- 使用权重的高级示例 ---
[llm.providers.production]
model = "claude-sonnet-4-5"
max_tokens = 28672
api_base_url = "https://api.anthropic.com"
api_key = "sk-ant-your-key"
api_format = "anthropic"
fallback_providers = [
    { provider = "deepseek_v4_pro", weight = 100 },
    { provider = "aliyun",          weight = 50  },
    { provider = "local",           weight = 10  },
]

# ══════════════════════════════════════════════
# 按 Agent 选不同 provider（各自带自己的 fallback 链）
# ══════════════════════════════════════════════
[llm.agents]
director = "aliyun"        # 走 aliyun → deepseek_v4_pro → local
coding   = "local"         # 没有 fallback_providers，失败即报错
```

---

## 内置安全机制

| 场景 | 系统行为 | 日志级别 |
|:---|:---|:---|
| 引用不存在的 Provider | 跳过，继续尝试下一个 | `WARN` |
| 自引用（A 的 fallback 包含 A） | 跳过自身 | `WARN` |
| 没有配置任何 fallback | 直接返回主 provider 的错误 | `WARN` |
| 所有备选均失败 | 返回聚合错误（主错误 + 最后一个备选错误） | `ERROR` |
| Context 被取消 | 立即终止转移，返回取消错误 | — |

---

## 日志追踪

启用 fallback 后，可在 `llm-error-YYYY-MM-DD.log` 中追踪完整转移轨迹：

```text
WARN  Primary provider failed, starting fallback
      provider=aliyun model=qwen3-coder-plus
      error="429 Too Many Requests"

INFO  Attempting fallback provider
      primary=aliyun fallback=deepseek_v4_pro model=deepseek-v4-pro weight=0

WARN  Fallback provider also failed
      primary=aliyun fallback=deepseek_v4_pro
      error="context deadline exceeded"

INFO  Attempting fallback provider
      primary=aliyun fallback=local model=Qwen3-30B-A3B weight=0

INFO  Fallback provider succeeded
      primary=aliyun fallback=local model=Qwen3-30B-A3B
```

同时在 `llm-YYYY-MM-DD.log` 中会记录 `Fallback Success` 事件。
fallback 引擎与主引擎共用同一套装饰链（Logging 在外、Tracing 在内），所以被真正调到时同样出 chat span / 指标。

---

## 常见问题

### Q: fallback 会影响正常请求延迟吗？

不会。仅在主 Provider 调用失败后才触发，正常路径零开销。

### Q: 可以给不同 Agent 配置不同的 fallback 链吗？

可以。每个 Agent 用 `[llm.agents] <agent> = "<provider>"` 选自己的 provider，而每个 provider 都有独立的
`fallback_providers`。

```toml
[llm.agents]
director = "aliyun"        # 走 aliyun，其 fallback 链为 deepseek_v4_pro → local
coding   = "local"         # 走 local，没配 fallback_providers（失败即报错）
```

> 工具级覆盖 `[llm.tools]`（`thinking` / `deepthinking` / `design` / `micro_agent`）优先级更高，同样适用这条规则。

### Q: 简写格式的权重是多少？

简写格式等价于 `weight = 0`。当所有备选均为简写（weight = 0）时，按书写顺序尝试。

### Q: 如何关闭某个 Provider 的 fallback？

删除或注释该 provider 的 `fallback_providers` 行即可 —— 没有全局开关，配了才生效。

---

## 配置校验清单

- [ ] 主 provider（`[llm.providers.<name>]`）的 `fallback_providers` 不为空
- [ ] 所有备选 provider 在 `[llm.providers.<name>]` 中已定义（名字大小写完全一致）
- [ ] 无自引用（A 的 fallback 不包含 A）
- [ ] `[llm] max_retries` 取值合理（默认 5；主 provider 与备选共用）
