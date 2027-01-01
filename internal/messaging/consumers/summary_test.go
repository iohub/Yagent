package messaging

import "testing"

func TestExtractToolSummaryShowsFilePath(t *testing.T) {
	cases := []struct {
		toolName string
		argsJSON string
		want     string
	}{
		{"read_file", `{"target_file":"internal/a.go"}`, "internal/a.go"},
		{"create_file", `{"target_file":"new/a.go"}`, "new/a.go"},
		{"search_replace_in_file", `{"file_path":"edit/a.go"}`, "edit/a.go"},
		{"run_bash", `{"command":"go test ./..."}`, "go test ./..."},
		{"list_dir", `{"path":"internal/tools"}`, "internal/tools"},
		{"read_file", `{}`, ""},
		{"read_file", `not json`, ""},
	}
	for _, c := range cases {
		if got := extractToolSummary(c.toolName, c.argsJSON); got != c.want {
			t.Errorf("extractToolSummary(%s, %s) = %q, want %q", c.toolName, c.argsJSON, got, c.want)
		}
	}
}
