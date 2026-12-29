package telemetry

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

// readJSONLines 读取 dir 下全部 jsonl 文件并逐行解析成 map（验证可解析性 + 字段取值）。
func readJSONLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	var out []map[string]any
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("jsonl 行不可解析: %v\n%s", err, line)
			}
			out = append(out, m)
		}
	}
	return out
}
