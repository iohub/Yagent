package models

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

const fixtureCatalog = `{
  "alibaba/qwen3-coder-plus": {"id": "alibaba/qwen3-coder-plus", "limit": {"context": 1048576, "output": 65536}},
  "deepseek/deepseek-v4-flash": {"limit": {"context": 1000000}},
  "baai/bge-m3": {"limit": {"context": 0}},
  "acme/custom-model": {"limit": {"context": 32768}}
}`

func resetCatalog() {
	mu.Lock()
	byID, byBare, fuzzyIdx = nil, nil, nil
	mu.Unlock()
	fuzzyLogged.Clear()
}

func loadFixture(t *testing.T, content string) {
	t.Helper()
	if err := Load(fstest.MapFS{CatalogPath: &fstest.MapFile{Data: []byte(content)}}); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	t.Cleanup(resetCatalog)
}

func TestContextWindow(t *testing.T) {
	loadFixture(t, fixtureCatalog)

	tests := []struct {
		name  string
		model string
		want  int
	}{
		{"完整 id", "alibaba/qwen3-coder-plus", 1048576},
		{"裸模型名", "qwen3-coder-plus", 1048576},
		{"大小写不敏感", "Alibaba/Qwen3-Coder-Plus", 1048576},
		{"org 与目录不一致时按裸名匹配", "deepseek-ai/DeepSeek-V4-Flash", 1000000},
		{"首尾空白", "  qwen3-coder-plus\n", 1048576},
		{"未收录模型", "some/unknown-model", 0},
		{"空串", "", 0},
		{"无上下文数据的 embedding 模型", "baai/bge-m3", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ContextWindow(tt.model); got != tt.want {
				t.Errorf("ContextWindow(%q) = %d, want %d", tt.model, got, tt.want)
			}
		})
	}
}

func TestContextWindow_CatalogNotLoaded(t *testing.T) {
	resetCatalog()

	if got := ContextWindow("alibaba/qwen3-coder-plus"); got != 0 {
		t.Errorf("ContextWindow() with unloaded catalog = %d, want 0", got)
	}
}

func TestLoad_Errors(t *testing.T) {
	t.Run("文件缺失", func(t *testing.T) {
		if err := Load(fstest.MapFS{}); err == nil {
			t.Error("Load() with missing catalog = nil error, want error")
		}
	})
	t.Run("JSON 非法", func(t *testing.T) {
		if err := Load(fstest.MapFS{CatalogPath: &fstest.MapFile{Data: []byte("{not json")}}); err == nil {
			t.Error("Load() with malformed JSON = nil error, want error")
		}
	})
}

