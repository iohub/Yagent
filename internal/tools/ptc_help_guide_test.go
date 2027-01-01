package tools_test

//
//
//

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"yagent/internal/config"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

func ptcHelpNoTopic(t *testing.T) (map[string]interface{}, string) {
	t.Helper()
	if !ptcSurfaceReady(t) {
		t.Skip("跳过：这台机器上没有可用的 python3 / PTC 脚本根，六个 ptc_* 装不上工具面")
	}
	usePTCConfig(t, config.PTCConfig{Enabled: true, Python: "python3"})

	s := tools.NewSurface(toolspec.ProfileCoding, codingDeps(), tools.SurfaceOptions{})
	ad, state := s.Lookup("ptc_help")
	if state != tools.StateReady || ad == nil {
		t.Fatalf("ptc_help 不在工具面上（state=%v, skipped=%v）", state, s.Skipped())
	}
	raw, err := ad.Call(context.Background(), `{}`)
	if err != nil {
		t.Fatalf("ptc_help.Call 返回 Go error：%v", err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("ptc_help 结果不是 JSON 对象：%v\n---\n%s", err, raw)
	}
	return out, raw
}

func TestPTCHelp_CarriesDecisionGuideBeforeStub(t *testing.T) {
	out, raw := ptcHelpNoTopic(t)

	guide, ok := out["guide"].(string)
	if !ok || strings.TrimSpace(guide) == "" {
		t.Fatalf("ptc_help 无 topic 必须带 guide 引导语，got %T", out["guide"])
	}
	for _, want := range []string{
		"never enter your context",
		"3+ times",
		"4000-token",
		"aggregates across many files",
		"one or two calls settle",
		"create_file",
		"search_replace_in_file",
		"rename_file",
		"delete_file",
		"run_bash",
		"browser_*",
		"delegate_*",
		"use_skill",
		"agent_exit",
		"read-only evidence tools only",
		`topic="<tool name>"`,
		`topic="scripts"`,
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("引导语缺少决策信息 %q\n---\nguide:\n%s", want, guide)
		}
	}

	if lines := strings.Count(strings.TrimRight(guide, "\n"), "\n") + 1; lines < 6 || lines > 10 {
		t.Errorf("引导语行数 = %d, want 6-10（决策信息要够，但不能长成工具文档）\n---\nguide:\n%s", lines, guide)
	}

	iGuide := strings.Index(raw, `"guide"`)
	iStub := strings.Index(raw, `"stub"`)
	if iGuide < 0 || iStub < 0 || iGuide > iStub {
		t.Errorf("JSON 里 guide 应排在 stub 之前（guide@%d, stub@%d）", iGuide, iStub)
	}
}

func TestPTCHelp_GuideStaysOutOfStub(t *testing.T) {
	out, _ := ptcHelpNoTopic(t)

	stub, ok := out["stub"].(string)
	if !ok || strings.TrimSpace(stub) == "" {
		t.Fatalf("ptc_help 无 topic 必须带 stub 存根，got %T", out["stub"])
	}
	guide, _ := out["guide"].(string)

	if !strings.HasPrefix(stub, "# ptc.pyi") {
		t.Errorf("存根第一行应是 ptc.pyi 注释头，got %q", firstLineOf(stub))
	}
	for _, line := range strings.Split(guide, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 20 {
			continue

		}
		if strings.Contains(stub, line) {
			t.Errorf("引导语被拼进了存根本体：%q", line)
		}
	}

	names, ok := out["tools"].([]interface{})
	if !ok {
		t.Fatalf("tools 应是数组，got %T", out["tools"])
	}
	for _, n := range names {
		if s, ok := n.(string); ok && !strings.Contains(stub, "def "+s+"(") {
			t.Errorf("tools 里有 %s，但存根里没有它的签名", s)
		}
	}
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
