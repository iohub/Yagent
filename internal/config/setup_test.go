package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const wizardBase = `# 我的配置
# （两行说明，别弄丢）
[llm]
use_provider = "main"   # 主力

[llm.providers.main]
model = "m-main"
api_base_url = "https://a.example/v1"
api_key = "k-main"
temperature = 0.3
max_tokens = 8192

[llm.providers.other]
model = "m-other"
api_base_url = "https://b.example/v1"
api_key = "k-other"

[agent]
lang = ""
`

func writeWizardConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func TestWriteProvider_EditsOnlyTargetBlock(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)

	err := WriteProvider(path, ProviderDraft{
		Name:        "main",
		Model:       "m-main-v2",
		APIBaseURL:  "https://a.example/v1",
		APIKey:      "k-new",
		MaxTokens:   8192,
		Temperature: 0.3,
	})
	if err != nil {
		t.Fatalf("WriteProvider: %v", err)
	}

	got := string(mustFile(t, path))
	for _, want := range []string{
		"# 我的配置",
		"# （两行说明，别弄丢）",
		"use_provider = \"main\"   # 主力",

		"model = \"m-main-v2\"",
		"api_key = \"k-new\"",
		"[llm.providers.other]",
		"api_key = \"k-other\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("结果缺 %q：\n%s", want, got)
		}
	}
	if strings.Contains(got, "k-main") {
		t.Errorf("旧密钥还留在文件里：\n%s", got)
	}

	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("写出来的文件加载不了: %v", err)
	}
	if p := cfg.Global.LLM.Providers["main"]; p.Model != "m-main-v2" || p.APIKey != "k-new" || p.MaxTokens != 8192 || p.Temperature != 0.3 {
		t.Errorf("往返不一致: %+v", p)
	}
}

func TestWriteProvider_PreservesUntouchedTemperature(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)
	if err := WriteProvider(path, ProviderDraft{
		Name: "main", Model: "m-main", APIBaseURL: "https://a.example/v1", APIKey: "k",
	}); err != nil {
		t.Fatalf("WriteProvider: %v", err)
	}
	got := string(mustFile(t, path))
	if !strings.Contains(got, "temperature = 0.3") {
		t.Errorf("没在表单里的 temperature 被删掉了：\n%s", got)
	}
}

func TestWriteProvider_AppendsNewBlock(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)
	if err := WriteProvider(path, ProviderDraft{
		Name: "extra", Model: "m-extra", APIBaseURL: "https://c.example/v1", APIKey: "sk-1",
	}); err != nil {
		t.Fatalf("WriteProvider: %v", err)
	}
	got := string(mustFile(t, path))
	if !strings.HasPrefix(got, "# 我的配置") {
		t.Errorf("文件头被改动：\n%s", got)
	}
	if !strings.Contains(got, "[llm.providers.extra]") {
		t.Fatalf("新块没写进去：\n%s", got)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, ok := cfg.Global.LLM.Providers["extra"]; !ok {
		t.Error("解不出 extra")
	}
}

func TestWriteProvider_KeySourceIsExclusive(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)
	t.Setenv("YAGENT_TEST_KEY", "sk-from-env")

	if err := WriteProvider(path, ProviderDraft{
		Name: "main", Model: "m", APIBaseURL: "https://a/v1", APIKeyEnv: "YAGENT_TEST_KEY",
	}); err != nil {
		t.Fatalf("WriteProvider(api_key_env): %v", err)
	}
	block := providerBlock(t, path, "main")
	if strings.Contains(block, "api_key = ") || !strings.Contains(block, `api_key_env = "YAGENT_TEST_KEY"`) {
		t.Errorf("切换成环境变量后该块应只剩 api_key_env：\n%s", block)
	}

	if err := WriteProvider(path, ProviderDraft{
		Name: "main", Model: "m", APIBaseURL: "https://a/v1", APIKey: "sk-literal",
	}); err != nil {
		t.Fatalf("WriteProvider(api_key): %v", err)
	}
	block = providerBlock(t, path, "main")
	if strings.Contains(block, "api_key_env") {
		t.Errorf("切回明文后 api_key_env 还留着：\n%s", block)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Global.LLM.Providers["main"].APIKey != "sk-literal" {
		t.Errorf("APIKey = %q, want sk-literal", cfg.Global.LLM.Providers["main"].APIKey)
	}
}

func providerBlock(t *testing.T, path, name string) string {
	t.Helper()
	data := mustFile(t, path)
	header := "[llm.providers." + name + "]"
	lines := strings.Split(string(data), "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == header {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("段 %q 不在文件里：\n%s", header, data)
	}
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
			return strings.Join(lines[start:i], "\n")
		}
	}
	return strings.Join(lines[start:], "\n")
}

