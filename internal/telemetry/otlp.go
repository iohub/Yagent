package telemetry

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync/atomic"
	"time"
)

// 本文件是本地 span 落盘的 **OTLP JSON 信封**编码层（设计文档 §9 本地存储）。
//
// 为什么是新信封而不是自研 NDJSON：trace 文件要被 agx（agx-tui，按内容识别 OTLP JSON
// 的 GenAI 渲染器）直接打开，而它只认**单文件信封**
//
//	{"resourceSpans":[{"resource":{…},"scopeSpans":[{"scope":{…},"spans":[…]}].}]}
//
// 逐行 NDJSON 一定解析失败。信封的字段名与 AnyValue 形状是**对外契约**（agx-core 的
// otel_json.rs 逐字段读它们）：改任何一处都要先确认下游还能读。
//
// 纪律：
//   - 本文件不出现任何 GenAI 属性名字面量：属性名一律是 spanJSON.Attrs 的原样搬运
//     （全仓唯一允许写 GenAI 属性名的位置是 internal/telemetry/genai/pin.go）；
//   - 不引任何 OTel SDK 依赖：编码全靠本文件的几个 struct（go.mod 不许变）；
//   - 输出稳定：span 按 start 排序、属性按键名排序 —— 同样的输入必得同样的字节，
//     信封是**整份重写**的，不稳定就没法 diff、也没法写断言。

const (
	// otlpScopeName 是 scopeSpans[].scope.name 的固定值（产出这批 span 的 instrumentation 名）。
	otlpScopeName = "yagent.internal.telemetry"
	// otlpServiceNameKey 是 resource 属性里的服务名键（附录 C.5：至少给 service.name，
	// 否则后端/查看器分不清数据来自哪个 Agent）。
	otlpServiceNameKey = "service.name"
	// statusCodeUnset / statusCodeError 是 OTLP Status.code 的取值（0 = UNSET，2 = ERROR）。
	statusCodeUnset = 0
	statusCodeError = 2
)

// otlpEnvelope 是单文件 OTLP JSON trace 信封（顶层 resourceSpans）。
type otlpEnvelope struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes,omitempty"`
}

