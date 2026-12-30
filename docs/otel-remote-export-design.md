# yagent OTel 远程上报技术落地文档（OTLP/HTTP）

| 项 | 值 |
|---|---|
| 目标 | 把 yagent 的 telemetry（trace / metric）通过 OTLP 上报到**用户指定的远程服务 host:port** |
| 适用范围 | `internal/telemetry`、`internal/app`（退出路径）、`docs/` |
| 方案路线 | A：同包自研 **OTLP/HTTP + JSON** exporter（**不引入 OTel Go SDK**），本地落盘 + 远程异步双写 |
| 外部依赖新增 | 无（标准库 `net/http` / `compress/gzip` / `crypto/tls`） |
| 建议落盘路径 | `docs/otel-remote-export-design.md` |
| 状态 | 设计定稿，待评审后按里程碑 M1→M5 实施 |

---

## 0. TL;DR — 最小可用配置

实现完成后，**只设两个环境变量**即可把遥测送到指定远程端口：

```bash
export YAGENT_TELEMETRY=otlp                    # 打开远程上报（本地落盘同时保留）
export OTEL_EXPORTER_OTLP_ENDPOINT=http://collector.example.com:9318
# 通用变量 → 请求自动发往 http://collector.example.com:9318/v1/traces 与 /v1/metrics
```

带鉴权 / 任意端口 / 按信号分开指定：

```bash
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://collector.example.com:9318/v1/traces
export OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=http://collector.example.com:9318/v1/metrics
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer <token>,x-tenant=yagent"
export OTEL_EXPORTER_OTLP_TIMEOUT=10000        # 毫秒
export OTEL_EXPORTER_OTLP_COMPRESSION=gzip     # 或 none
export OTEL_SERVICE_NAME=yagent-prod
```

> **重要边界**：本方案只做 **OTLP/HTTP（JSON 编码）**。若远端只开了 **OTLP/gRPC 4317**，零依赖约束下我们不实现 gRPC 客户端；请在采集端（Collector）暴露 OTLP/HTTP receiver（4318 或任意端口），由 Collector 内部转发到 gRPC exporter。

---

## 1. 背景与目标

### 1.1 目标

1. 通过**标准 OTel 环境变量**（`OTEL_EXPORTER_OTLP_*`）指定任意远程 `host:port` 与路径，不需要改代码、不需要重启后手工补传。
2. 上报 **trace**（已有完整 OTLP JSON 编码器）与 **metric**（需新写 OTLP metric 编码器）。
3. 上报不阻塞本地落盘、不拖垮进程退出、失败可观测（丢弃计数）。
4. 遵守仓库既有硬约束（零外部依赖 / import 白名单 / 禁裸 goroutine / 不写 stdout）。

### 1.2 非目标

- 不做 gRPC（4317）、不做 OTLP/HTTP **protobuf** 编码（只做 JSON）。
- 不做尾部采样、不做持久化重放（远程不可用即丢）。
- 不做 W3C `traceparent` 跨进程传播（现状即缺，见 `docs/agent-observability-design.md:408-412`）。
- 不新增 `internal/config` 的 TOML 段（本期 env-only，见 §6.4）。

---

## 2. 现状（已核实的事实）

