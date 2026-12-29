package telemetry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 本文件是 OTLP JSON 信封的**解码层**（otlp.go 的逆运算），并导出给各包测试与离线工具用。
//
// 为什么导出：trace 落盘从 NDJSON 换成信封之后，全仓六处测试读取器（telemetry / llm /
// agents / messaging / compression / recovery）原本都是"逐行 json.Unmarshal"。它们要的
// 不是信封本身，而是**原来那套 span 行形状** —— 于是解码收敛到这里一处，测试侧只换
// 读取函数、不重写断言（见 ReadTraceLines）。

// DecodeSpans 把一份 OTLP JSON 信封解回 span 行载荷（字段与 spanJSON 一一对应：
// trace_id / span_id / parent_id / name / kind / start / end / duration_ms / status /
// error_type / attrs / events / links）。
//
// 还原口径：
//   - duration_ms 由 start/end 推算（信封里没有该字段）；
//   - start/end 用 RFC3339Nano（本地时区，与原写入口径一致）；
//   - attrs 把 stringValue/intValue/boolValue/doubleValue 还原成 string/int64/bool/float64
//     （arrayValue 还原成 []any）—— 注意 intValue 是 int64 而不是 float64，与旧 NDJSON
//     逐行 parse 出来的 float64 不同，用到整型属性的断言要按 int64 写。
//
// data 不是信封（没有 resourceSpans 或解析失败）时返回错误。
func DecodeSpans(data []byte) ([]map[string]any, error) {
	if !bytes.Contains(data, []byte(`"resourceSpans"`)) {
		return nil, fmt.Errorf("telemetry: not an OTLP trace envelope (missing resourceSpans)")
	}
	var env otlpEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("telemetry: decode trace envelope: %w", err)
	}
	return spansOfEnvelope(env), nil
}

// spansOfEnvelope 把信封里的 span 摊平并按 start 排序（与写入侧同序）。
func spansOfEnvelope(env otlpEnvelope) []map[string]any {
	out := make([]map[string]any, 0, len(env.ResourceSpans))
	for _, rs := range env.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				out = append(out, otlpSpanToMap(sp))
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		si, _ := out[i]["start"].(string)
		sj, _ := out[j]["start"].(string)
		return si < sj
	})
	return out
}

// otlpSpanToMap 把一条 OTLP span 还原成 spanJSON 的 map 形状。
func otlpSpanToMap(sp otlpSpan) map[string]any {
	startN := startNanos(sp.StartTimeUnixNano)
	endN := startNanos(sp.EndTimeUnixNano)
	status := ""
	errorType := ""
	if sp.Status.Code == statusCodeError {
		status = "error"
		errorType = sp.Status.Message // 写入侧把 error_type 放在 status.message
	}
	events := make([]any, 0, len(sp.Events))
	for _, ev := range sp.Events {
		events = append(events, map[string]any{
			"name":  ev.Name,
			"time":  unixNanoToTS(startNanos(ev.TimeUnixNano)),
			"attrs": attrsFromOTLP(ev.Attributes),
		})
	}
	links := make([]any, 0, len(sp.Links))
	for _, l := range sp.Links {
		links = append(links, map[string]any{"trace_id": l.TraceID, "span_id": l.SpanID})
	}
	return map[string]any{
		"trace_id":    sp.TraceID,
		"span_id":     sp.SpanID,
		"parent_id":   sp.ParentSpanID,
		"name":        sp.Name,
		"kind":        kindNameOf(sp.Kind),
		"start":       unixNanoToTS(startN),
		"end":         unixNanoToTS(endN),
		"duration_ms": float64(endN-startN) / float64(time.Millisecond),
		"status":      status,
		"error_type":  errorType,
		"attrs":       attrsFromOTLP(sp.Attributes),
		"events":      events,
		"links":       links,
	}
}

// unixNanoToTS 把 UnixNano 还原成 RFC3339Nano（本地时区，与 nowTS / snapshotLocked 同口径）。
func unixNanoToTS(n int64) string { return time.Unix(0, n).Format(time.RFC3339Nano) }

// kindNameOf 是 otlpKindOf 的逆映射；0（UNSPECIFIED，含写入侧不认识的 kind）落到 internal
// —— 我们产出的 span 只会有 internal/client 两种，未知值当成最保守的那一种。
func kindNameOf(k int) string {
	switch k {
	case 2:
		return "server"
	case 3:
		return "client"
	case 4:
		return "producer"
	case 5:
		return "consumer"
	default:
		return "internal"
	}
}

// attrsFromOTLP 把 KeyValue 列表还原成属性 map（永远非 nil：空也返回空 map）。
func attrsFromOTLP(kvs []otlpKeyValue) map[string]any {
	out := make(map[string]any, len(kvs))
	for _, kv := range kvs {
		v, ok := anyValueFromOTLP(kv.Value)
		if !ok {
			continue
		}
		out[kv.Key] = v
	}
	return out
}

