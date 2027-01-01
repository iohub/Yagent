package agents

import (
	"context"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

// PTC 指导段的注入契约（三件事，缺一条就是"模型看不见"或"关掉 PTC 却悄悄改了 prompt"）：
//
//	1. 只在「画像 ∈ {coding, repo}」**且**「工具面上真的有 ptc_run」时出现；
//	2. 出现时是 system prompt 的最后一节（现有各节顺序不动）；
//	3. 不出现时 system prompt 与改动前**逐字节相同**（零足迹）。
//
// 纪律同 ptc_e2e_test.go：这些用例改 config 全局态（usePTCConfig），一律不 t.Parallel；
// 需要真 python3 才能造出"有 ptc_run 的工具面"的用例，跳过条件写在 helper 里。

// guidanceSurface 造一个带 deferred 目录的真实工具面：目录非空，第 2 条的
// "指导段必须排在最后"才有可断言的前后关系（目录是 guidance 前的一节）。
func guidanceSurface(t *testing.T, profile toolspec.Profile, deferred bool) *tools.Surface {
	t.Helper()
	workDir := t.TempDir()
	deps := &toolspec.Deps{
		AgentName:   profile.Agent,
		ProjectPath: workDir,
		Files:       tools.NewFileOperationsTool(workDir),
	}
	return tools.NewSurface(profile, deps, tools.SurfaceOptions{Deferred: deferred})
}

// TestPtcGuidanceSectionIsGatedByProfileAndSurface 钉住判据本身：画像与工具面两个闸门。
// 两个闸门分开测：拿**同一个**"确实暴露 ptc_run"的工具面，只换画像名，否则
// "其他画像不注入"会被"它们的工具面本来就没有 ptc_run"蒙对。
func TestPtcGuidanceSectionIsGatedByProfileAndSurface(t *testing.T) {
	requirePtcRuntime(t)
	usePTCConfig(t, true, true)

	surface := guidanceSurface(t, toolspec.ProfileCoding, true)
	if !surfaceHas(surface, "ptc_run") {
		t.Fatalf("ProfileCoding 的工具面上没有 ptc_run（skipped=%v）", surface.Skipped())
	}

	for _, name := range []string{"coding", "repo", "Coding-Agent", "Repo-Agent"} {
		if got := ptcGuidanceSection(name, surface); got != ptcGuidancePrompt {
			t.Errorf("ptcGuidanceSection(%q, codingSurface) = %d 字节，want 指导段全文（%d 字节）",
				name, len(got), len(ptcGuidancePrompt))
		}
	}
	for _, name := range []string{"director", "devops", "browser", "chat", "Director", "custom", ""} {
		if got := ptcGuidanceSection(name, surface); got != "" {
			t.Errorf("ptcGuidanceSection(%q, codingSurface) 不该注入，却返回 %d 字节",
				name, len(got))
		}
	}

	// 第二个闸门：画像对但没有工具面（或工具面上没有 ptc_run）。
	if got := ptcGuidanceSection("coding", nil); got != "" {
		t.Errorf("ptcGuidanceSection(\"coding\", nil) 不该注入，却返回 %d 字节", len(got))
	}

	usePTCConfig(t, false, true)
	disabled := guidanceSurface(t, toolspec.ProfileCoding, true)
	if surfaceHas(disabled, "ptc_run") {
		t.Fatalf("PTC 关了，工具面上却有 ptc_run（skipped=%v）", disabled.Skipped())
	}
	if got := ptcGuidanceSection("coding", disabled); got != "" {
		t.Errorf("工具面没有 ptc_run 时不该注入，却返回 %d 字节", len(got))
	}
}

// captureSystemPrompt 跑一遍最小 RunAgentLoop（模型第一步就纯文本收尾），
// 把那次 LLM 调用看到的 system 消息原样取回 —— 断言看的是**模型真的收到的东西**，
// 不是中间变量的影子。
func captureSystemPrompt(t *testing.T, cfg ExecutorConfig) string {
	t.Helper()
	identity := scripted.NormalizeIdentity(cfg.AgentName)
	if identity == "" {
		t.Fatalf("AgentName %q 归一化后是空串", cfg.AgentName)
	}
	engine := newScripted(map[string][]scriptStep{
		identity: {fixed(textResponse("done"))},
	})
	cfg.LLM = engine
	cfg.MaxSteps = 3
	if _, err := RunAgentLoop(context.Background(), cfg); err != nil {
		t.Fatalf("RunAgentLoop：%v", err)
	}
	calls := engine.CallsFor(identity)
	if len(calls) == 0 {
		t.Fatalf("没有任何 LLM 调用属于 %q（识别到的 Agent：%v）", identity, engine.SeenAgents())
	}
	for _, m := range calls[0].Messages {
		if m.Role == llm.RoleSystem {
			return m.Content
		}
	}
	t.Fatalf("首条消息里没有 system 消息：%s", dumpContents(calls[0].Messages))
	return ""
}

// TestPtcGuidanceAppendedLastForCodingAndRepo：指导段出现时排在最后一节 ——
// 三道前置（SystemPrompt / RepoContext / 延迟工具目录 / 技能目录）之后，顺序不动。
func TestPtcGuidanceAppendedLastForCodingAndRepo(t *testing.T) {
	requirePtcRuntime(t)
	usePTCConfig(t, true, true)

	for _, tc := range []struct {
		agent   string
		profile toolspec.Profile
	}{
		{"Coding-Agent", toolspec.ProfileCoding},
		{"Repo-Agent", toolspec.ProfileRepo},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			surface := guidanceSurface(t, tc.profile, true)
			if !surfaceHas(surface, "ptc_run") {
				t.Fatalf("%s 的工具面上没有 ptc_run（skipped=%v）", tc.agent, surface.Skipped())
			}
			// 推迟工具目录只在画像真有冷工具时非空（Repo 的主力工具全是 Hot），
			// 所以它作为节序标记是有条件的 —— 空目录不该让用例失败，非空时必须排在
			// 技能目录与指导段之前。
			catalog := surface.Catalog()
			prompt := captureSystemPrompt(t, ExecutorConfig{
				SystemPrompt: "BASE-PROMPT",
				UserInput:    "hi",
				Surface:      surface,
				AgentName:    tc.agent,
				RepoContext:  "REPO-CONTEXT",
				SkillCatalog: "SKILL-CATALOG",
			})

			if !strings.Contains(prompt, "### Programmatic Tool Calling (PTC)") {
				t.Fatalf("%s 的 system prompt 里没有 PTC 指导段：\n%s", tc.agent, prompt)
			}
			if !strings.HasSuffix(prompt, ptcGuidancePrompt) {
				t.Errorf("%s 的 PTC 指导段不是最后一节：结尾 200 字节 = %q",
					tc.agent, tail(prompt, 200))
			}
			// 现有各节顺序不得改动：BASE → REPO → 目录（若有） → 技能目录 → PTC。
			marks := []string{"BASE-PROMPT", "REPO-CONTEXT"}
			if catalog != "" {
				marks = append(marks, "## Deferred tools")
			}
			marks = append(marks, "SKILL-CATALOG", "### Programmatic Tool Calling (PTC)")
			last := -1
			for _, m := range marks {
				idx := strings.Index(prompt, m)
				if idx < 0 {
					t.Fatalf("%s 的 system prompt 少了 %q：\n%s", tc.agent, m, prompt)
				}
				if idx <= last {
					t.Errorf("%s 的 system prompt 节序变了：%q 出现在第 %d 字节，前一节在第 %d 字节",
						tc.agent, m, idx, last)
				}
				last = idx
			}
		})
	}
}