func TestDeleteProvider_RefusesWhileReferenced(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)

	if err := DeleteProvider(path, "main"); err == nil {
		t.Fatal("main 还是 use_provider 的目标，删除必须被拒绝")
	} else if !strings.Contains(err.Error(), "llm.use_provider") {
		t.Errorf("err = %q, want 点名引用位置", err)
	}
	if !strings.Contains(string(mustFile(t, path)), "[llm.providers.main]") {
		t.Error("被拒绝的删除仍然改了文件")
	}

	if err := DeleteProvider(path, "other"); err != nil {
		t.Fatalf("删一个没人引用的 provider 失败: %v", err)
	}
	if strings.Contains(string(mustFile(t, path)), "providers.other") {
		t.Errorf("块没删干净：\n%s", mustFile(t, path))
	}
	if _, err := LoadFromFile(path); err != nil {
		t.Errorf("删完加载不了: %v", err)
	}
	if err := DeleteProvider(path, "other"); err != nil {
		t.Errorf("重复删除 = %v, want nil", err)
	}
}

func TestProviderRefs_SeesFallbackChain(t *testing.T) {
	path := writeWizardConfig(t, wizardBase+`
[llm.providers.third]
model = "m3"
api_base_url = "https://c/v1"
api_key = "k3"
fallback_providers = ["other", { provider = "gone", weight = 2 }]
`)
	refs, err := ProviderReferences(path, "other")
	if err != nil {
		t.Fatalf("ProviderReferences: %v", err)
	}
	if len(refs) != 1 || refs[0] != "llm.providers.third.fallback_providers" {
		t.Errorf("refs = %v, want 那条 fallback 链", refs)
	}
	path2 := writeWizardConfig(t, wizardBase+"[llm.agents]\ndirector = \"other\"\n")
	refs2, err := ProviderReferences(path2, "other")
	if err != nil {
		t.Fatalf("ProviderReferences: %v", err)
	}
	if len(refs2) != 1 || refs2[0] != "llm.agents.director" {
		t.Errorf("refs = %v, want llm.agents.director", refs2)
	}
	path3 := writeWizardConfig(t, wizardBase+"[agents.llm]\nuse_provider = \"other\"\n")
	refs3, err := ProviderReferences(path3, "other")
	if err != nil {
		t.Fatalf("ProviderReferences: %v", err)
	}
	if len(refs3) != 1 || refs3[0] != "agents.llm.use_provider" {
		t.Errorf("refs = %v, want agents.llm.use_provider", refs3)
	}
}