// anyValueFromOTLP 还原单个 AnyValue；五种形状都没填（空对象）时返回 false（跳过该属性）。
func anyValueFromOTLP(v otlpAnyValue) (any, bool) {
	switch {
	case v.StringValue != nil:
		return *v.StringValue, true
	case v.IntValue != nil:
		n, err := strconv.ParseInt(*v.IntValue, 10, 64)
		if err != nil {
			return *v.IntValue, true // 解不出来就退回字符串，绝不丢属性
		}
		return n, true
	case v.BoolValue != nil:
		return *v.BoolValue, true
	case v.DoubleValue != nil:
		return *v.DoubleValue, true
	case v.ArrayValue != nil:
		vals := make([]any, 0, len(v.ArrayValue.Values))
		for _, item := range v.ArrayValue.Values {
			if got, ok := anyValueFromOTLP(item); ok {
				vals = append(vals, got)
			}
		}
		return vals, true
	default:
		return nil, false
	}
}

// metricsSuffix 是指标文件名后缀：指标始终走 <date>.metrics.jsonl（NDJSON，行形状与
// 改造前完全一致），按本地日期命名、与 session 无关。
const metricsSuffix = ".metrics.jsonl"

// traceSuffix 是 span 信封文件名后缀：span 走 <session_id>.jsonl —— session_id 来自
// ctx 上的 telemetry.WithSessionID（净化后作文件名）；没有 session 的路径（如 HTTP）
// 回退为 <date>.jsonl。文件内容是单文件 OTLP JSON 信封（agx 按内容识别，扩展名无关）。
const traceSuffix = ".jsonl"

// ReadTraceLines 把 dir 下的落盘读成**原来的行形状**（{ts, service, type, span|metric}）：
//
//	<session_id>.jsonl / <date>.jsonl   OTLP 信封 → 每个 span 还原成一行 {type:"span", span:{…}}
//	                                     （ts 取 span 的 start；旧 NDJSON 也照读）
//	<date>.metrics.jsonl                NDJSON     → 原样逐行解析（行形状未变）
//
// 文件顺序按 **mtime 升序**（同一时刻按文件名兜底）：trace 文件按 session_id 命名后，
// 文件名字典序不再等于写入顺序，靠 mtime 保持跨文件的时间先后语义。
// 目录里没有任何文件返回空切片（不报错）：调用方自己决定要不要把它当失败。
func ReadTraceLines(dir string) ([]map[string]any, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("telemetry: read traces dir %s: %w", dir, err)
	}
	type traceFile struct {
		name string
		mod  time.Time
	}
	files := make([]traceFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, metricsSuffix) && !strings.HasSuffix(name, traceSuffix) {
			continue
		}
		var mod time.Time
		if info, err := e.Info(); err == nil {
			mod = info.ModTime()
		}
		files = append(files, traceFile{name: name, mod: mod})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.Before(files[j].mod)
		}
		return files[i].name < files[j].name
	})
	var out []map[string]any
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("telemetry: read %s: %w", path, err)
		}
		if strings.HasSuffix(f.name, metricsSuffix) {
			lines, err := decodeNDJSONLines(data)
			if err != nil {
				return nil, fmt.Errorf("telemetry: %s: %w", f.name, err)
			}
			out = append(out, lines...)
			continue
		}
		lines, err := decodeTraceFile(data)
		if err != nil {
			return nil, fmt.Errorf("telemetry: %s: %w", f.name, err)
		}
		out = append(out, lines...)
	}
	return out, nil
}

// decodeTraceFile 解一份 span 文件：新信封与旧 NDJSON 都认（升级当天的旧文件也能读）。
func decodeTraceFile(data []byte) ([]map[string]any, error) {
	if bytes.Contains(data, []byte(`"resourceSpans"`)) {
		spans, err := DecodeSpans(data)
		if err != nil {
			return nil, err
		}
		lines := make([]map[string]any, 0, len(spans))
		for _, sp := range spans {
			ts, _ := sp["start"].(string)
			lines = append(lines, map[string]any{
				"ts": ts, "service": serviceName, "type": "span", "span": sp,
			})
		}
		return lines, nil
	}
	// 旧格式（逐行 NDJSON）：原样透传，行里本来就是 {type, span|metric}。
	return decodeNDJSONLines(data)
}

// decodeNDJSONLines 逐行解析 NDJSON（空行跳过）。
func decodeNDJSONLines(data []byte) ([]map[string]any, error) {
	var out []map[string]any
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			return nil, fmt.Errorf("jsonl 行不可解析: %w (%s)", err, string(line))
		}
		out = append(out, m)
	}
	return out, nil
}