// TestPtcGuidanceZeroFootprintWhenUnavailable：PTC 关掉时 system prompt 必须与
// 「没有这段代码」逐字节相同 —— 关掉一个工具不该顺手改掉全部 prompt 的字节。
func TestPtcGuidanceZeroFootprintWhenUnavailable(t *testing.T) {
	usePTCConfig(t, false, true)

	const (
		basePrompt   = "BASE-PROMPT"
		repoContext  = "REPO-CONTEXT"
		skillCatalog = "SKILL-CATALOG"
	)
	surface := guidanceSurface(t, toolspec.ProfileCoding, true)
	if surfaceHas(surface, "ptc_run") {
		t.Fatalf("PTC 关了，工具面上却有 ptc_run（skipped=%v）", surface.Skipped())
	}
	catalog := surface.Catalog() // 目录是确定性缓存串，跑之前取与跑之后取一致

	prompt := captureSystemPrompt(t, ExecutorConfig{
		SystemPrompt: basePrompt,
		UserInput:    "hi",
		Surface:      surface,
		AgentName:    "Coding-Agent",
		RepoContext:  repoContext,
		SkillCatalog: skillCatalog,
	})

	want := basePrompt + "\n\n" + repoContext + "\n\n" + catalog + "\n\n" + skillCatalog
	if prompt != want {
		t.Errorf("PTC 关闭时 system prompt 与改动前不等\n got: %q\nwant: %q", prompt, want)
	}
	if strings.Contains(prompt, "Programmatic Tool Calling") {
		t.Errorf("PTC 关闭时 system prompt 里不该出现 PTC 字样：\n%s", prompt)
	}
}

// tail 截末尾 n 字节（失败现场看节尾比看全文更容易定位"少了最后一节"）。
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