| 事实 | 证据位置 |
|---|---|
| 仓库**未接入** OTel Go SDK：`go.mod` 无任何 `go.opentelemetry.io` 依赖 | `go.mod`（93 行） |
| `internal/telemetry` 是自研零依赖实现，靠 `currentState()` 惰性读 env 装配；生产代码**从不调用** `telemetry.Init` | `internal/telemetry/config.go:171-189` |
| `mode` 白名单 `off \| local \| otlp`，但 `otlp` 是空壳 `TODO(P2)`，等同 `local` | `internal/telemetry/config.go:85-96` |
| 现有配置只有 4 个 env：`YAGENT_TELEMETRY` / `_DIR` / `_RETENTION_DAYS` / `_CONTENT` | `internal/telemetry/config.go:59-62` |
| `Config` = `{Mode, Dir, RetentionDays, Content}` —— **无 endpoint / headers / TLS / timeout 字段** | `internal/telemetry/config.go:42-56` |
| 采集队列：`queueCapacity=4096`（满则丢弃计 `yagent.telemetry.dropped`），writer 攒批 `flushBatchSize=256` 或 `flushInterval=500ms` | `internal/telemetry/store.go:21-31` |
| writer goroutine：`supervise.Root().Go("telemetry/store-flush", …)` | `internal/telemetry/store.go:151-158` |
| span：`s.spanFiles[key]` 累积**全量**，flush 时 `encodeEnvelope` 整份 `util.AtomicWrite` 覆盖 `<key>.jsonl` | `internal/telemetry/store.go:250-258, 332-347` |
| `encodeEnvelope(spans []otlpSpan) ([]byte, error)` 产出的**就是完整合法** `ExportTraceServiceRequest` JSON（lowerCamelCase、int64 十进制字符串、`resourceSpans→scopeSpans→spans`） | `internal/telemetry/otlp.go:120` |
| `encodeEnvelope` / `spanToOTLP` / `attrsToOTLP` / `anyValueOf` / `tsToUnixNano` / `otlpKindOf` **全部是包内小写符号** | `internal/telemetry/otlp.go:120-260` |
| metric 是自定义 NDJSON `{ts,service,type,metric:{name,kind,value,labels}}`；counter 存 **delta**、histogram 存**单观测值**（无桶）/ gauge | `internal/telemetry/store.go:33-69, meter.go:75/90/105` |
| 全仓**无** `net/http` 封装、**无** `compress/gzip`、**无**可复用的退避工具（`director/recovery.go:125` 会 `slog.Warn`，违反 telemetry 禁写 stdout） | 实测 grep |
| `Shutdown(ctx)` 只做本地 flush，**无内置超时**；`app.Close` 传 `context.Background()` | `internal/telemetry/store.go:391-410, 457-468`；`internal/app/app.go:848` |
| 唯一带超时的先例：`shutdownStore` 用 `5s` | `internal/telemetry/config.go:214-222` |
| 已有 P2 计划：「OTLP exporter（**自有编码不引 SDK**）」 | `docs/agent-observability-design.md:408-412` |

---

## 3. 硬约束（实现时必须满足的门禁）

1. **零外部依赖**：`go.mod` 不得新增 `go.opentelemetry.io` 等依赖（`internal/telemetry/model.go:5-11` 注释即为约定）。
2. **import 白名单**：`internal/telemetry` 只允许「标准库 + `internal/supervise` + `internal/util`」。新代码不得引入 `internal/llm` / `internal/agents/director` 等反向依赖。
3. **禁裸 goroutine**：`scripts/check_no_bare_go.sh` 硬门 —— 新 goroutine 必须走 `supervise.Root().Go(name, fn)`。
4. **落盘必须 `util.AtomicWrite`**：`scripts/check_no_inline_atomic_write.sh`。
5. **绝不写 stdout/stderr**（`internal/telemetry/model.go:8-11`）：失败只能计数或入 metric，不得打日志。
6. **blueprint golden 测试**：`internal/blueprint/scan_golden_test.go:52` 断言「片数 = 51」、`:143` 断言「模块级边 out=194 / in=194」。**在 `internal/telemetry` 内加只 import 标准库的新文件不会破坏**；不得新增 internal 包、不得新增跨包边（否则需同步更新注释与数字）。
7. **不泄漏敏感信息**：headers（含 token）不得写进本地文件、metric 标签或任何输出。

---

## 4. 方案选型

| 路线 | 做法 | 结论 |
|---|---|---|
| **A（采纳）** | 同包自研 **OTLP/HTTP(JSON)** exporter：复用 `encodeEnvelope`，新写 `net/http` 客户端 / gzip / 退避 + metric 编码器，本地落盘与远程异步双写 | ✅ 满足零依赖、import 白名单、blueprint golden；与 `docs` 的 P2 计划一致 |
| B | 引入官方 OTel Go SDK（`otlptracehttp` / `otlpmetrichttp`）替换自研埋点 | ❌ 违反零依赖约束，且要重写全部 genai 埋点；仅当未来放开依赖约束时再评估 |
| C | 只本地落盘 + 外部 sidecar/Collector 读文件转发 | ❌ 与「指定远程端口直报」目标不符；但**保留**本地落盘作为兜底（A 方案即双写） |