func TestLoadFile(t *testing.T) {
	t.Run("成功", func(t *testing.T) {
		t.Cleanup(resetCatalog)
		path := filepath.Join(t.TempDir(), "models.json")
		if err := os.WriteFile(path, []byte(fixtureCatalog), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		if err := LoadFile(path); err != nil {
			t.Fatalf("LoadFile() error = %v", err)
		}
		if got := ContextWindow("qwen3-coder-plus"); got != 1048576 {
			t.Errorf("ContextWindow(qwen3-coder-plus) = %d, want 1048576", got)
		}
	})
	t.Run("文件缺失", func(t *testing.T) {
		err := LoadFile(filepath.Join(t.TempDir(), "missing.json"))
		if err == nil {
			t.Fatal("LoadFile() with missing file = nil error, want error")
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("errors.Is(err, fs.ErrNotExist) = false, err = %v", err)
		}
	})
	t.Run("JSON 非法", func(t *testing.T) {
		t.Cleanup(resetCatalog)
		path := filepath.Join(t.TempDir(), "broken.json")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		err := LoadFile(path)
		if err == nil {
			t.Fatal("LoadFile() with malformed JSON = nil error, want error")
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("err = %v, want 包含路径 %s", err, path)
		}
	})
}

func TestValidateBytes(t *testing.T) {
	loadFixture(t, fixtureCatalog)

	if err := ValidateBytes([]byte(`{"ok/model": {"limit": {"context": 1}}}`)); err != nil {
		t.Errorf("ValidateBytes(有效目录) error = %v, want nil", err)
	}
	for _, tc := range []struct{ name, body string }{
		{"空对象", `{}`},
		{"JSON null", `null`},
		{"非法 JSON", `{not json`},
	} {
		if err := ValidateBytes([]byte(tc.body)); err == nil {
			t.Errorf("ValidateBytes(%s) = nil error, want error", tc.name)
		}
	}
	if got := ContextWindow("acme/custom-model"); got != 32768 {
		t.Errorf("ValidateBytes 改动了全局索引: ContextWindow(acme/custom-model) = %d, want 32768", got)
	}
}

func TestLoad_BareNameCollisionIsDeterministic(t *testing.T) {
	const catalog = `{
	  "zeta/shared-model": {"limit": {"context": 200000}},
	  "alpha/shared-model": {"limit": {"context": 100000}}
	}`

	for i := 0; i < 20; i++ {
		loadFixtureOnce(t, catalog)
		if got := ContextWindow("shared-model"); got != 100000 {
			t.Fatalf("iteration %d: ContextWindow(\"shared-model\") = %d, want 100000 (alpha/ 字典序更小)", i, got)
		}
	}
}

func loadFixtureOnce(t *testing.T, content string) {
	t.Helper()
	if err := Load(fstest.MapFS{CatalogPath: &fstest.MapFile{Data: []byte(content)}}); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoad_OverwritesPreviousIndex(t *testing.T) {
	loadFixture(t, fixtureCatalog)
	if got := ContextWindow("acme/custom-model"); got != 32768 {
		t.Fatalf("ContextWindow(acme/custom-model) = %d, want 32768", got)
	}

	if err := Load(fstest.MapFS{CatalogPath: &fstest.MapFile{Data: []byte(`{"other/model": {"limit": {"context": 8192}}}`)}}); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := ContextWindow("acme/custom-model"); got != 0 {
		t.Errorf("stale entry survived reload: ContextWindow(acme/custom-model) = %d, want 0", got)
	}
	if got := ContextWindow("other/model"); got != 8192 {
		t.Errorf("ContextWindow(other/model) = %d, want 8192", got)
	}
}

const fuzzyCatalog = `{
  "anthropic/claude-sonnet-4-5": {"limit": {"context": 200000}},
  "alibaba/qwen3.8-27b": {"limit": {"context": 262144}},
  "deepseek/deepseek-v4.1-flash": {"limit": {"context": 1000000}}
}`

func TestContextWindow_FuzzyMatch(t *testing.T) {
	loadFixture(t, fuzzyCatalog)

	tests := []struct {
		name  string
		model string
		want  int
	}{
		{"分隔符差异", "claude-sonnet-4.5", 200000},
		{"分隔符差异 + 大小写混写", "Anthropic/Claude-Sonnet-4.5", 200000},
		{"带厂商后缀的私有部署名", "Qwen3.8-27B-GSQ-RCO", 262144},
		{"拼写多一个字符", "deepseek-v4.1-flashx", 1000000},
		{"完全无关的名称", "totally-unrelated-zzz", 0},
		{"纯符号", "!!!", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ContextWindow(tt.model); got != tt.want {
				t.Errorf("ContextWindow(%q) = %d, want %d", tt.model, got, tt.want)
			}
		})
	}
}

func TestContextWindow_FuzzyTieIsDeterministic(t *testing.T) {
	const catalog = `{
	  "zeta/widget-a": {"limit": {"context": 200000}},
	  "alpha/widget-a": {"limit": {"context": 100000}}
	}`

	for i := 0; i < 20; i++ {
		loadFixtureOnce(t, catalog)
		if got := ContextWindow("widget-b"); got != 100000 {
			t.Fatalf("iteration %d: ContextWindow(\"widget-b\") = %d, want 100000 (alpha/ 字典序更小)", i, got)
		}
	}
}

func TestNormalize(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Claude-Sonnet-4.5", "claudesonnet45"},
		{"claude-sonnet-4-5", "claudesonnet45"},
		{"GLM_5.3 Flash", "glm53flash"},
		{"", ""},
		{"---", ""},
	}
	for _, tt := range tests {
		if got := normalize(tt.in); got != tt.want {
			t.Errorf("normalize(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSimilarity(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want float64
	}{
		{"完全相同", "abc", "abc", 1},
		{"单字符替换", "abc", "abd", 2.0 / 3},
		{"空串对空串", "", "", 1},
		{"一方为空", "abc", "", 0},
		{"前缀关系", "qwen3827b", "qwen3827bgsqrco", 9.0 / 15},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := similarity(tt.a, tt.b); math.Abs(got-tt.want) > 1e-9 {
				t.Errorf("similarity(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestSimilarity_PrefixCaseSitsOnFuzzyCutoff(t *testing.T) {
	got := similarity("qwen3827b", "qwen3827bgsqrco")
	if got < fuzzyMinSimilarity {
		t.Errorf("similarity = %v, 应 >= fuzzyMinSimilarity (%v)", got, fuzzyMinSimilarity)
	}
}
