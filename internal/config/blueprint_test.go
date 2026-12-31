package config

// blueprint_test.go — [blueprint] 的缺省归一、存在性判据与 kill-switch
// （docs/repo-blueprint-design.md v4 §10）。
//
// 每条用例都对应一个"错了不报错"的形状：
//   - enable 的缺省语义是"开"而 Go 零值是 false → 只看值会把"没写"读成"用户关掉了"（坑 26）；
//   - inject_into 显式写空数组是"三处都别注入"，与"没写这个键"（默认三处）必须能区分。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadBlueprintCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() {
		SetGlobalBlueprint(DefaultBlueprintConfig(), BlueprintPresence{})
	})
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

func TestBlueprintDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadBlueprintCfg(t, "")
	d := DefaultBlueprintConfig()

	// InjectInto 是切片，结构体不能用 == 比较。
	if !reflectDeepEqualBlueprint(cfg.Blueprint, d) {
		t.Errorf("cfg.Blueprint = %+v, want %+v（归一化后不留零值）", cfg.Blueprint, d)
	}
	active := GlobalBlueprint()
	if !active.Enable {
		t.Error("整段缺省被读成 Enable=false —— 蓝图会静默整体退出")
	}
	if got := strings.Join(active.InjectInto, ","); got != "director,repo,coding" {
		t.Errorf("InjectInto = %q, want director,repo,coding", got)
	}
	if active.IndexMaxTokens != d.IndexMaxTokens || active.ProseBudgetTokens != d.ProseBudgetTokens {
		t.Errorf("预算 = %d/%d, want 默认 %d/%d",
			active.IndexMaxTokens, active.ProseBudgetTokens, d.IndexMaxTokens, d.ProseBudgetTokens)
	}
	if active.ExportPath != "" {
		t.Errorf("ExportPath = %q, want 空（默认绝不往用户仓库写）", active.ExportPath)
	}
	if !BlueprintEnabled() {
		t.Error("BlueprintEnabled() = false，但配置里根本没提过这个特性")
	}
}

func reflectDeepEqualBlueprint(a, b BlueprintConfig) bool {
	if len(a.InjectInto) != len(b.InjectInto) {
		return false
	}
	for i := range a.InjectInto {
		if a.InjectInto[i] != b.InjectInto[i] {
			return false
		}
	}
	return a.Enable == b.Enable &&
		a.IndexMaxTokens == b.IndexMaxTokens &&
		a.ProseBudgetTokens == b.ProseBudgetTokens &&
		a.ExportPath == b.ExportPath
}

// 段写了、但没写 enable：仍然必须是"开"。
func TestBlueprintEnableDefaultsTrueWhenKeyAbsentInSection(t *testing.T) {
	loadBlueprintCfg(t, "\n[blueprint]\ninject_into = [\"director\"]\n")

	active := GlobalBlueprint()
	if !active.Enable {
		t.Error("写了 [blueprint] 段但没写 enable，被当成关掉 —— 缺省语义是开（坑 26）")
	}
	if got := strings.Join(active.InjectInto, ","); got != "director" {
		t.Errorf("InjectInto = %q, want director（显式值被缺省归一覆盖）", got)
	}
}

// 显式写 false 就是关。
func TestBlueprintEnableFalseIsRespected(t *testing.T) {
	loadBlueprintCfg(t, "\n[blueprint]\nenable = false\n")

	if GlobalBlueprint().Enable {
		t.Error("显式 enable = false 被写回 true")
	}
	if BlueprintEnabled() {
		t.Error("BlueprintEnabled() 该跟随显式的 false")
	}
}

func TestBlueprintKillSwitchOverridesConfig(t *testing.T) {
	loadBlueprintCfg(t, "\n[blueprint]\nenable = true\n")
	if !BlueprintEnabled() {
		t.Fatal("前置条件：enable = true 时该是开的")
	}

	t.Setenv("YAGENT_BLUEPRINT", "0")
	if BlueprintEnabled() {
		t.Error("YAGENT_BLUEPRINT=0 必须压过配置里的 true（五处共用同一个判据，I8）")
	}

	t.Setenv("YAGENT_BLUEPRINT", "1")
	if !BlueprintEnabled() {
		t.Error("只有 =0 才关；其它取值该回落到配置")
	}
}

// 显式空数组 = "哪儿都别注入"，不能被当成"没写"再兜回默认三处。
func TestBlueprintInjectIntoExplicitEmpty(t *testing.T) {
	loadBlueprintCfg(t, "\n[blueprint]\ninject_into = []\n")

	active := GlobalBlueprint()
	if len(active.InjectInto) != 0 {
		t.Errorf("InjectInto = %v, want 空（用户显式关掉全部注入）", active.InjectInto)
	}
	// 另一侧：没写这个键时必须还是三处，否则"缺省"与"关掉"长得一样。
	loadBlueprintCfg(t, "\n[blueprint]\nenable = true\n")
	if got := strings.Join(GlobalBlueprint().InjectInto, ","); got != "director,repo,coding" {
		t.Errorf("只写 enable 时 InjectInto = %q, want 默认三处", got)
	}
}

// 不认识的名字必须被丢掉并播报：静默接受会让用户以为 browser 也吃注入了。
func TestBlueprintInjectIntoDropsUnknownNames(t *testing.T) {
	loadBlueprintCfg(t, "\n[blueprint]\ninject_into = [\"Director\", \"browser\", \"repo\", \"repo\"]\n")

	got := strings.Join(GlobalBlueprint().InjectInto, ",")
	if got != "director,repo" {
		t.Errorf("InjectInto = %q, want \"director,repo\"（小写归一 + 去重 + 丢掉画像外的名字）", got)
	}
}

// [blueprint] 只剩 enable / inject_into 两个键；预算与导出路径已删除，
// 三份模板都不许再出现它们（写了没人读 = 用户改了它却什么都没发生）。
func TestBlueprintTemplatesCarryOnlyLiveKeys(t *testing.T) {
	repoTemplate := filepath.Join("..", "..", "config", "config.toml")
	embedded := filepath.Join(t.TempDir(), "config.toml")
	if _, err := EnsureConfigExists(embedded); err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}

	dead := []string{"index_max_tokens", "prose_budget_tokens", "export_path"}
	for _, path := range []string{embedded, repoTemplate} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := string(raw)
		for _, k := range dead {
			if strings.Contains(text, k+" =") {
				t.Errorf("%s 里还有已删除的键 %q", path, k)
			}
		}
	}
	// 参考配置（人读那份）必须把两个保留键都写上并带 [blueprint] 段头。
	raw, err := os.ReadFile(repoTemplate)
	if err != nil {
		t.Fatalf("read %s: %v", repoTemplate, err)
	}
	text := string(raw)
	if !strings.Contains(text, "[blueprint]") {
		t.Errorf("%s 没有 [blueprint] 段", repoTemplate)
	}
	for _, k := range []string{"enable", "inject_into"} {
		if !strings.Contains(text, k+" =") {
			t.Errorf("%s 的 [blueprint] 段缺键 %q", repoTemplate, k)
		}
	}
}
