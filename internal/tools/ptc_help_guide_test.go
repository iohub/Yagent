package tools_test

// ptc_help_guide_test.go — 钉住 ptc_help 无 topic 的两件事：
//
//	引导语（guide 字段）真的在位且装了决策信息；
//	存根本体（stub 字段）里没有引导语 —— 那是给脚本照抄的类型声明，必须干净可复制。
//
// 为什么值得钉：ptc_help 是模型唯一的自助入口（system prompt 里的指导段只对
// coding/repo 画像注入，别的画像只有这里能看到"何时用 PTC"）；而 stub 一旦被引导语
// 污染，模型复制存根到脚本里就会带上非 Python 的行。
//
// 纪律：改全局 PTC 配置（进程级单例），不 t.Parallel。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"yagent/internal/config"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

// ptcHelpNoTopic 调一次 ptc_help（无 topic），把 JSON 结果解成 map。
// 机器上装不出 PTC 工具面时跳过 —— 那不是文案的问题。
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

// TestPTCHelp_CarriesDecisionGuideBeforeStub 钉住引导语的内容与位置：
//   - guide 字段存在，且承载"何时用 / 何时不用 / 去哪查"三类决策信息；
//   - 引导语里的阈值与 internal/agents/ptc_guidance.md 同一套（3+ 次、4000 token），
//     以及同一份"脚本调不到"清单（写工具 / run_bash / browser_* / delegate_* /
//     use_skill / agent_exit）—— 两处矛盾会让模型来回摇摆；
//   - guide 在 JSON 里排在 stub 之前（map 按 key 排序，模型先读引导再读存根）。
func TestPTCHelp_CarriesDecisionGuideBeforeStub(t *testing.T) {
	out, raw := ptcHelpNoTopic(t)

	guide, ok := out["guide"].(string)
	if !ok || strings.TrimSpace(guide) == "" {
		t.Fatalf("ptc_help 无 topic 必须带 guide 引导语，got %T", out["guide"])
	}
	for _, want := range []string{
		// 价值句
		"never enter your context",
		// 何时用（与 ptc_guidance.md 同一套阈值）
		"3+ times",
		"4000-token",
		"aggregates across many files",
		// 何时不用：1-2 次就够
		"one or two calls settle",
		// 何时不用：脚本调不到的清单（写工具 + shell + 其余族）
		"create_file",
		"search_replace_in_file",
		"rename_file",
		"delete_file",
		"run_bash",
		"browser_*",
		"delegate_*",
		"use_skill",
		"agent_exit",
		// 事实纠正：可回调的只有只读证据工具 + 两个自查入口
		"read-only evidence tools only",
		`topic="<tool name>"`,
		`topic="scripts"`,
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("引导语缺少决策信息 %q\n---\nguide:\n%s", want, guide)
		}
	}

	// 引导语 6-10 行：再短说不清"何时不用"，再长就成了第二份工具文档。
	if lines := strings.Count(strings.TrimRight(guide, "\n"), "\n") + 1; lines < 6 || lines > 10 {
		t.Errorf("引导语行数 = %d, want 6-10（决策信息要够，但不能长成工具文档）\n---\nguide:\n%s", lines, guide)
	}

	// 引导语必须排在 stub 之前：JSON 里的 key 顺序就是模型读到的顺序。
	iGuide := strings.Index(raw, `"guide"`)
	iStub := strings.Index(raw, `"stub"`)
	if iGuide < 0 || iStub < 0 || iGuide > iStub {
		t.Errorf("JSON 里 guide 应排在 stub 之前（guide@%d, stub@%d）", iGuide, iStub)
	}
}

// TestPTCHelp_GuideStaysOutOfStub 钉住"存根不被污染"：stub 是脚本照抄用的 ptc.pyi
// 正文，第一行必须是它的注释头，且不含引导语的任何一句 —— 否则模型把存根复制进脚本
// 会带上一行非 Python。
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
			continue // 短行不足以定位，跳过避免误判
		}
		if strings.Contains(stub, line) {
			t.Errorf("引导语被拼进了存根本体：%q", line)
		}
	}

	// tools 与 stub 同源：存根里出现的可回调工具名必须都在 tools 列表里。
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
