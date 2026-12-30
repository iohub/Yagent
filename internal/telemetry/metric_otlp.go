package telemetry

// metric_otlp.go — OTLP metric 编码器（设计文档 §7.4，里程碑 M3）。
//
// 本地 metric 落盘是自定义 NDJSON（{ts,service,type,metric:{name,kind,value,labels}}），
// 远程上报要的是标准 OTLP `ExportMetricsServiceRequest` JSON —— 两者形状不同，所以必须
// 在这里做一次编码。语义映射：
//
//	AddCounter(delta)     → Sum{isMonotonic:true, aggregationTemporality:DELTA}，
//	                        dataPoint.asInt = delta（OTLP JSON 的 int64 用字符串）
//	RecordHistogram(v)    → Histogram{aggregationTemporality:DELTA}，count=1、sum=v、
//	                        bucketCounts=["1"]、explicitBounds=[]（单观测 → 唯一无限上界桶）
//	SetGauge(v)           → Gauge，dataPoint.asDouble = v
//
// resource 与 scope 与 trace 信封完全一致（resourceAttributes() / otlpScopeName）：
// 本地 <key>.jsonl 与远程请求的 resource 必须是同一份生效配置（§7.1）。
//
// 纪律同 otlp.go：只依赖标准库、不出现 GenAI 属性名字面量、输出稳定（属性按键名排序）。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"
)

const (
	// otlpTemporalityDelta 是 OTLP AggregationTemporality 的 DELTA 取值（1）。
	// 本地 counter 存 delta、histogram 存单观测，DELTA 口径与本地语义一致。
	otlpTemporalityDelta = 1
)

// metricSample 是一条待导出的 metric 样本：metricJSON 自身**没有时间戳**，时间戳在
// 记录层的 record.TS，所以样本必须带着 ts 一起进编码器。
type metricSample struct {
	ts string
	m  metricJSON
}

// otlpMetricsEnvelope 是 OTLP ExportMetricsServiceRequest 的 JSON 形状。
type otlpMetricsEnvelope struct {
	ResourceMetrics []otlpResourceMetrics `json:"resourceMetrics"`
}

type otlpResourceMetrics struct {
	Resource     otlpResource       `json:"resource"`
	ScopeMetrics []otlpScopeMetrics `json:"scopeMetrics"`
}

type otlpScopeMetrics struct {
	Scope   otlpScope    `json:"scope"`
	Metrics []otlpMetric `json:"metrics"`
}

// otlpMetric 是一条 metric：sum / gauge / histogram 三选一（指针判空即"没选它"）。
type otlpMetric struct {
	Name      string               `json:"name"`
	Unit      string               `json:"unit,omitempty"`
	Sum       *otlpMetricSum       `json:"sum,omitempty"`
	Gauge     *otlpMetricGauge     `json:"gauge,omitempty"`
	Histogram *otlpMetricHistogram `json:"histogram,omitempty"`
}

type otlpMetricSum struct {
	DataPoints             []otlpNumberDataPoint `json:"dataPoints"`
	IsMonotonic            bool                  `json:"isMonotonic"`
	AggregationTemporality int                   `json:"aggregationTemporality"`
}

type otlpMetricGauge struct {
	DataPoints []otlpNumberDataPoint `json:"dataPoints"`
}

type otlpMetricHistogram struct {
	DataPoints             []otlpHistogramDataPoint `json:"dataPoints"`
	AggregationTemporality int                      `json:"aggregationTemporality"`
}

// otlpNumberDataPoint 是 Sum / Gauge 的数据点。Attributes 不带 omitempty：空标签序列化成
// [] 而不是缺字段（与 trace 信封的 attributes 口径一致）。
type otlpNumberDataPoint struct {
	Attributes   []otlpKeyValue `json:"attributes"`
	TimeUnixNano string         `json:"timeUnixNano"`
	AsInt        string         `json:"asInt,omitempty"`
	AsDouble     *float64       `json:"asDouble,omitempty"`
}