**决策**：路线 A；`off` 关闭 / `local` 仅落盘 / `otlp` **双写（本地 + 远程）**。

配套假设（需评审确认，见 §12）：
- 允许远程不可用时**丢**遥测（不承诺重放与补传）；
- 允许调整 `internal/app/app.go:848` 的 Shutdown context 为限时 context。

---

## 5. 总体架构

```
                            ┌─ (A) 本地落盘（不变）───────────────────────┐
Start/End ─► record ─► store 采集队列(4096, 满则 drop+count)              │
                            │  writer goroutine  supervise.Root().Go      │
                            │  "telemetry/store-flush"                    │
                            │  攒批 256 / 500ms → flush(batch)             │
                            │    ├─ span: append 到 spanFiles[key]         │
                            │    │        写 <key>.jsonl (AtomicWrite)     │
                            │    │        before..after 切出「本批新增」    │
                            │    └─ metric: 追加 <date>.metrics.jsonl      │
                            └──────────┬──────────────────────────────────┘
                                       │ 仅在 mode=otlp 且 endpoint 非空
                                       │ 同包内编码（纯 CPU）→ []byte payload
                                       ▼
                            export 有界队列（chan，容量 16 批，满则 drop+count）
                                       │
                                       ▼  exporter goroutine
                            supervise.Root().Go("telemetry/otlp-export", …)
                            POST <scheme>://<host>:<port>/v1/traces|/v1/metrics
                            Content-Type: application/json
                            [+ Content-Encoding: gzip] + headers + per-request timeout
                            失败 → 退避重试（最多 3 次）→ 仍失败 → export_dropped++
```

设计要点：
- **writer goroutine 永不做网络 I/O**（否则 collector 故障会拖住落盘 → 4096 队列打满 → 全量丢）。
- 编码（`encodeEnvelope` 等）在 flush 内完成（纯 CPU、微秒级），投递**已编码字节**，exporter goroutine 只负责 HTTP。
- 同一次 flush 里多个 session key 的新增 span **合并成一次请求**（span 自带 traceId/spanId，与文件 key 分组无关）。

---

## 6. 配置设计

### 6.1 环境变量（复用 OTel 标准名，不自造前缀）

| 变量 | 含义 | 默认 | 备注 |
|---|---|---|---|
| `YAGENT_TELEMETRY` | `off` / `local` / `otlp` | `local` | `otlp` = 本地落盘 **+** 远程上报 |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | 通用 base URL（含 scheme+host+可选 port/path） | 无 | **HTTP 下自动拼** `/v1/traces`、`/v1/metrics` |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | trace 专用 URL | 无 | **原样使用**，无 path 归一化为 `/`（须自己写 `/v1/traces`）；**优先于**通用变量 |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | metric 专用 URL | 无 | 同上（`/v1/metrics`） |
| `OTEL_EXPORTER_OTLP_HEADERS` | 请求头，`k1=v1,k2=v2`（W3C Baggage 风格，**不支持分号**） | 无 | `..._TRACES_HEADERS` / `..._METRICS_HEADERS` 优先 |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | 单次导出超时（毫秒） | `10000` | 同时作为 `http.Client` 的时间上限 |
| `OTEL_EXPORTER_OTLP_COMPRESSION` | `gzip` / `none` | `none` | gzip 用标准库实现 |
| `OTEL_EXPORTER_OTLP_INSECURE` | 布尔 | `false` | **OTLP/HTTP 以 endpoint 的 scheme 为准**；本实现仅在 endpoint 未带 scheme 时用它补 `http://` / `https://` |
| `OTEL_EXPORTER_OTLP_CERTIFICATE` | 受信 CA PEM 文件路径 | 无 | 填入 `tls.Config.RootCAs` |
| `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE` / `..._CLIENT_KEY` | mTLS 客户端证书/私钥 PEM | 无 | 两者齐备才启用 |
| `OTEL_SERVICE_NAME` | `resource.service.name` | `yagent` | 优先于 `OTEL_RESOURCE_ATTRIBUTES` 中的同名键 |
| `OTEL_RESOURCE_ATTRIBUTES` | `k1=v1,k2=v2` | 无 | 与 `service.name` 一起进 resource |

