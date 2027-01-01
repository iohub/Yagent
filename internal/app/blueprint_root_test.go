package app

//

import (
	"os"
	"path/filepath"
	"testing"

	"yagent/internal/config"
	"yagent/internal/globalctx"
	"yagent/internal/projectid"
)

func withBlueprintConfig(t *testing.T, c config.BlueprintConfig, p config.BlueprintPresence) {
	t.Helper()
	t.Cleanup(func() {
		config.SetGlobalBlueprint(config.DefaultBlueprintConfig(), config.BlueprintPresence{})
	})
	config.SetGlobalBlueprint(c, p)
}

func appAt(projectPath string) *Yagent {
	return &Yagent{globalCtx: &globalctx.GlobalCtx{ProjectPath: projectPath}}
}

func TestResolveBlueprintRootDisabled(t *testing.T) {
	t.Setenv(configKillSwitchEnv, "")
	withBlueprintConfig(t,
		config.BlueprintConfig{Enable: false, InjectInto: []string{"director", "repo", "coding"}},
		config.BlueprintPresence{Section: true, Enable: true})

	root, err := appAt(t.TempDir()).resolveBlueprintRoot()
	if err != nil {
		t.Fatalf("关掉时不该报错: %v", err)
	}
	if root != "" {
		t.Errorf(`root = %q, want 空串（表示"整套机制退出"）`, root)
	}
}

func TestResolveBlueprintRootKillSwitch(t *testing.T) {
	project := projectDir(t)
	t.Setenv(configKillSwitchEnv, "0")
	withBlueprintConfig(t, config.DefaultBlueprintConfig(), config.BlueprintPresence{})

	root, err := appAt(project).resolveBlueprintRoot()
	if err != nil {
		t.Fatalf("kill switch 下不该报错: %v", err)
	}
	if root != "" {
		t.Errorf("YAGENT_BLUEPRINT=0 时 root = %q, want 空", root)
	}
}

func TestResolveBlueprintRootIsPerProject(t *testing.T) {
	t.Setenv(configKillSwitchEnv, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	withBlueprintConfig(t, config.DefaultBlueprintConfig(), config.BlueprintPresence{})

	first := projectDir(t)
	second := projectDir(t)

	a, err := appAt(first).resolveBlueprintRoot()
	if err != nil {
		t.Fatalf("第一个项目: %v", err)
	}
	if want := filepath.Join(home, ".yagent", "data", "blueprint", projectid.Compute(first)); a != want {
		t.Errorf("root = %q, want %q（必须与 rollout/artifact 同一把主键）", a, want)
	}
	b, err := appAt(second).resolveBlueprintRoot()
	if err != nil {
		t.Fatalf("第二个项目: %v", err)
	}
	if a == b {
		t.Errorf("两个项目算出了同一个存储根: %q", a)
	}
}

func TestResolveBlueprintRootRefusesNonProject(t *testing.T) {
	t.Setenv(configKillSwitchEnv, "")
	t.Setenv("HOME", t.TempDir())
	withBlueprintConfig(t, config.DefaultBlueprintConfig(), config.BlueprintPresence{})

	loose := filepath.Join(t.TempDir(), "loose")
	if err := os.MkdirAll(loose, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	root, err := appAt(loose).resolveBlueprintRoot()
	if err == nil {
		t.Fatalf("既非 git 又无 manifest 的目录本该被拒，实得 root=%q", root)
	}
}

const configKillSwitchEnv = "YAGENT_BLUEPRINT"

func projectDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/proj\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	return dir
}
