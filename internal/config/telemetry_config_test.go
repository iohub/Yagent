package config

import (
	"os"
	"strings"
	"testing"

	"yagent/internal/telemetry"
)

func telemetryContentSection(content string) string {
	return "\n[telemetry]\ncontent = " + content + "\n"
}

func TestNormalizeTelemetry(t *testing.T) {
	str := func(s string) *string { return &s }

	cases := []struct {
		name    string
		raw     *rawConfig
		wantCon string
	}{
		{"raw为nil", nil, ""},
		{"段缺失", &rawConfig{}, ""},
		{"段存在但键没写", &rawConfig{Telemetry: &rawTelemetry{}}, ""},
		{"合法off", &rawConfig{Telemetry: &rawTelemetry{Content: str("off")}}, "off"},
		{"合法ref", &rawConfig{Telemetry: &rawTelemetry{Content: str("ref")}}, "ref"},
		{"合法full", &rawConfig{Telemetry: &rawTelemetry{Content: str("full")}}, "full"},
		{"大写与空格归一", &rawConfig{Telemetry: &rawTelemetry{Content: str("  FULL ")}}, "full"},
		{"非法值按未设置", &rawConfig{Telemetry: &rawTelemetry{Content: str("all")}}, ""},
		{"空串按未设置", &rawConfig{Telemetry: &rawTelemetry{Content: str("  ")}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{}
			normalizeTelemetry(cfg, tc.raw)
			if cfg.Telemetry.Content != tc.wantCon {
				t.Errorf("Telemetry.Content = %q, want %q", cfg.Telemetry.Content, tc.wantCon)
			}
		})
	}
}

func TestLoadFromFile_TelemetryContentAbsent(t *testing.T) {
	t.Cleanup(telemetry.ResetContentMode)
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.SetContentMode(telemetry.ContentFull)

	cfg, err := LoadFromFile(minimalConfig(t, ""))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if cfg.Telemetry.Content != "" {
		t.Errorf("未写 [telemetry] 时 Telemetry.Content = %q, want \"\"", cfg.Telemetry.Content)
	}
	if got := telemetry.ContentModeValue(); got != telemetry.ContentOff {
		t.Errorf("未写 [telemetry] 时 ContentModeValue() = %v, want off（覆盖必须被清掉）", got)
	}
}

func TestLoadFromFile_TelemetryContentValid(t *testing.T) {
	t.Cleanup(telemetry.ResetContentMode)
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")

	cfg, err := LoadFromFile(minimalConfig(t, telemetryContentSection(`"FULL"`)))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if cfg.Telemetry.Content != "full" {
		t.Errorf("Telemetry.Content = %q, want full（应 trim + 小写归一）", cfg.Telemetry.Content)
	}
	if got := telemetry.ContentModeValue(); got != telemetry.ContentFull {
		t.Errorf("ContentModeValue() = %v, want full（显式值盖过 env=off）", got)
	}
}

func TestLoadFromFile_TelemetryContentInvalid(t *testing.T) {
	t.Cleanup(telemetry.ResetContentMode)
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.SetContentMode(telemetry.ContentFull)

	cfg, err := LoadFromFile(minimalConfig(t, telemetryContentSection(`"everythng"`)))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if cfg.Telemetry.Content != "" {
		t.Errorf("非法值时 Telemetry.Content = %q, want \"\"", cfg.Telemetry.Content)
	}
	if got := telemetry.ContentModeValue(); got != telemetry.ContentOff {
		t.Errorf("非法值时 ContentModeValue() = %v, want off（回落 env / 默认）", got)
	}
}

func TestPersistTelemetryContent_CreatesSection(t *testing.T) {
	initial := "[llm]\nuse_provider = \"p\"\n\n# 手写注释不能被丢\n[agent]\nyolo_mode = \"off\"\n"
	path := writePersistConfig(t, initial)

	if err := PersistTelemetryContent(path, "ref"); err != nil {
		t.Fatalf("PersistTelemetryContent: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	got := string(data)
	if !strings.HasPrefix(got, initial) {
		t.Errorf("原有内容没有被逐字节保留:\n%s", got)
	}
	if !strings.Contains(got, "[telemetry]\ncontent = \"ref\"") {
		t.Errorf("没有追加 [telemetry] 段:\n%s", got)
	}
	if v := decodeProviderKey(t, path, "telemetry", "content"); v != "ref" {
		t.Errorf("往返解码 content = %q, want ref", v)
	}
}

func TestPersistTelemetryContent_ReplacesExisting(t *testing.T) {
	initial := "[llm]\nuse_provider = \"p\"\n\n" +
		"# trace 正文档位：off | ref | full\n" +
		"[telemetry]\n" +
		"# 默认 off\n" +
		"content = \"off\"\n" +
		"\n[agent]\nyolo_mode = \"off\"\n"
	path := writePersistConfig(t, initial)

	if err := PersistTelemetryContent(path, "  FULL "); err != nil {
		t.Fatalf("PersistTelemetryContent: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	got := string(data)
	if strings.Contains(got, "content = \"off\"") {
		t.Errorf("旧值没有被替换:\n%s", got)
	}
	for _, want := range []string{"# trace 正文档位：off | ref | full", "# 默认 off", "content = \"full\"", "[agent]", "yolo_mode = \"off\""} {
		if !strings.Contains(got, want) {
			t.Errorf("写回后丢了 %q:\n%s", want, got)
		}
	}
	if v := decodeProviderKey(t, path, "telemetry", "content"); v != "full" {
		t.Errorf("往返解码 content = %q, want full（应 trim + 小写）", v)
	}
}

func TestPersistTelemetryContent_InvalidMode(t *testing.T) {
	initial := "[llm]\nuse_provider = \"p\"\n"
	path := writePersistConfig(t, initial)

	for _, mode := range []string{"", "  ", "all", "OFFF", "true"} {
		if err := PersistTelemetryContent(path, mode); err == nil {
			t.Errorf("PersistTelemetryContent(%q) 应报错", mode)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != initial {
		t.Errorf("非法档位不该改文件:\n%s", string(data))
	}
}

func TestPersistTelemetryContent_RoundTripThroughLoadFromFile(t *testing.T) {
	t.Cleanup(telemetry.ResetContentMode)
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")

	path := minimalConfig(t, "")
	if err := PersistTelemetryContent(path, "ref"); err != nil {
		t.Fatalf("PersistTelemetryContent: %v", err)
	}
	if _, err := LoadFromFile(path); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if got := telemetry.ContentModeValue(); got != telemetry.ContentRef {
		t.Errorf("写回并加载后 ContentModeValue() = %v, want ref", got)
	}
}
