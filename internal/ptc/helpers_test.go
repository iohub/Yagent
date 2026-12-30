package ptc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"yagent/internal/toolspec"
)

// testRoot 把 rootDir 指到 t.TempDir()：测试绝不能写真实 /tmp/ptc。
// 包内 var 被改 → 这些测试不能 t.Parallel()（本包测试全部串行）。
func testRoot(t *testing.T) string {
	t.Helper()
	old := rootDir
	root := filepath.Join(t.TempDir(), "ptc")
	rootDir = root
	t.Cleanup(func() { rootDir = old })
	return root
}

// testProject 是一个假的 projectPath：它只参与 projectid.Compute，不是真实目录。
const testProject = "/Users/ydl/iohub/yagent"

// testCatalogEntries 是测试用的工具目录夹具：形状与 docs/ptc-design.md 的 read_file
// 示例一致（params + output 都对得上 runner 的 L3/L4 检查）。
func testCatalogEntries() []toolspec.PTCatalogEntry {
	return []toolspec.PTCatalogEntry{
		{
			Name:        "read_file",
			Description: "读取文件（带行号窗口）",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target_file": map[string]interface{}{"type": "string"},
					"start_line":  map[string]interface{}{"type": "integer", "minimum": float64(1)},
					"max_lines":   map[string]interface{}{"type": "integer", "minimum": float64(1), "maximum": float64(500)},
				},
				"required": []interface{}{"target_file"},
			},
			Output: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"content":     map[string]interface{}{"type": "string"},
					"lines":       map[string]interface{}{"type": "integer"},
					"start_line":  map[string]interface{}{"type": "integer"},
					"end_line":    map[string]interface{}{"type": "integer"},
					"total_lines": map[string]interface{}{"type": "integer"},
					"truncated":   map[string]interface{}{"type": "boolean"},
					"warning":     map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "search_by_regex",
			Description: "正则搜索",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query":            map[string]interface{}{"type": "string", "minLength": float64(1)},
					"search_directory": map[string]interface{}{"type": "string"},
					"mode":             map[string]interface{}{"type": "string", "enum": []interface{}{"literal", "regex"}},
				},
				"required": []interface{}{"query"},
			},
			Output: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"matches": map[string]interface{}{"type": "array"},
					"count":   map[string]interface{}{"type": "integer"},
				},
			},
		},
	}
}

func testManifest() Manifest { return BuildManifest(testCatalogEntries()) }

// requirePython 在 PATH 上没有 python3 时跳过并说明原因（ADR-15：缺解释器是正常降级）。
// 跳过放在 helper 里而不是 Test 函数体第一层（check_test_hygiene 的规则 2）。
func requirePython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("PATH 上没有 python3：跳过真实 runner 冒烟（缺解释器是正常降级）")
	}
}

// requireRunner 把 runner 指到仓库的 dist/bin/ptc_runner.py 并确认它存在。
func requireRunner(t *testing.T) {
	t.Helper()
	requirePython(t)
	abs, err := filepath.Abs(filepath.Join("..", "..", "dist", "bin", "ptc_runner.py"))
	if err != nil {
		t.Fatalf("解析 dist/bin/ptc_runner.py 绝对路径失败：%v", err)
	}
	if _, statErr := os.Stat(abs); statErr != nil {
		t.Skipf("缺少 %s：跳过真实 runner 冒烟", abs)
	}
	old := runnerPathOverride
	runnerPathOverride = abs
	t.Cleanup(func() { runnerPathOverride = old })
}

// fakePort 是 PTCPort 的测试实现：记录调用，回答由 reply 决定。
type fakePort struct {
	mu    sync.Mutex
	calls []string
	reply func(name, argsJSON string) (interface{}, error)
}

func (f *fakePort) PTCManifest() []toolspec.PTCatalogEntry { return nil }

func (f *fakePort) PTCCall(ctx context.Context, name, argsJSON string) (interface{}, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name+"|"+argsJSON)
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.reply != nil {
		return f.reply(name, argsJSON)
	}
	return map[string]interface{}{"content": "hello", "lines": 3}, nil
}

func (f *fakePort) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// writeRaw 绕开 WriteScript 直接把脚本写进受加固的目录（不写 state.json，
// 用来测「没有缓存时一定重新校验」）。
func writeRaw(t *testing.T, name, source string) *Paths {
	t.Helper()
	p, err := Resolve(testProject, name)
	if err != nil {
		t.Fatalf("Resolve(%s)：%v", name, err)
	}
	if err := writeFileAtomic(p.Script, []byte(source), 0o600); err != nil {
		t.Fatalf("写脚本 %s：%v", name, err)
	}
	return p
}