### 6.2 优先级规则（与规范一致）

```
signal-specific endpoint  >  通用 endpoint            （OTEL_EXPORTER_OTLP_TRACES_ENDPOINT 优先）
Config 显式字段            >  env                      （为将来接 TOML 留口，本期不接）
endpoint 的 scheme         >  OTEL_EXPORTER_OTLP_INSECURE （OTLP/HTTP 下）
```

### 6.3 「指定远程端口」的三种写法

| 写法 | 变量 | 最终 URL |
|---|---|---|
| 通用 base | `OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:9318` | `.../v1/traces`、`.../v1/metrics` |
| trace 专用 | `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://collector:9318/v1/traces` | 原样 |
| 默认端口 | `OTEL_EXPORTER_OTLP_ENDPOINT=http://collector` | `http://collector:80/v1/traces`（https → 443） |

### 6.4 mode 语义与配置来源

| mode | 本地落盘 | 远程上报 |
|---|---|---|
| `off` | ❌ | ❌ |
| `local`（默认） | ✅ | ❌ |
| `otlp` | ✅ | ✅（**endpoint 为空则退化为 `local` 语义**） |

- **env-only**：本期不新增 `internal/config` 的 TOML 段（该包现无任何 telemetry/otel 配置项，加段会牵动 golden 测试与 `config-guide.md`）。
- `otlp` 缺 endpoint 时：**不报错、不 panic**（telemetry 禁写 stdout），退化为 `local` 行为，并通过 `Enabled()`/metric 可观测。

---

## 7. 详细设计

### 7.1 配置解析（改 `internal/telemetry/config.go`）

- `Config` 结构体新增字段（零值回落到 env）：
  - `TraceEndpoint string` / `MetricsEndpoint string`
  - `Headers map[string]string`
  - `Timeout time.Duration`
  - `Compression string`（`gzip` / `""`）
  - `Insecure bool`
  - `CAPEM string` / `ClientCertPEM string` / `ClientKeyPEM string`
  - `ResourceAttrs map[string]string`
- `resolveConfig`：把 `mode=otlp` 的 `TODO(P2)` 分支替换为真正的「装配 exporter 配置」；保留 `switch` 白名单（其它值回退 `local`）。
- 新增 `resolveOTLPEndpoints()`：按 §6.2 优先级算出最终的 `tracesURL` / `metricsURL`（含补 scheme、补 `/v1/...` 路径的规则）。
- `runtimeState` 增加 `exporter *exporter` 字段；`buildState` 在 `mode==otlp` 且 endpoint 可用时创建 exporter。
- 证书读取失败：**禁用 TLS 配置并计数丢弃**（不 panic、不写 stdout）。
- **注意**：`encodeEnvelope` 的 resource 现在写死 `service.name=yagent`（`otlp.go:30-33`）。改为由包级生效配置生成 resource 属性列表（`OTEL_SERVICE_NAME` > `OTEL_RESOURCE_ATTRIBUTES` > 默认 `yagent`），`encodeEnvelope` 内部取用 —— 这样本地 `<key>.jsonl` 与远程请求的 resource 一致，且不改 `writeEnvelope` 签名。

### 7.2 新增文件 `internal/telemetry/otlp_export.go`（同包，`package telemetry`）

```go
const (
    exportQueueBatches  = 16               // 有界队列：批数
    exportMaxRetries    = 3                // 单批最大重试次数
    exportTimeout       = 10 * time.Second // 单请求默认超时（可被 OTEL_EXPORTER_OTLP_TIMEOUT 覆盖）
    exportDroppedMetric = "yagent.telemetry.export_dropped"
)

type exportItem struct {
    kind    string // "traces" | "metrics"
    payload []byte // 已编码的 OTLP JSON 请求体
    n       int    // 批内数据点数
}

type exporter struct {
    client     *http.Client
    tracesURL  string
    metricsURL string
    headers    map[string]string
    gzip       bool
    timeout    time.Duration
    ch         chan exportItem
    stopCh     chan struct{}
    done       chan struct{}
    dropped    atomic.Int64
}
```

