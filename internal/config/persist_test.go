package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func decodeProviderKey(t *testing.T, path, section, key string) string {
	t.Helper()
	var raw map[string]any
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		t.Fatalf("written config is not valid TOML: %v", err)
	}
	cur := raw
	for _, part := range strings.Split(section, ".") {
		next, ok := cur[part].(map[string]any)
		if !ok {
			t.Fatalf("section %q not found in decoded config (missing %q)", section, part)
		}
		cur = next
	}
	v, _ := cur[key].(string)
	return v
}

func writePersistConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

func TestPersistUseProvider(t *testing.T) {
	tests := []struct {
		name     string
		initial  string
		section  string
		provider string
		want     string

		wantSec string

		wantKey string
	}{
		{
			name: "替换已有键_保留行内注释与等号空格",
			initial: `[llm]
use_provider = "openai"  # 主力模型

[agent]
lang = ""
`,
			section:  "llm",
			provider: "deepseek_coder",
			want: `[llm]
use_provider = "deepseek_coder"  # 主力模型

[agent]
lang = ""
`,
			wantSec: "llm", wantKey: "use_provider",
		},
		{
			name: "map_里追加一个 agent 键",
			initial: `[llm.agents]
director = "openai"

[agent]
lang = ""
`,
			section:  "llm.agents.coding",
			provider: "localai",
			want: `[llm.agents]
director = "openai"
coding = "localai"

[agent]
lang = ""
`,
			wantSec: "llm", wantKey: "agents",
		},
		{
			name: "键缺失_段内最后非空行后插入",
			initial: `[llm.tools]
thinking = "openai"
# 用户注释

[agent]
lang = ""
`,
			section:  "llm.tools.deepthinking",
			provider: "localai",
			want: `[llm.tools]
thinking = "openai"
# 用户注释
deepthinking = "localai"

[agent]
lang = ""
`,
			wantSec: "llm", wantKey: "tools",
		},
		{
			name: "精确段匹配_更新[llm]不影响子表",
			initial: `[llm]
use_provider = "openai"

[llm.providers.ds]
model = "deepseek-v3"
`,
			section:  "llm",
			provider: "qn_glm51",
			want: `[llm]
use_provider = "qn_glm51"

[llm.providers.ds]
model = "deepseek-v3"
`,
			wantSec: "llm", wantKey: "use_provider",
		},
		{
			name: "多行字符串内的假键与假段头不干扰",
			initial: `[llm]
use_provider = "openai"

[llm.providers.ds]
description = """
use_provider = "fake"

[not_a_real_table]
"""
`,
			section:  "llm",
			provider: "qn_glm51",
			want: `[llm]
use_provider = "qn_glm51"

[llm.providers.ds]
description = """
use_provider = "fake"

[not_a_real_table]
"""
`,
			wantSec: "llm", wantKey: "use_provider",
		},
		{
			name: "段缺失_末尾追加",
			initial: `[llm]
use_provider = "openai"

[agent]
lang = "zh"
`,
			section:  "llm.tools.design",
			provider: "localai",
			want: `[llm]
use_provider = "openai"

[agent]
lang = "zh"

[llm.tools]
design = "localai"
`,
			wantSec: "llm", wantKey: "tools",
		},
		{
			name: "数组表头终止段范围",
			initial: `[llm.agents]
director = "openai"

[[mcp.servers]]
name = "e1"
`,
			section:  "llm.agents.coding",
			provider: "localai",
			want: `[llm.agents]
director = "openai"
coding = "localai"

[[mcp.servers]]
name = "e1"
`,
			wantSec: "llm", wantKey: "agents",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writePersistConfig(t, tt.initial)
			if err := PersistUseProvider(path, tt.section, tt.provider); err != nil {
				t.Fatalf("PersistUseProvider: %v", err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read back: %v", err)
			}
			if got := string(data); got != tt.want {
				t.Errorf("file content mismatch\n--- got ---\n%q\n--- want ---\n%q", got, tt.want)
			}
			var raw map[string]any
			if _, err := toml.DecodeFile(path, &raw); err != nil {
				t.Fatalf("written config is not valid TOML: %v", err)
			}
			llm, _ := raw["llm"].(map[string]any)
			switch tt.wantKey {
			case "use_provider":
				if v, _ := llm["use_provider"].(string); v != tt.provider {
					t.Errorf("decoded use_provider = %q, want %q", v, tt.provider)
				}
			case "agents", "tools":
				m, _ := llm[tt.wantKey].(map[string]any)
				sub := tt.section[strings.LastIndex(tt.section, ".")+1:]
				if v, _ := m[sub].(string); v != tt.provider {
					t.Errorf("decoded llm.%s.%s = %q, want %q", tt.wantKey, sub, v, tt.provider)
				}
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			for _, e := range entries {
				if e.Name() != "config.toml" {
					t.Errorf("temp file leaked: %s", e.Name())
				}
			}
		})
	}
}

func TestPersistUseProvider_LegacySectionNames(t *testing.T) {
	cases := []struct {
		name     string
		initial  string
		section  string
		wantSec  string
		wantKey  string
		wantSub  string
		provider string
	}{
		{"global.llm", "[llm]\ntimeout = \"5m\"\n", "global.llm", "llm", "use_provider", "", "p"},
		{"agents.llm.coding", "[llm]\nuse_provider = \"x\"\n", "agents.llm.coding", "llm", "agents", "coding", "p"},
		{"tools.llm.deepthinking", "[llm]\nuse_provider = \"x\"\n", "tools.llm.deepthinking", "llm", "tools", "deepthinking", "p"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writePersistConfig(t, tc.initial)
			if err := PersistUseProvider(path, tc.section, tc.provider); err != nil {
				t.Fatalf("PersistUseProvider(%q): %v", tc.section, err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read back: %v", err)
			}
			if strings.Contains(string(data), "global.llm") || strings.Contains(string(data), "agents.llm") ||
				strings.Contains(string(data), "tools.llm") {
				t.Errorf("旧段落被写回文件: %s", data)
			}
			var raw map[string]any
			if _, err := toml.DecodeFile(path, &raw); err != nil {
				t.Fatalf("written config is not valid TOML: %v", err)
			}
			llm, _ := raw["llm"].(map[string]any)
			if tc.wantSub == "" {
				if v, _ := llm[tc.wantKey].(string); v != tc.provider {
					t.Errorf("llm.%s = %q, want %q", tc.wantKey, v, tc.provider)
				}
				return
			}
			m, _ := llm[tc.wantKey].(map[string]any)
			if v, _ := m[tc.wantSub].(string); v != tc.provider {
				t.Errorf("llm.%s.%s = %q, want %q", tc.wantKey, tc.wantSub, v, tc.provider)
			}
		})
	}
}

func TestPersistUseProvider_NoTrailingNewline(t *testing.T) {
	path := writePersistConfig(t, "[llm]\nuse_provider = \"openai\"")
	if err := PersistUseProvider(path, "llm.tools.deepthinking", "localai"); err != nil {
		t.Fatalf("PersistUseProvider: %v", err)
	}
	data, _ := os.ReadFile(path)
	want := "[llm]\nuse_provider = \"openai\"\n\n[llm.tools]\ndeepthinking = \"localai\"\n"
	if string(data) != want {
		t.Errorf("content mismatch\n--- got ---\n%q\n--- want ---\n%q", string(data), want)
	}
}

func TestPersistUseProvider_PreservesFileMode(t *testing.T) {
	path := writePersistConfig(t, "[llm]\nuse_provider = \"openai\"\n")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := PersistUseProvider(path, "llm", "qn_glm51"); err != nil {
		t.Fatalf("PersistUseProvider: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := st.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode after persist = %o, want 600", got)
	}
}

func TestPersistUseProvider_Errors(t *testing.T) {
	if err := PersistUseProvider(filepath.Join(t.TempDir(), "c.toml"), "", "p"); err == nil {
		t.Error("empty section should fail")
	}
	if err := PersistUseProvider(filepath.Join(t.TempDir(), "c.toml"), "llm", ""); err == nil {
		t.Error("empty provider should fail")
	}
	if err := PersistUseProvider(filepath.Join(t.TempDir(), "c.toml"), "llm", "p"); err == nil {
		t.Error("missing config file should fail")
	}
	if err := PersistUseProvider(writePersistConfig(t, "[llm]\n"), "wherever", "p"); err == nil {
		t.Error("unknown section should fail")
	}
}

func TestPersistRoutingMode(t *testing.T) {
	tests := []struct {
		name    string
		initial string
		mode    string
		want    string
	}{
		{
			name:    "替换已有 mode",
			initial: "[llm.routing]\nmode = \"auto\"\n",
			mode:    "fixed",
			want:    "[llm.routing]\nmode = \"fixed\"\n",
		},
		{
			name:    "段缺失时追加",
			initial: "[agent]\nlang = \"zh\"\n",
			mode:    "auto",
			want:    "[agent]\nlang = \"zh\"\n\n[llm.routing]\nmode = \"auto\"\n",
		},
		{
			name:    "键缺失时插入_保留其它键",
			initial: "[llm.routing]\nbaselines = { director = \"high\" }\n",
			mode:    "auto",
			want:    "[llm.routing]\nbaselines = { director = \"high\" }\nmode = \"auto\"\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writePersistConfig(t, tt.initial)
			if err := PersistRoutingMode(path, tt.mode); err != nil {
				t.Fatalf("PersistRoutingMode() error = %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read back: %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("file =\n%q\nwant\n%q", string(got), tt.want)
			}
			var raw map[string]any
			if _, err := toml.DecodeFile(path, &raw); err != nil {
				t.Fatalf("written config is not valid TOML: %v", err)
			}
			llm, _ := raw["llm"].(map[string]any)
			routing, _ := llm["routing"].(map[string]any)
			if v, _ := routing["mode"].(string); v != tt.mode {
				t.Errorf("decoded mode = %q, want %q", v, tt.mode)
			}
		})
	}
}

func TestPersistRoutingMode_InvalidMode(t *testing.T) {
	path := writePersistConfig(t, "[llm.routing]\nmode = \"auto\"\n")
	if err := PersistRoutingMode(path, "turbo"); err == nil {
		t.Error("expected error for invalid mode")
	}
}
