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

//
//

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
	catalog := surface.Catalog()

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

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
