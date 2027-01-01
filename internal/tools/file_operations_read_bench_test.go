package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func benchFixture(b *testing.B, lines, width int) string {
	b.Helper()
	dir, err := os.MkdirTemp("", "readfile-bench")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(dir) })

	var sb strings.Builder
	sb.Grow(lines * (width + 1))
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&sb, "%05d %s\n", i, strings.Repeat("x", width-6))
	}
	p := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(p, []byte(sb.String()), 0644); err != nil {
		b.Fatal(err)
	}
	return p
}

func benchRead(b *testing.B, tool *FileOperationsTool, params map[string]interface{}) {
	b.Helper()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := tool.ExecuteReadFile(context.Background(), params); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadFile_P50File(b *testing.B) {
	p := benchFixture(b, 300, 19)
	tool := NewFileOperationsTool(filepath.Dir(p))
	rel := filepath.Base(p)
	benchRead(b, tool, map[string]interface{}{
		"target_file":             rel,
		"should_read_entire_file": true,
	})
}

func BenchmarkReadFile_LargestFile(b *testing.B) {
	p := benchFixture(b, 1400, 30)
	tool := NewFileOperationsTool(filepath.Dir(p))
	rel := filepath.Base(p)
	benchRead(b, tool, map[string]interface{}{
		"target_file":             rel,
		"should_read_entire_file": true,
	})
}

func BenchmarkReadFile_WindowOfHugeFile(b *testing.B) {
	p := benchFixture(b, 300000, 70) // ~21MB
	tool := NewFileOperationsTool(filepath.Dir(p))
	rel := filepath.Base(p)
	benchRead(b, tool, map[string]interface{}{
		"target_file":             rel,
		"should_read_entire_file": false,
		"start_line_one_indexed":  float64(1),
		"end_line_one_indexed":    float64(1000),
	})
}
