package telemetry

import (
	"context"
	"testing"
)

// initTestLocal 用本地模式把遥测指到 t.TempDir()（测试绝不碰 ~/.yagent）。
func initTestLocal(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY", "local")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "")
	if err := Init(Config{Dir: dir}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })
	return dir
}

// readJSONLines 读取 dir 下全部落盘并还原成「行形状」的 map 切片：<session_id>.jsonl /
// <date>.jsonl 的 OTLP 信封解回 span 行（type:"span"）、<date>.metrics.jsonl 逐行解析成
// metric 行（type:"metric"）。解码本身在 ReadTraceLines 里（生产侧导出的解码器），
// 测试只负责把错误变成 Fatal。
func readJSONLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	lines, err := ReadTraceLines(dir)
	if err != nil {
		t.Fatalf("读 trace 落盘: %v", err)
	}
	return lines
}
