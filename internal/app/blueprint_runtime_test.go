package app

//

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/blueprint"
	"yagent/internal/config"
	"yagent/internal/supervise"
)

func isolateBlueprintRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "blueprint-store")
	t.Setenv(blueprint.RootEnv, root)
	return root
}

func TestBuildBlueprintDerivesAndStops(t *testing.T) {
	t.Setenv(configKillSwitchEnv, "")
	isolateBlueprintRoot(t)
	withBlueprintConfig(t, config.DefaultBlueprintConfig(), config.BlueprintPresence{})

	project := projectDir(t)
	ca := appAt(project)
	r := ca.buildBlueprint()
	if r == nil {
		t.Fatalf("配置开着、目录合规，却没建出运行时")
	}
	if r.Root() == "" {
		t.Errorf("存储根为空")
	}
	snap := r.Snapshot()
	if snap == nil {
		t.Fatalf("启动时同步派生没落地（后续一切都会是 scanning…）")
	}
	if len(snap.Leaves) == 0 {
		t.Errorf("派生出 0 片模块: %+v", r.Status())
	}
	if !hasBlueprintLease("blueprint") {
		t.Errorf("派生循环没进 supervise 域，退出时无人可等它: leases=%v", leaseNames())
	}

	ca.blueprint = r
	ca.blueprint.stop()
	if hasBlueprintLease("blueprint/derive") {
		t.Errorf("Close 之后派生循环仍在跑: %v", leaseNames())
	}
	ca.blueprint.stop()
}

func TestBuildBlueprintKillSwitchDoesNothing(t *testing.T) {
	root := isolateBlueprintRoot(t)
	t.Setenv(configKillSwitchEnv, "0")
	withBlueprintConfig(t, config.DefaultBlueprintConfig(), config.BlueprintPresence{Section: true, Enable: true})

	r := appAt(projectDir(t)).buildBlueprint()
	if r != nil {
		t.Fatalf("YAGENT_BLUEPRINT=0 却建出了运行时")
	}
	if dirExists(root) {
		t.Errorf("关掉整套机制却还是建了存储根: %s", root)
	}
	if hasBlueprintLease("blueprint") {
		t.Errorf("关掉之后 supervise 域里仍有蓝图 goroutine: %v", leaseNames())
	}
}

func TestBuildBlueprintRefusedProjectRoot(t *testing.T) {
	t.Setenv(configKillSwitchEnv, "")
	isolateBlueprintRoot(t)
	withBlueprintConfig(t, config.DefaultBlueprintConfig(), config.BlueprintPresence{})

	home := t.TempDir()
	if r := appAt(home).buildBlueprint(); r != nil {
		t.Errorf("护栏该拒绝的目录却建出了运行时")
	}
}

func TestViewForHonorsInjectInto(t *testing.T) {
	t.Setenv(configKillSwitchEnv, "")
	isolateBlueprintRoot(t)
	withBlueprintConfig(t,
		config.BlueprintConfig{
			Enable: true, InjectInto: []string{"repo"},
			IndexMaxTokens: 1000, ProseBudgetTokens: 1500,
		},
		config.BlueprintPresence{Section: true, Enable: true, InjectInto: true})

	r := appAt(projectDir(t)).buildBlueprint()
	if r == nil {
		t.Fatalf("没建出运行时")
	}
	defer r.stop()

	if got := r.viewFor("repo").Resident(); !strings.Contains(got, "Repository Blueprint") {
		t.Errorf("在 inject_into 里的站点没拿到常驻块: %q", got)
	}
	if got := r.viewFor("coding").Resident(); got != "" {
		t.Errorf("被摘掉的站点还是注入了: %q", got)
	}
	if r.viewFor("coding").Source().Snapshot() == nil {
		t.Errorf("摘掉注入把快照也弄没了（inject_into 不是能力开关）")
	}
}

func hasBlueprintLease(substr string) bool {
	for _, l := range supervise.Root().Pending() {
		if strings.Contains(l.String(), substr) {
			return true
		}
	}
	return false
}

func leaseNames() []string {
	var out []string
	for _, l := range supervise.Root().Pending() {
		out = append(out, l.String())
	}
	return out
}

func dirExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
