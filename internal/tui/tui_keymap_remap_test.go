package tui

import (
	"strings"
	"testing"

	"yagent/internal/config"
)

func TestBuildKeyMapReplacesDefault(t *testing.T) {
	m, conflicts := buildKeyMap([]keyBinding{{def: "alt+s", custom: "ctrl+j"}})
	if len(conflicts) != 0 {
		t.Fatalf("无冲突配置报出冲突：%v", conflicts)
	}
	if got := translateKey(m, "ctrl+j"); got != "alt+s" {
		t.Errorf("ctrl+j → %q, want alt+s", got)
	}
	if got := translateKey(m, "alt+s"); got != keyUnbound {
		t.Errorf("被换走的默认键 alt+s → %q, want 解绑哨兵", got)
	}
	if got := translateKey(m, "x"); got != "x" {
		t.Errorf("未注册键 x → %q, want 原样", got)
	}
}

func TestBuildKeyMapIdentityWhenUnset(t *testing.T) {
	m, _ := buildKeyMap([]keyBinding{{def: "alt+m", custom: ""}, {def: "alt+m2", custom: "alt+m2"}})
	if got := translateKey(m, "alt+m"); got != "alt+m" {
		t.Errorf("没配置时 alt+m → %q, want 保持生效", got)
	}
	if got := translateKey(m, "alt+m2"); got != "alt+m2" {
		t.Errorf("显式写成与默认相同的键被解绑了：%q", got)
	}
}

func TestBuildKeyMapReportsConflicts(t *testing.T) {
	m, conflicts := buildKeyMap([]keyBinding{
		{def: "alt+s", custom: "ctrl+x"},
		{def: "alt+d", custom: "ctrl+x"},
	})
	if len(conflicts) != 1 {
		t.Fatalf("conflicts = %v, want 一条", conflicts)
	}
	if got := translateKey(m, "ctrl+x"); got != "alt+s" {
		t.Errorf("ctrl+x → %q, want 保留先声明的 alt+s", got)
	}
	if got := translateKey(m, "alt+d"); got != "alt+d" {
		t.Errorf("冲突失败的 alt+d → %q, want 保持生效", got)
	}
}

func TestKeymapsBuiltFromConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.TUI.Keybindings.Edit.SubmitTask = "ctrl+j"

	edit, _ := buildKeyMap(editKeyBindings(cfg))
	if got := translateKey(edit, "ctrl+j"); got != "alt+s" {
		t.Errorf("ctrl+j → %q, want alt+s", got)
	}
	if got := translateKey(edit, "alt+s"); got != keyUnbound {
		t.Errorf("alt+s → %q, want 解绑", got)
	}
	if got := translateKey(edit, "alt+3"); got != "alt+3" {
		t.Errorf("alt+3 → %q, want 保持默认", got)
	}
}

func TestKeymapsWithNilConfig(t *testing.T) {
	edit, _ := buildKeyMap(editKeyBindings(nil))
	if len(edit) != 0 {
		t.Errorf("nil 配置应当得到空表，实际 %d 项", len(edit))
	}
	if got := translateKey(edit, "alt+s"); got != "alt+s" {
		t.Errorf("空表下 alt+s → %q, want 原样透传", got)
	}
}

func TestAltTNoLongerBound(t *testing.T) {
	cfg := &config.Config{}
	cmd, _ := buildKeyMap(commandKeyBindings(cfg))
	if _, ok := cmd["alt+t"]; ok {
		t.Errorf("alt+t 不该再出现在 command 键位表里：%v", cmd)
	}
	if got := translateKey(cmd, "alt+t"); got != "alt+t" {
		t.Errorf("alt+t → %q, want 原样透传（这个命令已删除）", got)
	}
	if got := translateKey(cmd, "alt+d"); got != "alt+d" {
		t.Errorf("alt+d → %q, want 保持绑定", got)
	}
	edit, _ := buildKeyMap(editKeyBindings(cfg))
	if _, ok := edit["alt+t"]; ok {
		t.Errorf("edit 键位表也不该绑定 alt+t：%v", edit)
	}

	m := newTestModel()
	m.dashboardCollapsed = false
	if handled, _ := m.handleNormalGlobalKey("alt+t"); handled {
		t.Error("handleNormalGlobalKey 仍认领 alt+t —— 命令没删干净")
	}
	if m.dashboardCollapsed {
		t.Error("alt+t 改动了 dashboardCollapsed —— 命令没删干净")
	}
}

func TestUnboundSentinelMatchesNothing(t *testing.T) {
	if strings.HasPrefix(keyUnbound, "alt+") || strings.HasPrefix(keyUnbound, "ctrl+") {
		t.Fatal("哨兵值看起来像一个真实按键，会被 switch 认领")
	}
	if translateKey(map[string]string{"a": ""}, "a") != keyUnbound {
		t.Error("表里的空值没有被翻译成解绑哨兵")
	}
}