- 构造：`newExporter(cfg resolvedOTLPConfig) *exporter`（不建立连接，纯构造）。
- 启动：`exporter.start()` → `supervise.Root().Go("telemetry/otlp-export", func(context.Context) { e.run() })`（**禁止裸 `go`**）。
- 投递：`func (e *exporter) enqueue(item exportItem)` → `select { case e.ch <- item: default: e.dropped.Add(1) }`（**非阻塞**，与 `store.enqueue` 同风格）。
- `run()`：
  1. 从 `ch` 取 item（`stopCh` 关闭后走排空分支）；
  2. `POST` 到对应 URL：`Content-Type: application/json`；`gzip` 时加 `Content-Encoding: gzip` 并压缩 body；附加 `headers`；每次请求使用 `timeout` 派生 ctx；
  3. 非 2xx 或网络错误 → 指数退避重试（`500ms → 1s → 2s`，上限 3 次；退避用 `select` 监听 `stopCh` 以便打断）；
  4. 最终失败 → `e.dropped.Add(1)`（**不打日志**）；
  5. `defer close(e.done)`。
- `shutdown(ctx)`：`close(stopCh)` → 等 `<-done`（可被 ctx 打断） → 返回 `ctx.Err()`；`sync.Once` + nil/幂等保护。
- 客户端：`&http.Client{Timeout: cfg.Timeout, Transport: &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 30*time.Second}}`，TLS 由 `tls.Config`（CA / mTLS）装配。
- **关键**：`http.Client.Timeout` 必须设置，因为 supervisor Root 域 `ctx` **永不取消**（`internal/supervise/supervise.go:80`）。

### 7.3 接线（改 `internal/telemetry/store.go`）

在 `flush(batch []record)` 内：

```go
var newSpans []otlpSpan
var newMetrics []metricJSON
for _, rec := range batch {
    if rec.Span != nil {
        key := traceFileKey(rec.Session, date)
        before := len(s.spanFiles[key])
        s.spanFiles[key] = append(s.spanFiles[key], spanToOTLP(rec.Span))
        newSpans = append(newSpans, s.spanFiles[key][before:]...)
        touched[key] = true
    }
    if rec.Metric != nil {
        newMetrics = append(newMetrics, *rec.Metric)
        // …原有 NDJSON 编码到 bytes.Buffer（不变）
    }
}
// …原有：appendMetrics + 每个 touched key 的 writeEnvelope（不变）

if s.exp != nil {
    if len(newSpans) > 0 {
        if payload, err := encodeEnvelope(newSpans); err == nil {
            s.exp.enqueue(exportItem{kind: "traces", payload: payload, n: len(newSpans)})
        } else {
            s.exp.dropped.Add(1)
        }
    }
    if len(newMetrics) > 0 {
        if payload, err := encodeMetricsEnvelope(newMetrics); err == nil {
            s.exp.enqueue(exportItem{kind: "metrics", payload: payload, n: len(newMetrics)})
        } else {
            s.exp.dropped.Add(1)
        }
    }
}
```

> 现有 `writeEnvelope` 会整份重写 `<key>.jsonl`（含历史 span），**绝不能**直接 POST 该文件，否则历史数据会重复上报。必须用上面的 `before/after` 切出本批新增。

### 7.4 新增文件 `internal/telemetry/metric_otlp.go` — OTLP metric 编码

现有 metric 是自定义 NDJSON，**必须新写** `ExportMetricsServiceRequest` 编码器（结构：`resourceMetrics[0].scopeMetrics[0].metrics[].{name, unit?, <sum|gauge|histogram>}{dataPoints[]}`）。复用 `attrsToOTLP`（`otlp.go:223`）把 `labels` 转 attributes、`tsToUnixNano`（`otlp.go:189`）转时间戳、`otlpScopeName` 作 scope。

语义映射：

