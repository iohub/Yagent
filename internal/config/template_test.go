package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestTemplatesDecodeCompletelyAndValidate(t *testing.T) {
	repoTemplate := filepath.Join("..", "..", "config", "config.toml")

	embedded := filepath.Join(t.TempDir(), "config.toml")
	created, err := EnsureConfigExists(embedded)
	if err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}
	if !created {
		t.Fatal("模板没有生成，后面的断言全部会假通过")
	}

	cases := []string{embedded}
	if _, statErr := os.Stat(repoTemplate); statErr == nil {
		cases = append(cases, repoTemplate)
	} else {
		t.Logf("跳过仓库模板（没找到 %s）", repoTemplate)
	}

	for _, path := range cases {
		name := filepath.Base(path)
		if strings.Contains(path, "TempDir") || strings.HasSuffix(path, "config.toml") && len(cases) > 1 {
			name = name + "@" + filepath.Dir(path)
		}
		t.Run(name, func(t *testing.T) {
			md, err := toml.DecodeFile(path, &rawConfig{})
			if err != nil {
				t.Fatalf("template does not decode: %v", err)
			}
			if undecoded := md.Undecoded(); len(undecoded) > 0 {
				var keys []string
				for _, k := range undecoded {
					keys = append(keys, strings.Join(k, "."))
				}
				t.Errorf("模板里有 schema 不认识的键（写了没人读）：%s", strings.Join(keys, ", "))
			}
			if _, err := LoadFromFile(path); err != nil {
				t.Errorf("LoadFromFile(模板) 失败: %v", err)
			}
		})
	}
}

func TestTemplateShipsPlaceholderKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := EnsureConfigExists(path); err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	provider, err := cfg.GetProvider(cfg.Global.LLM.UseProvider)
	if err != nil {
		t.Fatalf("生效 provider %q 取不到: %v", cfg.Global.LLM.UseProvider, err)
	}
	if !IsPlaceholderKey(provider.APIKey) {
		t.Errorf("模板的 api_key = %q，不是占位符；首启引导不会触发", provider.APIKey)
	}
}

func TestNeedsSetupCoversEveryTrigger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := EnsureConfigExists(path); err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if reason, _ := NeedsSetup(cfg, path, false, nil); reason != SetupPlaceholderKey {
		t.Errorf("占位密钥的模板 = %v, want SetupPlaceholderKey", reason)
	}
	if reason, _ := NeedsSetup(cfg, path, true, nil); reason != SetupFreshInstall {
		t.Errorf("本次生成的模板 = %v, want SetupFreshInstall", reason)
	}
	if reason, detail := NeedsSetup(nil, path, false, os.ErrNotExist); reason != SetupBroken {
		t.Errorf("加载失败 = %v, want SetupBroken", reason)
	} else if detail != os.ErrNotExist.Error() {
		t.Errorf("detail = %q, want 原样带上加载阶段的错误文本（%q）", detail, os.ErrNotExist.Error())
	}

	filled := strings.Replace(string(mustRead(t, path)), `api_key = "your-key"`, `api_key = "sk-real-value"`, 1)
	good := filepath.Join(t.TempDir(), "filled.toml")
	if err := os.WriteFile(good, []byte(filled), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	goodCfg, err := LoadFromFile(good)
	if err != nil {
		t.Fatalf("load filled: %v", err)
	}
	if reason, detail := NeedsSetup(goodCfg, good, false, nil); reason != SetupNotNeeded {
		t.Errorf("可用配置被判成 %v (%s)，会反复弹引导", reason, detail)
	}

	t.Setenv("YAGENT_TEST_KEY_ENV", "sk-from-env")
	envCfg := filepath.Join(t.TempDir(), "env.toml")
	envBody := strings.Replace(filled, `api_key = "sk-real-value"`, `api_key_env = "YAGENT_TEST_KEY_ENV"`, 1)
	if err := os.WriteFile(envCfg, []byte(envBody), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	parsed, err := LoadFromFile(envCfg)
	if err != nil {
		t.Fatalf("api_key_env 配置加载失败: %v", err)
	}
	prov, err := parsed.GetProvider(parsed.Global.LLM.UseProvider)
	if err != nil {
		t.Fatalf("GetProvider: %v", err)
	}
	if prov.APIKey != "sk-from-env" {
		t.Errorf("api_key_env 没有展开进 APIKey: %q", prov.APIKey)
	}
	if reason, _ := NeedsSetup(parsed, envCfg, false, nil); reason != SetupNotNeeded {
		t.Errorf("用环境变量供密钥时 = %v, want SetupNotNeeded", reason)
	}

	t.Setenv("YAGENT_TEST_KEY_ENV", "")
	if _, err := LoadFromFile(envCfg); err == nil {
		t.Error("api_key_env 指向未设置的变量却加载成功")
	} else if !strings.Contains(err.Error(), "YAGENT_TEST_KEY_ENV") {
		t.Errorf("err = %q, want 点名那个变量", err)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func TestIsPlaceholderKeyCoversShippedPlaceholders(t *testing.T) {
	for _, s := range []string{"", "your-key", "sk-your-key", "sk-ant-your-key", "changeme", "REPLACE_ME", "dummy-key", "xxx", "XXXX"} {
		if !IsPlaceholderKey(s) {
			t.Errorf("IsPlaceholderKey(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"sk-1a2b3c4d5e6f", "short-but-real", "excalidraw-key"} {
		if IsPlaceholderKey(s) {
			t.Errorf("IsPlaceholderKey(%q) = true, want false（真实密钥被误判）", s)
		}
	}
}
