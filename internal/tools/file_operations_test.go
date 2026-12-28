package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecuteListDirTruncatesEntries 大目录只列前 maxListDirEntries 条：
// 现场事故是一条 list_dir 列出 6439 个文件 = 422,512 字节 JSON 原样进了 messages，
// 下一步 input_tokens 从 12K 冲到 194K。count 必须与 files 自洽，total/omitted/truncated
// 如实 —— 模型才知道还有多少没被列出来。
func TestExecuteListDirTruncatesEntries(t *testing.T) {
	tmpDir := t.TempDir()
	const n = maxListDirEntries + 37
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("file-%04d.txt", i)
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tool := NewFileOperationsTool(tmpDir)
	res, err := tool.ExecuteListDir(context.Background(), map[string]interface{}{"dir_path": "."})
	if err != nil {
		t.Fatalf("ExecuteListDir: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("Expected map result, got %T", res)
	}
	files, _ := m["files"].([]string)
	if len(files) != maxListDirEntries {
		t.Errorf("len(files) = %d, want %d（只列前 %d 条）", len(files), maxListDirEntries, maxListDirEntries)
	}
	// count 与 files 必须自洽（老契约是 count == len(files)，这里不许变成 total）。
	if count, _ := m["count"].(int); count != len(files) {
		t.Errorf("count = %d, len(files) = %d —— 两者必须自洽", count, len(files))
	}
	if total, _ := m["total"].(int); total != n {
		t.Errorf("total = %d, want %d（真实条目数不能被截断掉）", total, n)
	}
	if omitted, _ := m["omitted"].(int); omitted != n-maxListDirEntries {
		t.Errorf("omitted = %d, want %d", omitted, n-maxListDirEntries)
	}
	if truncated, _ := m["truncated"].(bool); !truncated {
		t.Error("truncated = false, want true")
	}
	note, _ := m["note"].(string)
	if !strings.Contains(note, fmt.Sprintf("省略 %d 项", n-maxListDirEntries)) {
		t.Errorf("note 没有写清省略数量：%q", note)
	}
}

// TestExecuteListDirSmallDirNotTruncated 小目录不受封顶影响：没有省略字段的噪音。
func TestExecuteListDirSmallDirNotTruncated(t *testing.T) {
	tmpDir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tool := NewFileOperationsTool(tmpDir)
	res, err := tool.ExecuteListDir(context.Background(), map[string]interface{}{"dir_path": "."})
	if err != nil {
		t.Fatalf("ExecuteListDir: %v", err)
	}
	m := res.(map[string]interface{})
	files, _ := m["files"].([]string)
	if len(files) != 2 {
		t.Errorf("len(files) = %d, want 2", len(files))
	}
	if truncated, _ := m["truncated"].(bool); truncated {
		t.Error("小目录不该被判为 truncated")
	}
	if omitted, _ := m["omitted"].(int); omitted != 0 {
		t.Errorf("omitted = %d, want 0", omitted)
	}
	if note, ok := m["note"]; ok {
		t.Errorf("小目录不该有 note 字段：%v", note)
	}
}

func TestExecutePrintDirTree(t *testing.T) {
	// Create a temporary directory structure
	tmpDir := t.TempDir()

	// Create some files and directories
	if err := os.Mkdir(filepath.Join(tmpDir, "app"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "app", "main.py"), []byte("print('hello')"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".gitignore"), []byte("*.pyc"), 0644); err != nil {
		t.Fatal(err)
	}

	tool := NewFileOperationsTool(tmpDir)

	result, err := tool.ExecutePrintDirTree(context.Background(), map[string]interface{}{
		"dir_path":  ".",
		"max_depth": float64(2),
	})
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	output := dirTreeOutput(t, result)

	for _, s := range []string{"├── .gitignore", "└── app", "    └── main.py"} {
		if !strings.Contains(output, s) {
			t.Errorf("Expected output to contain %q, but it didn't. Output:\n%s", s, output)
		}
	}
}

func TestExecutePrintDirTreeMaxDepthCap(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a three-level directory structure: tmpDir/app/sub/deep.txt
	if err := os.MkdirAll(filepath.Join(tmpDir, "app", "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "app", "sub", "deep.txt"), []byte("deep content"), 0644); err != nil {
		t.Fatal(err)
	}

	tool := NewFileOperationsTool(tmpDir)

	result, err := tool.ExecutePrintDirTree(context.Background(), map[string]interface{}{
		"dir_path":  ".",
		"max_depth": float64(100),
	})
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	output := dirTreeOutput(t, result)

	// Depth 1-2 should be visible (app and sub)
	for _, s := range []string{"app", "sub"} {
		if !strings.Contains(output, s) {
			t.Errorf("Expected output to contain %q (depth 1-2), but it didn't. Output:\n%s", s, output)
		}
	}

	// Depth 3 content (deep.txt) must NOT appear — proves clamp at 2
	if strings.Contains(output, "deep.txt") {
		t.Errorf("Expected output NOT to contain 'deep.txt' (depth 3), but it did. Output:\n%s", output)
	}
}

func dirTreeOutput(t *testing.T, result interface{}) string {
	t.Helper()
	resMap, ok := result.(map[string]interface{})
	if !ok {
		t.Fatalf("Expected map result, got %T", result)
	}
	output, ok := resMap["output"].(string)
	if !ok {
		t.Fatalf("Expected 'output' field to be string, got %T", resMap["output"])
	}
	return output
}