| yagent 原语 | OTLP 编码 | 说明 |
|---|---|---|
| `AddCounter(name, delta, labels)`（`meter.go:75`，delta） | `Sum{isMonotonic:true, aggregationTemporality: DELTA(1)}`，dataPoint `{timeUnixNano, attributes, asInt:"<delta>"}` | 与本地 delta 语义一致；OTLP JSON 的 int64 用字符串 |
| `RecordHistogram(name, value, labels)`（`meter.go:90`，单观测值） | `Histogram{aggregationTemporality: DELTA(1)}`，dataPoint `{count:"1", sum: value, bucketCounts:["1"], explicitBounds: [], timeUnixNano, attributes}` | 单观测 → 单 catch-all 桶（`explicitBounds` 为空即唯一无限上界桶） |
| `SetGauge(name, value, labels)`（`meter.go:105`） | `Gauge`，dataPoint `{asDouble: value, timeUnixNano, attributes}` | 一一对应 |

另：`yagent.telemetry.dropped` 与新增的 `yagent.telemetry.export_dropped` 也走同一条 metric 上报路径。

### 7.5 生命周期（改 `internal/telemetry/store.go`、`internal/app/app.go`）

1. `(*store).shutdown(ctx)` 现有流程不变（排空队列 → flush 本地 → 关文件），**末尾追加** `s.exp.shutdown(ctx)`（若存在）。
2. `Shutdown` 仍幂等（`stopOnce`），`exp.shutdown` 用独立 `sync.Once`。
3. **`internal/app/app.go:848` 改为限时 context**（对齐 `config.go:214-222` 的 5s 先例）：

```go
shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()
_ = telemetry.Shutdown(shutdownCtx)
```

4. 语义保证：退出时**尽力**把已入队批次发完，超时即弃（`export_dropped` 计数），进程不悬挂。

---

## 8. 改动清单

| # | 文件 | 操作 | 要点 |
|---|---|---|---|
| 1 | `internal/telemetry/config.go` | 改 | `Config` 增 endpoint/headers/timeout/compression/TLS/resource 字段；`resolveConfig` 实现 `otlp` 分支；新增 env 解析与 URL 归一等纯函数 |
| 2 | `internal/telemetry/otlp_export.go` | **新增** | exporter：有界队列、supervise goroutine、HTTP POST、gzip、退避重试、超时、drop 计数、`shutdown` |
| 3 | `internal/telemetry/metric_otlp.go` | **新增** | `encodeMetricsEnvelope([]metricJSON)` OTLP metric JSON 编码（§7.4 映射表） |
| 4 | `internal/telemetry/store.go` | 改 | `flush` 切「本批新增」span/metric 并 `enqueue`；`start()` 启动 exporter；`shutdown` 追加 exporter 关闭 |
| 5 | `internal/telemetry/otlp.go` | 改 | resource 属性从写死 `service.name=yagent` 提升为按生效配置生成（`OTEL_SERVICE_NAME` > `OTEL_RESOURCE_ATTRIBUTES` > 默认），本地/远程一致 |
| 6 | `internal/app/app.go` | 改 | `:848` `Shutdown` 传 `context.WithTimeout(…, 5s)` |
| 7 | `internal/telemetry/*_test.go` | 新增/改 | `httptest` 覆盖：endpoint 拼接、路径/端口、headers、gzip、重试、满队列 drop、TLS（自签）、Shutdown 有界 |
| 8 | `docs/config-guide.md` | 改 | 补 `YAGENT_TELEMETRY=otlp` 与 `OTEL_EXPORTER_OTLP_*` 配置表 + 最小示例 |

> 不需要新增 `internal/` 包，不需要改 `go.mod`，不触碰 `internal/blueprint` 的 golden 数字（同包新文件不改变片数与跨包边）。

---

## 9. 里程碑与验收

| 里程碑 | 内容 | 验收标准 |
|---|---|---|
| **M1 配置面** | env 解析、URL 归一、`Config` 扩字段、`otlp` 分支生效 | 单测：通用 endpoint → 拼 `/v1/traces`；signal-specific → 原样；无 scheme + `INSECURE` 补 scheme；`HEADERS` 解析；`mode=otlp` 无 endpoint → 退化为 local 且不 panic |
| **M2 trace 上报** | exporter 骨架 + 复用 `encodeEnvelope` + store 接线 | `httptest` 收到 POST JSON，`resourceSpans[].scopeSpans[].spans[]` 数量 = 本批新增；旧历史 span **不**重复发送 |
| **M3 metric 上报** | `metric_otlp.go` + 接线 | 单测断言 counter→Sum(DELTA)、histogram→count=1、gauge→Gauge；labels→attributes |
| **M4 生命周期** | 有界 `Shutdown`/排空、`app.go:848` 限时 | 用阻塞不响应的 httptest 验证退出 ≤5s 且进程不悬挂；重复 Shutdown 幂等 |
| **M5 验证与文档** | 全量测试、门禁脚本、collector 联调、文档 | `go test ./...` 绿；`scripts/check_no_bare_go.sh`、`check_no_inline_atomic_write.sh` 绿；blueprint golden 绿；本地 collector 实收 trace+metric |