type otlpScopeSpans struct {
	Scope otlpScope  `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type otlpScope struct {
	Name string `json:"name"`
}

// otlpSpan 是一条 span 的 OTLP JSON 形状。ParentSpanID 为空时**整个字段省略**
// （OTLP 的口径：没有父 span 就是没有该字段，而不是空串）。
type otlpSpan struct {
	TraceID           string         `json:"traceId"`
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId,omitempty"`
	Name              string         `json:"name"`
	Kind              int            `json:"kind"`
	StartTimeUnixNano string         `json:"startTimeUnixNano"`
	EndTimeUnixNano   string         `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue `json:"attributes"`
	Events            []otlpEvent    `json:"events,omitempty"`
	Links             []otlpLink     `json:"links,omitempty"`
	Status            otlpStatus     `json:"status"`
}

type otlpEvent struct {
	TimeUnixNano string         `json:"timeUnixNano"`
	Name         string         `json:"name"`
	Attributes   []otlpKeyValue `json:"attributes,omitempty"`
}

type otlpLink struct {
	TraceID string `json:"traceId"`
	SpanID  string `json:"spanId"`
}

type otlpStatus struct {
	Code    int    `json:"code"`
	Message string `json:"message,omitempty"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

// otlpAnyValue 是 OTLP AnyValue 的 JSON 形状（五选一，指针判空即"没选它"）。
//
// intValue 用**字符串**承载 int64：OTLP JSON 的标准编码（JSON 的 number 放不下 int64
// 精度），agx 会把它归一化回数字。arrayValue 是本包额外支持的一支（[]string 之类的属性，
// 例如 response.finish_reasons 这类数组属性）：agx 不认识它、会安静跳过该属性，不影响其它字段。
type otlpAnyValue struct {
	StringValue *string         `json:"stringValue,omitempty"`
	IntValue    *string         `json:"intValue,omitempty"`
	BoolValue   *bool           `json:"boolValue,omitempty"`
	DoubleValue *float64        `json:"doubleValue,omitempty"`
	ArrayValue  *otlpArrayValue `json:"arrayValue,omitempty"`
}

type otlpArrayValue struct {
	Values []otlpAnyValue `json:"values"`
}

// encodeEnvelope 把当天的 span 编成单文件 OTLP JSON 信封。
//
// span 按 start（数值比较）再按 span_id 排序：同一批 span 必得同一份字节，信封每次
// flush 都是整份重写，顺序不稳就会在磁盘上抖出无意义的 diff。
func encodeEnvelope(spans []otlpSpan) ([]byte, error) {
	sorted := make([]otlpSpan, len(spans))
	copy(sorted, spans)
	sort.SliceStable(sorted, func(i, j int) bool {
		si, sj := sorted[i], sorted[j]
		if si.StartTimeUnixNano != sj.StartTimeUnixNano {
			return startNanos(si.StartTimeUnixNano) < startNanos(sj.StartTimeUnixNano)
		}
		return si.SpanID < sj.SpanID
	})
	env := otlpEnvelope{ResourceSpans: []otlpResourceSpans{{
		Resource: otlpResource{Attributes: resourceAttributes()},
		ScopeSpans: []otlpScopeSpans{{
			Scope: otlpScope{Name: otlpScopeName},
			Spans: sorted,
		}},
	}}}
	return json.Marshal(env)
}

// resourceAttrsSnapshot 是**当前生效**的 resource 属性（OTLP KeyValue 列表，按键名排序）。
// buildState 在 resolve 之后写入；nil = 默认（只有 service.name=yagent）。
// 用原子指针而不是普通变量：flush goroutine 与测试/装配路径可能并发读写（§7.1）。
var resourceAttrsSnapshot atomic.Pointer[[]otlpKeyValue]

// setResourceAttrs 更新生效的 resource 属性（由 buildState 调用）。传空/含空键名时
// 回落到默认（service.name=yagent）。
func setResourceAttrs(attrs map[string]string) {
	m := make(map[string]any, len(attrs))
	for k, v := range attrs {
		if k == "" {
			continue
		}
		m[k] = v
	}
	if len(m) == 0 {
		resourceAttrsSnapshot.Store(nil)
		return
	}
	kv := attrsToOTLP(m)
	resourceAttrsSnapshot.Store(&kv)
}

// resourceAttributes 返回当前生效的 resource 的 OTLP KeyValue 列表。本地 trace 信封
// （encodeEnvelope）与远程 metric 编码（encodeMetricsEnvelope）都调它 —— 本地与远端
// 的 resource 必须一致（§7.1）。未装配过时回落到默认 service.name=yagent。
func resourceAttributes() []otlpKeyValue {
	if kv := resourceAttrsSnapshot.Load(); kv != nil && len(*kv) > 0 {
		return *kv
	}
	return []otlpKeyValue{{Key: otlpServiceNameKey, Value: stringValue(serviceName)}}
}

// startNanos 把 startTimeUnixNano 的十进制字符串解成数值（解不出来按 0 排最前）。
func startNanos(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// spanToOTLP 把一条 span 快照译成 OTLP span。
func spanToOTLP(sp *spanJSON) otlpSpan {
	if sp == nil {
		return otlpSpan{}
	}
	startN := tsToUnixNano(sp.Start)
	endN := tsToUnixNano(sp.End)
	status := otlpStatus{Code: statusCodeUnset}
	if sp.Status == "error" {
		// error_type 落 status.message：OTLP 的 Status 只有 code + message 两个字段，
		// 而 error_type 是 yagent 的一等字段（解码时原样还原回去）。
		status = otlpStatus{Code: statusCodeError, Message: sp.ErrorType}
	}
	out := otlpSpan{
		TraceID:           sp.TraceID,
		SpanID:            sp.SpanID,
		ParentSpanID:      sp.ParentID,
		Name:              sp.Name,
		Kind:              otlpKindOf(sp.Kind),
		StartTimeUnixNano: strconv.FormatInt(startN, 10),
		EndTimeUnixNano:   strconv.FormatInt(endN, 10),
		Attributes:        attrsToOTLP(sp.Attrs),
		Status:            status,
	}
	for _, ev := range sp.Events {
		out.Events = append(out.Events, otlpEvent{
			TimeUnixNano: strconv.FormatInt(tsToUnixNano(ev.Time), 10),
			Name:         ev.Name,
			Attributes:   attrsToOTLP(ev.Attrs),
		})
	}
	for _, l := range sp.Links {
		out.Links = append(out.Links, otlpLink{TraceID: l.TraceID, SpanID: l.SpanID})
	}
	return out
}

// tsToUnixNano 把 RFC3339Nano 时间戳换成 UnixNano（解不出来按 0 = 未设置处理）。
func tsToUnixNano(ts string) int64 {
	if ts == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0
	}
	return t.UnixNano()
}

// otlpKindOf 把 kind 的小写名映射成 OTLP SpanKind 的数值（未知 → 0 = UNSPECIFIED）。
//
// 注意数值口径与 telemetry.SpanKind 的 iota **不同**：OTLP 的 0 是 UNSPECIFIED、
// internal 是 1（SpanKind.String() 的小写名才是两边的公共语言，所以这里按名字映射）。
func otlpKindOf(kind string) int {
	switch kind {
	case "internal":
		return 1
	case "server":
		return 2
	case "client":
		return 3
	case "producer":
		return 4
	case "consumer":
		return 5
	default:
		return 0
	}
}

// attrsToOTLP 把属性 map 编成 OTLP 的 KeyValue 列表（按键名排序 → 输出稳定）。
// 空 map 返回**空切片**而不是 nil：信封里 attributes 永远是数组，不出现 null。
func attrsToOTLP(attrs map[string]any) []otlpKeyValue {
	out := make([]otlpKeyValue, 0, len(attrs))
	if len(attrs) == 0 {
		return out
	}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, otlpKeyValue{Key: k, Value: anyValueOf(attrs[k])})
	}
	return out
}

