package telemetry

//

import (
	"context"
	"testing"
)

func ptcMetricRows(t *testing.T, dir, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, ln := range readJSONLines(t, dir) {
		if ln["type"] != "metric" {
			continue
		}
		m, ok := ln["metric"].(map[string]any)
		if !ok {
			t.Fatalf("metric 行缺载荷：%v", ln)
		}
		if m["name"] == name {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		t.Fatalf("没有找到指标 %q（已落盘 %d 行）", name, len(readJSONLines(t, dir)))
	}
	return out
}

func ptcRowLabels(row map[string]any) map[string]any {
	l, _ := row["labels"].(map[string]any)
	if l == nil {
		return map[string]any{}
	}
	return l
}

func TestPTCMetricsWhitelistAndValues(t *testing.T) {
	dir := initTestLocal(t)
	before := DroppedLabels()

	RecordPTCSurface(PTCStageExposed, "coding")
	RecordPTCSurface("not-a-stage", "security_auditor")
	RecordPTCToolCall("ptc_run", PTCOutcomeOK)
	RecordPTCToolCall("ptc_check", PTCOutcomeError)
	RecordPTCToolCall("inventory", PTCOutcomeOK)

	RecordPTCCheckFailure("UnknownResultField")
	RecordPTCCheckFailure("SomeFutureKind")
	RecordPTCAuth(PTCOutcomeRequired)
	RecordPTCAuth(PTCOutcomeNotRequired)
	RecordPTCRunStats(3, 128)

	if got := DroppedLabels(); got != before {
		t.Fatalf("PTC 指标把标签丢了：DroppedLabels() %d → %d（新标签键没进白名单？）", before, got)
	}
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	surface := ptcMetricRows(t, dir, MetricPTCSurfaceTotal)
	if len(surface) != 2 {
		t.Fatalf("%s 行数 = %d, want 2", MetricPTCSurfaceTotal, len(surface))
	}
	if surface[0]["kind"] != "counter" {
		t.Errorf("%s kind = %v, want counter", MetricPTCSurfaceTotal, surface[0]["kind"])
	}
	l0, l1 := ptcRowLabels(surface[0]), ptcRowLabels(surface[1])
	if l0[LabelPTCStage] != PTCStageExposed || l0[LabelPTCProfile] != "coding" {
		t.Errorf("exposed/coding 的标签不对：%v", l0)
	}
	if l1[LabelPTCStage] != "unknown" || l1[LabelPTCProfile] != "custom" {
		t.Errorf("未知 stage / 自定义画像应归一成 unknown/custom，得到 %v", l1)
	}

	toolCalls := ptcMetricRows(t, dir, MetricPTCToolCallsTotal)
	if len(toolCalls) != 3 {
		t.Fatalf("%s 行数 = %d, want 3", MetricPTCToolCallsTotal, len(toolCalls))
	}
	gotPairs := map[string]bool{}
	for _, row := range toolCalls {
		l := ptcRowLabels(row)
		gotPairs[l[LabelPTCTool].(string)+"/"+l[LabelPTCOutcome].(string)] = true
		if row["value"] != float64(1) {
			t.Errorf("counter delta = %v, want 1", row["value"])
		}
	}
	for _, want := range []string{"ptc_run/ok", "ptc_check/error", "other/ok"} {
		if !gotPairs[want] {
			t.Errorf("缺少 %s 这一次（实际 %v）：脚本名之类的非常量值必须归一成 other", want, gotPairs)
		}
	}

	failures := ptcMetricRows(t, dir, MetricPTCCheckFailuresTotal)
	if len(failures) != 2 {
		t.Fatalf("%s 行数 = %d, want 2", MetricPTCCheckFailuresTotal, len(failures))
	}
	if k := ptcRowLabels(failures[0])[LabelPTCDiagKind]; k != "UnknownResultField" {
		t.Errorf("首个诊断 kind = %v, want UnknownResultField", k)
	}
	if k := ptcRowLabels(failures[1])[LabelPTCDiagKind]; k != "other" {
		t.Errorf("未知诊断 kind 应归一成 other，得到 %v", k)
	}

	auth := ptcMetricRows(t, dir, MetricPTCAuthTotal)
	if len(auth) != 2 {
		t.Fatalf("%s 行数 = %d, want 2", MetricPTCAuthTotal, len(auth))
	}
	if o := ptcRowLabels(auth[0])[LabelPTCOutcome]; o != PTCOutcomeRequired {
		t.Errorf("auth 第一条 outcome = %v, want required", o)
	}
	if o := ptcRowLabels(auth[1])[LabelPTCOutcome]; o != PTCOutcomeNotRequired {
		t.Errorf("auth 第二条 outcome = %v, want not_required", o)
	}

	if row := ptcMetricRows(t, dir, MetricPTCRunToolCalls)[0]; row["value"] != float64(3) || row["kind"] != "histogram" {
		t.Errorf("%s = %v (kind %v), want histogram 3", MetricPTCRunToolCalls, row["value"], row["kind"])
	}
	if row := ptcMetricRows(t, dir, MetricPTCRunEmitBytes)[0]; row["value"] != float64(128) {
		t.Errorf("%s = %v, want 128", MetricPTCRunEmitBytes, row["value"])
	}
	for _, name := range []string{MetricPTCRunToolCalls, MetricPTCRunEmitBytes} {
		if l := ptcRowLabels(ptcMetricRows(t, dir, name)[0]); len(l) != 0 {
			t.Errorf("%s 不该带标签（没有脚本名这种维度），得到 %v", name, l)
		}
	}
}

func TestPTCProfileAndDiagKindLabels(t *testing.T) {
	profiles := map[string]string{
		"coding":                         "coding",
		" Director ":                     "director",
		"":                               "unknown",
		"security_auditor":               "custom",
		"some-long-model-generated-name": "custom",
	}
	for in, want := range profiles {
		if got := PTCProfileLabel(in); got != want {
			t.Errorf("PTCProfileLabel(%q) = %q, want %q", in, got, want)
		}
	}
	kinds := map[string]string{
		"UnknownResultField": "UnknownResultField",
		" Syntax ":           "Syntax",
		"":                   "other",
		"BrandNewKind":       "other",
	}
	for in, want := range kinds {
		if got := PTCDiagKindLabel(in); got != want {
			t.Errorf("PTCDiagKindLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