依赖顺序：M1 → M2 → (M3 可与 M4 并行) → M4 → M5。

---

## 10. 验证方案

1. **单测（主力）**：`httptest.NewServer` 断言 `r.URL.Path`（`/v1/traces`、`/v1/metrics`）、`Content-Type`、`Authorization` 等 header、gzip 解压后 JSON body。
2. **决定性快速验证（现有产物直接可测）**：落盘信封本身就是合法请求体，可用 curl 直测远端接收能力：
   ```bash
   curl -v -X POST -H 'Content-Type: application/json' \
     --data-binary @~/.yagent/data/traces/<key>.jsonl \
     http://collector.example.com:9318/v1/traces
   ```
3. **端到端联调**：起一个本地 collector（如 `otelcol` 的 `otlphttp` receiver + `logging` exporter，或 Jaeger/Tempo 的 OTLP HTTP 入口），设 `YAGENT_TELEMETRY=otlp` + `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318`，跑一次 agent 会话，确认 collector 收到 `service.name` 与 `gen_ai.*` span 及 metric。
4. **故障注入**：collector 停掉/黑洞地址 → 队列满 → `export_dropped` 增长，本地 `<key>.jsonl` 仍完整写入；退出仍 ≤5s。
5. **门禁**：`go vet ./...`、`go test ./...`、`scripts/check_no_bare_go.sh`、`scripts/check_no_inline_atomic_write.sh`、`internal/blueprint` golden 测试。

---

## 11. 风险与缓解

| 风险 | 影响 | 缓解 |
|---|---|---|
| 远端不可用 / 重试耗尽 | 丢失该批远程数据 | 本地落盘不受影响；`export_dropped` 计数可观测；**回滚开关**：`YAGENT_TELEMETRY=local` 立即停掉远程路径 |
| writer goroutine 被网络阻塞 | 落盘停摆 → 4096 队列打满 → 全量丢 | 硬性设计：writer 只做**非阻塞入队**，网络全在独立 goroutine |
| 退出悬挂 | 进程卡死 | `http.Client.Timeout` + `app.go:848` 限时 ctx + `exporter.shutdown(ctx)` 有界排空 |
| 违反 import / 裸 go 门禁 | CI 红灯 | 只用标准库，goroutine 走 `supervise.Root().Go`；改完即跑门禁脚本 |
| 泄漏 token | 安全问题 | headers 不入文件、不进 metric、不写 stdout |
| 端口/路径写错（最常见） | 请求 404 | 文档强调：**通用 endpoint 不写路径**（自动拼），**signal-specific 必须自己写 `/v1/traces`** |
| 只想 gRPC 4317 的 collector | 无法直连 | 采集端开 OTLP/HTTP receiver（任意端口），由 Collector 内部转发 |
| resource 属性变更影响本地文件 golden 测试 | 测试红灯 | M1 同步更新本地 `<key>.jsonl` 相关断言 |

---

## 12. 待确认决策（需评审）

1. 是否允许把 `internal/app/app.go:848` 的 `context.Background()` 改为 5s 限时 context？
2. `internal/config` 是否需要将来接 TOML 遥测段（本期 env-only）？
3. histogram 单观测的映射是否接受「count=1、sum=value、单 catch-all 桶」（替代：本地聚合后再发，或降级为 Gauge）？
4. `mode=otlp` 是否应强制双写本地（本方案：是）；是否需要额外的 `remote-only` 模式？

---

## 13. 附录

### 附录 A：OTLP 规范要点（来自官方文档，实现时照此编码）