// anyValueOf 把任意 Go 值译成 OTLP AnyValue。
//
// 兜底策略是"宁可变成字符串也不丢属性"：OTLP 的 AnyValue 只有五种形状，遇到结构体 /
// map / time.Time 这类值时序列化成 JSON 字符串留住信息（绝不 panic —— 遥测是旁路观测）。
func anyValueOf(v any) otlpAnyValue {
	switch x := v.(type) {
	case nil:
		return stringValue("")
	case string:
		return stringValue(x)
	case bool:
		b := x
		return otlpAnyValue{BoolValue: &b}
	case int:
		return intValue(int64(x))
	case int8:
		return intValue(int64(x))
	case int16:
		return intValue(int64(x))
	case int32:
		return intValue(int64(x))
	case int64:
		return intValue(x)
	case uint:
		return intValue(int64(x))
	case uint8:
		return intValue(int64(x))
	case uint16:
		return intValue(int64(x))
	case uint32:
		return intValue(int64(x))
	case uint64:
		return intValue(int64(x))
	case float32:
		f := float64(x)
		return otlpAnyValue{DoubleValue: &f}
	case float64:
		f := x
		return otlpAnyValue{DoubleValue: &f}
	case json.Number:
		return stringValue(x.String())
	case []string:
		vals := make([]otlpAnyValue, 0, len(x))
		for i := range x {
			vals = append(vals, stringValue(x[i]))
		}
		return arrayValue(vals)
	case []any:
		vals := make([]otlpAnyValue, 0, len(x))
		for i := range x {
			vals = append(vals, anyValueOf(x[i]))
		}
		return arrayValue(vals)
	}
	if b, err := json.Marshal(v); err == nil {
		return stringValue(string(b))
	}
	return stringValue(fmt.Sprintf("%v", v))
}

func stringValue(s string) otlpAnyValue { return otlpAnyValue{StringValue: &s} }

// intValue 承载 int64：OTLP JSON 把 int64 写成十进制**字符串**（JSON number 放不下精度）。
func intValue(n int64) otlpAnyValue {
	s := strconv.FormatInt(n, 10)
	return otlpAnyValue{IntValue: &s}
}

func arrayValue(vals []otlpAnyValue) otlpAnyValue {
	return otlpAnyValue{ArrayValue: &otlpArrayValue{Values: vals}}
}