func TestIsValidProviderName(t *testing.T) {
	for _, ok := range []string{"a", "my_provider", "deepseek_v4_pro", "X-9", "providers"} {
		if err := IsValidProviderName(ok); err != nil {
			t.Errorf("IsValidProviderName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "a.b", "a b", `a"b`, "a[0]", strings.Repeat("x", 65)} {
		if err := IsValidProviderName(bad); err == nil {
			t.Errorf("IsValidProviderName(%q) = nil, want 拒绝（点号/引号/方括号会造出畸形表名）", bad)
		}
	}
}

func TestWriteFirstRun_RoundTrips(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)
	err := WriteFirstRun(path, FirstRunDraft{
		UseProvider:    "other",
		Lang:           "Chinese",
		YoloMode:       true,
		RoutingMode:    "fixed",
		BrowserEnabled: false,
		LLMTimeout:     5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("WriteFirstRun: %v", err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("写出来的文件加载不了: %v\n%s", err, mustFile(t, path))
	}
	if cfg.Global.LLM.UseProvider != "other" {
		t.Errorf("use_provider = %q", cfg.Global.LLM.UseProvider)
	}
	if cfg.Agent.SpeakLang != "Chinese" {
		t.Errorf("lang = %q", cfg.Agent.SpeakLang)
	}
	if !cfg.Agent.YoloMode || cfg.Agent.FullYoloMode {
		t.Errorf("yolo = (%v,%v), want (true,false)", cfg.Agent.YoloMode, cfg.Agent.FullYoloMode)
	}
	if cfg.Routing.IsAuto() {
		t.Error("routing mode 没写成 fixed")
	}
	if cfg.Browser.Enabled {
		t.Error("browser enabled 没写成 false")
	}
	if cfg.LLM.Timeout != 5*time.Minute {
		t.Errorf("llm timeout = %v, want 5m", cfg.LLM.Timeout)
	}
}

func TestWriteFirstRun_SkipsEmptyLang(t *testing.T) {
	path := writeWizardConfig(t, `[llm]
use_provider = "main"

[llm.providers.main]
model = "m"
api_base_url = "https://a/v1"
api_key = "k"

[agent]
lang = ""
`)
	before := string(mustFile(t, path))
	if err := WriteFirstRun(path, FirstRunDraft{RoutingMode: "auto", BrowserEnabled: true}); err != nil {
		t.Fatalf("WriteFirstRun: %v", err)
	}
	after := string(mustFile(t, path))
	if strings.Count(after, "lang = ") != 1 {
		t.Errorf("lang 被重复写了：\n%s", after)
	}
	if !strings.Contains(before, `lang = ""`) {
		t.Fatal("夹具本身不该含 lang 之外的东西")
	}
}

func TestWriteCompression_RoundTrips(t *testing.T) {
	path := writeWizardConfig(t, wizardBase+"\n[compression]\nlevel = \"full\"\n# 这行注释不许丢\n")
	if err := WriteCompression(path, 300000, 500); err != nil {
		t.Fatalf("WriteCompression: %v", err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("写出来的文件加载不了: %v\n%s", err, mustFile(t, path))
	}
	if got := cfg.EnhancedCommander.ContextCompressionThreshold; got != 300000 {
		t.Errorf("ContextCompressionThreshold = %d, want 300000", got)
	}
	if got := cfg.EnhancedCommander.ToolResultKeepTokens; got != 500 {
		t.Errorf("ToolResultKeepTokens = %d, want 500", got)
	}
	body := string(mustFile(t, path))
	if strings.Count(body, "[compression]") != 1 {
		t.Errorf("重复造了一段 [compression]：\n%s", body)
	}
	if !strings.Contains(body, "# 这行注释不许丢") {
		t.Errorf("写回弄丢了 [compression] 里的注释：\n%s", body)
	}
	if !strings.Contains(body, `level = "full"`) {
		t.Errorf("level 被改动了：\n%s", body)
	}
}

func TestWriteCompression_RemovesWhenZero(t *testing.T) {
	path := writeWizardConfig(t, wizardBase+
		"\n[compression]\nlevel = \"full\"\ncontext_compression_threshold = 300000\ntool_result_keep_tokens = 500\n")
	if err := WriteCompression(path, 0, 0); err != nil {
		t.Fatalf("WriteCompression: %v", err)
	}
	body := string(mustFile(t, path))
	for _, key := range []string{"context_compression_threshold", "tool_result_keep_tokens"} {
		if strings.Contains(body, key) {
			t.Errorf("%s 没被删掉（写 0 就是「没写」，文件里不该留这一行）：\n%s", key, body)
		}
	}
	if !strings.Contains(body, `level = "full"`) {
		t.Errorf("删键顺带弄丢了 level：\n%s", body)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.EnhancedCommander.ContextCompressionThreshold != 0 {
		t.Errorf("ContextCompressionThreshold = %d, want 0", cfg.EnhancedCommander.ContextCompressionThreshold)
	}
	if cfg.EnhancedCommander.ToolResultKeepTokens != 200 {
		t.Errorf("ToolResultKeepTokens = %d, want 200（validate 回填）", cfg.EnhancedCommander.ToolResultKeepTokens)
	}
}

func TestWriteCompression_CreatesSectionOnlyWhenNeeded(t *testing.T) {
	noSection := writeWizardConfig(t, wizardBase)
	before := string(mustFile(t, noSection))
	if err := WriteCompression(noSection, 0, 0); err != nil {
		t.Fatalf("WriteCompression: %v", err)
	}
	if after := string(mustFile(t, noSection)); after != before {
		t.Errorf("两个键都留空却改动了文件：\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}

	if err := WriteCompression(noSection, 123456, 0); err != nil {
		t.Fatalf("WriteCompression: %v", err)
	}
	body := string(mustFile(t, noSection))
	if !strings.Contains(body, "[compression]") || !strings.Contains(body, "context_compression_threshold = 123456") {
		t.Errorf("缺失的 [compression] 段没被建出来：\n%s", body)
	}
	if strings.Contains(body, "tool_result_keep_tokens") {
		t.Errorf("留空的那一项被写进去了：\n%s", body)
	}
}

func TestSetKeyInSection_KeepsFileMode(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := PersistUseProvider(path, "llm", "other"); err != nil {
		t.Fatalf("PersistUseProvider: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Errorf("权限 = %o, want 继承 640", st.Mode().Perm())
	}
}

func TestSetKeyInSection_RejectsEmptyValue(t *testing.T) {
	path := writeWizardConfig(t, wizardBase)
	if err := SetKeyInSection(path, "agent", "lang", ""); err == nil {
		t.Error("空值应当被拒绝（它会写出 `lang = ` 这种坏行）")
	}
	if err := SetKeyInSection(path, "", "lang", "\"x\""); err == nil {
		t.Error("空段名应当被拒绝")
	}
}

func mustFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