- 默认端口：**OTLP/HTTP 4318**，OTLP/gRPC 4317；任意端口通过 endpoint 的 `host:port` 指定；端口缺失时 `http→80`、`https→443`。
- **通用** `OTEL_EXPORTER_OTLP_ENDPOINT`：HTTP 下 SDK **自动追加** `v1/traces` / `v1/metrics` / `v1/logs`；gRPC 下是 target，**不要**加路径。
- **signal-specific** `OTEL_EXPORTER_OTLP_<SIGNAL>_ENDPOINT`：**原样使用**，无 path 归一化为 `/`，**不**自动拼路径。
- 优先级：signal-specific **>** 通用；程序化配置 **>** 环境变量。
- `OTEL_EXPORTER_OTLP_HEADERS` 格式 `key1=value1,key2=value2`（W3C Baggage 风格，不支持分号 metadata）。
- `OTEL_EXPORTER_OTLP_TIMEOUT` 默认 `10000`（ms）；`OTEL_EXPORTER_OTLP_COMPRESSION` 支持 `gzip` / `none`。
- `OTEL_EXPORTER_OTLP_INSECURE` 默认 `false`；**OTLP/HTTP 以 endpoint 的 scheme 为准**，insecure 仅对不带 scheme 的 gRPC endpoint 生效。
- `OTEL_SERVICE_NAME` 优先于 `OTEL_RESOURCE_ATTRIBUTES` 中的 `service.name`；`OTEL_RESOURCE_ATTRIBUTES` 为逗号分隔 `k=v`。
- 生命周期规范：Exporter 必须实现 Export / Shutdown / ForceFlush；`Shutdown` 只调一次、**不得无限阻塞**；TracerProvider Shutdown 后不再接收数据。

### 附录 B：参考链接

| 页面 | URL |
|---|---|
| OTLP Exporter 协议规范 | https://opentelemetry.io/docs/specs/otel/protocol/exporter/ |
| OTLP Exporter 配置（默认端口 4317/4318） | https://opentelemetry.io/docs/languages/sdk-configuration/otlp-exporter/ |
| SDK 环境变量规范 | https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/ |
| Go Exporters 总览 | https://opentelemetry.io/docs/languages/go/exporters/ |
| pkg.go.dev otlptracehttp | https://pkg.go.dev/go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp |
| pkg.go.dev otlptracegrpc | https://pkg.go.dev/go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc |
| Trace SDK 规范（Shutdown / ForceFlush） | https://opentelemetry.io/docs/specs/otel/trace/sdk/ |
| 仓库内既有观测设计（P2 计划） | `docs/agent-observability-design.md:408-412` |

### 附录 C：代码事实速查（实现时定位用）

| 事实 | 位置 |
|---|---|
| `mode=otlp` TODO 空壳 | `internal/telemetry/config.go:91-93` |
| 4 个现有 env | `internal/telemetry/config.go:59-62` |
| `Config` 结构体 | `internal/telemetry/config.go:42-56` |
| `encodeEnvelope` | `internal/telemetry/otlp.go:120` |
| `otlpSpan` 结构 | `internal/telemetry/otlp.go:64-76` |
| `attrsToOTLP` / `anyValueOf` / `tsToUnixNano` | `internal/telemetry/otlp.go:223 / 243 / 189` |
| 队列/批常量 | `internal/telemetry/store.go:21-31` |
| `flush()` | `internal/telemetry/store.go:218-290` |
| 追加 span 并整份重写 | `internal/telemetry/store.go:250-258, 332-347` |
| writer goroutine 启动 | `internal/telemetry/store.go:151-158` |
| `store.shutdown` / `telemetry.Shutdown` | `internal/telemetry/store.go:391-410 / 457-468` |
| metric record 结构 | `internal/telemetry/store.go:44-69` |
| `AddCounter` / `RecordHistogram` / `SetGauge` | `internal/telemetry/meter.go:75 / 90 / 105` |
| `supervise.Root().Go` / Root 域 ctx 永不取消 | `internal/supervise/supervise.go:79 / 116 / 80` |
| `app.Close` 无超时 Shutdown | `internal/app/app.go:848` |
| 5s 超时先例 | `internal/telemetry/config.go:214-222` |
| blueprint golden 数字 | `internal/blueprint/scan_golden_test.go:52 / 143` |