// otlpHistogramDataPoint 是 Histogram 的数据点：单观测 → count="1"、sum=value、
// 唯一 catch-all 桶（bucketCounts=["1"]、explicitBounds=[]）。
type otlpHistogramDataPoint struct {
	Attributes     []otlpKeyValue `json:"attributes"`
	TimeUnixNano   string         `json:"timeUnixNano"`
	Count          string         `json:"count"`
	Sum            *float64       `json:"sum,omitempty"`
	BucketCounts   []string       `json:"bucketCounts"`
	ExplicitBounds []float64      `json:"explicitBounds"`
}

// encodeMetricsEnvelope 把一批 metric 样本编成 OTLP ExportMetricsServiceRequest JSON。
//
// resource 取包级生效的 resource 属性（与 encodeEnvelope 同一份逻辑），scope 固定为
// otlpScopeName。未知 kind 的样本静默跳过；一条可用样本都没有时返回 error（调用方据此
// 计入 export_dropped，不做任何 I/O）。
func encodeMetricsEnvelope(samples []metricSample) ([]byte, error) {
	metrics := make([]otlpMetric, 0, len(samples))
	for i := range samples {
		s := &samples[i]
		if s.m.Name == "" {
			continue
		}
		ts := strconv.FormatInt(tsToUnixNano(s.ts), 10)
		attrs := labelsToOTLP(s.m.Labels)
		switch s.m.Kind {
		case metricKindCounter:
			// counter 在 metricJSON 里以 float64 承载 delta → 编码回十进制整数字符串。
			metrics = append(metrics, otlpMetric{
				Name: s.m.Name,
				Sum: &otlpMetricSum{
					DataPoints: []otlpNumberDataPoint{{
						Attributes:   attrs,
						TimeUnixNano: ts,
						AsInt:        strconv.FormatInt(int64(s.m.Value), 10),
					}},
					IsMonotonic:            true,
					AggregationTemporality: otlpTemporalityDelta,
				},
			})
		case metricKindHistogram:
			v := s.m.Value
			metrics = append(metrics, otlpMetric{
				Name: s.m.Name,
				Histogram: &otlpMetricHistogram{
					DataPoints: []otlpHistogramDataPoint{{
						Attributes:     attrs,
						TimeUnixNano:   ts,
						Count:          "1",
						Sum:            &v,
						BucketCounts:   []string{"1"},
						ExplicitBounds: []float64{},
					}},
					AggregationTemporality: otlpTemporalityDelta,
				},
			})
		case metricKindGauge:
			v := s.m.Value
			metrics = append(metrics, otlpMetric{
				Name: s.m.Name,
				Gauge: &otlpMetricGauge{
					DataPoints: []otlpNumberDataPoint{{
						Attributes:   attrs,
						TimeUnixNano: ts,
						AsDouble:     &v,
					}},
				},
			})
		default:
			// 未知 kind：不生造形状，静默跳过。
			continue
		}
	}
	if len(metrics) == 0 {
		return nil, fmt.Errorf("telemetry: no encodable metric samples")
	}
	env := otlpMetricsEnvelope{ResourceMetrics: []otlpResourceMetrics{{
		Resource: otlpResource{Attributes: resourceAttributes()},
		ScopeMetrics: []otlpScopeMetrics{{
			Scope:   otlpScope{Name: otlpScopeName},
			Metrics: metrics,
		}},
	}}}
	return json.Marshal(env)
}

// labelsToOTLP 把 metric 标签（map[string]string）编成 OTLP KeyValue 列表（按键名排序 →
// 输出稳定）。空标签返回**空切片**而不是 nil：dataPoint.attributes 永远是数组。
func labelsToOTLP(labels map[string]string) []otlpKeyValue {
	out := make([]otlpKeyValue, 0, len(labels))
	if len(labels) == 0 {
		return out
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, otlpKeyValue{Key: k, Value: stringValue(labels[k])})
	}
	return out
}

// metricSampleTS 把一条 metricJSON 的时间兜底成 RFC3339Nano（测试/异常路径用得上）：
// 空 ts 时退化为当前时间，避免整批样本的时间戳退化成 0（1970）。
func metricSampleTS(rec record) string {
	if rec.TS != "" {
		return rec.TS
	}
	return time.Now().Format(time.RFC3339Nano)
}
