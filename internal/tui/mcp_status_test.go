package tui

import (
	"strings"
	"testing"
)

func TestMCPServerStatusEventRendersOneLine(t *testing.T) {
	out := formatMCPStatusEvent(map[string]interface{}{
		"server":       "github",
		"state":        "offline",
		"error":        "exit status 1",
		"attempt":      2,
		"max_attempts": 3,
		"tools":        12,
	})
	if strings.Contains(out, "map[") {
		t.Errorf("渲染成了 Go map：%q", out)
	}
	if strings.Contains(out, "\n") {
		t.Errorf("状态事件必须是单行：%q", out)
	}
	if !strings.Contains(out, "github: offline") || !strings.Contains(out, "exit status 1") || !strings.Contains(out, "attempt 2/3") {
		t.Errorf("渲染 = %q, want 与 Manager.StatusLines 同源的措辞", out)
	}

	ready := formatMCPStatusEvent(map[string]interface{}{
		"server": "alpha", "state": "ready", "tools": float64(3), "curated": float64(1),
	})
	if !strings.Contains(ready, "alpha: ready — 3 tools (1 curated, 2 external)") {
		t.Errorf("float64 形态 = %q", ready)
	}

	if got := formatMCPStatusEvent("nonsense"); got == "" || strings.Contains(got, "map[") {
		t.Errorf("非法 payload = %q", got)
	}
}
