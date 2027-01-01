package telemetry

import (
	"context"
	"testing"
)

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

func readJSONLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	lines, err := ReadTraceLines(dir)
	if err != nil {
		t.Fatalf("读 trace 落盘: %v", err)
	}
	return lines
}
