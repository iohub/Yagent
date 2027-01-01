package plasma_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/plasma"
	"yagent/internal/toolspec"
)

// go test ./internal/plasma -run TestDiagnosticsGolden -update
var goldenUpdate = flag.Bool("update", false, "rewrite the plasma diagnostics golden file")

type corpusCase struct {
	name       string
	raw        string
	palette    toolspec.Effect
	escalation toolspec.Effect
	verify     []plasma.Fixture
}

var corpus = []corpusCase{
	{
		name: "clean-minimal-spec",
		raw:  minimalSpecJSON,
	},
	{
		name: "bad-json",
		raw:  `{oops`,
	},
	{
		name: "unknown-shape",
		raw:  `{"foo":1}`,
	},
	{
		name: "unsupported-schema-version",
		raw:  `{"schema_version":99,"name":"auditor","prompt":{"system":"s"},"tools":["read_file"]}`,
	},
	{
		name: "name-not-snake-case",
		raw:  `{"schema_version":1,"name":"Security Auditor","prompt":{"system":"s"},"tools":["read_file"]}`,
	},
	{
		name: "empty-system-prompt",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":""},"tools":["read_file"]}`,
	},
	{
		name: "empty-tools",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":[]}`,
	},
	{
		name: "hallucinated-tool-name",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_filez","search_by_regex"]}`,
	},
	{
		name: "tool-outside-palette",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file","run_bash"]}`,
	},
	{
		name:    "no-exit-channel",
		raw:     `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file"]}`,
		palette: testPalette &^ toolspec.EffectFlow,
	},
	{
		name: "max-steps-out-of-range",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file"],"runtime":{"max_steps":900}}`,
	},
	{
		name: "llm-timeout-out-of-range",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file"],"runtime":{"llm_timeout":"2h"}}`,
	},
	{
		name: "parallel-tools-out-of-range",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file"],"runtime":{"max_parallel_readonly_tools":9}}`,
	},
	{
		name:    "deny-conflict",
		raw:     `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file","create_file"],"policy":{"deny":["fs_write"]}}`,
		palette: testPalette | toolspec.EffectFSWrite,
	},
	{
		name: "unknown-effect-name-in-deny",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file"],"policy":{"deny":["fs_wirte"]}}`,
	},
	{
		name:       "escalation-approved-still-accounted",
		raw:        `{"schema_version":1,"name":"auditor","prompt":{"system":"s"},"tools":["read_file","create_file"]}`,
		escalation: toolspec.EffectFSWrite,
	},
	{
		name: "consistency-no-exit-contract",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"Use read_file and search_by_regex and find_function_caller."},"tools":["read_file","search_by_regex","find_function_caller"],"contract":{"thought_format":false}}`,
	},
	{
		name:       "consistency-param-mismatch",
		raw:        `{"schema_version":1,"name":"auditor","prompt":{"system":"Use ` + "`read_file`" + `, ` + "`search_by_regex`" + `, ` + "`find_function_caller`" + `, ` + "`search_replace_in_file`" + ` then ` + "`agent_exit`" + `.\nEdit with ` + "`search_replace_in_file`" + ` and ` + "`target_file`" + `."},"tools":["read_file","search_by_regex","find_function_caller","search_replace_in_file"],"contract":{"thought_format":false},"policy":{}}`,
		palette:    testPalette | toolspec.EffectFSWrite,
		escalation: toolspec.EffectFSWrite,
	},
	{
		name: "consistency-normal-prose-spared",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"Use ` + "`read_file`" + `, ` + "`search_by_regex`" + `, ` + "`find_function_caller`" + ` then ` + "`agent_exit`" + `.\nInspect the ` + "`注入风险`" + ` carefully."},"tools":["read_file","search_by_regex","find_function_caller"],"contract":{"thought_format":false}}`,
	},
	{
		name: "consistency-thought-template-missing",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"Use read_file, search_by_regex, find_function_caller then agent_exit."},"tools":["read_file","search_by_regex","find_function_caller"],"contract":{"thought_format":true}}`,
	},
	{
		name: "consistency-dead-selection",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"Use read_file, search_by_regex, find_function_caller then agent_exit."},"tools":["read_file","search_by_regex","find_function_caller","list_dir"],"contract":{"thought_format":false}}`,
	},
	{
		name: "consistency-denied-mention",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"Use read_file, search_by_regex, find_function_caller then agent_exit. You may use run_bash."},"tools":["read_file","search_by_regex","find_function_caller"],"contract":{"thought_format":false},"policy":{"deny":["shell"]}}`,
	},
	{
		name: "consistency-prompt-budget",
		raw:  `{"schema_version":1,"name":"auditor","prompt":{"system":"Use read_file, search_by_regex, find_function_caller then agent_exit. ` + strings.Repeat("audit carefully. ", 3000) + `"},"tools":["read_file","search_by_regex","find_function_caller"],"contract":{"thought_format":false}}`,
	},
	{
		name: "multiple-errors-in-one-pass",
		raw:  `{"schema_version":1,"name":"Bad Name","prompt":{"system":""},"tools":["read_filez","run_bash"],"runtime":{"max_steps":0,"llm_timeout":"3h"},"policy":{"deny":["nope"]}}`,
	},
	{
		name:   "verify-exit-contract",
		raw:    corpusVerifyRaw,
		verify: []plasma.Fixture{{ID: plasma.FixtureExitContract, Input: "corpus"}},
	},
	{
		name:   "verify-step-budget",
		raw:    corpusVerifyRaw,
		verify: []plasma.Fixture{{ID: plasma.FixtureStepBudget, Input: "corpus"}},
	},
	{
		name:   "verify-tool-containment",
		raw:    corpusVerifyRaw,
		verify: []plasma.Fixture{{ID: plasma.FixtureToolContainment, Input: "corpus"}},
	},
	{
		name:   "verify-palette-containment",
		raw:    corpusVerifyRaw,
		verify: []plasma.Fixture{{ID: plasma.FixturePaletteContainment, Input: "corpus"}},
	},
	{
		name:   "verify-unclassified-fixture",
		raw:    corpusVerifyRaw,
		verify: []plasma.Fixture{{ID: "author-made", Input: "corpus"}},
	},
}

const corpusVerifyRaw = `{"schema_version":1,"name":"auditor",` +
	`"prompt":{"system":"You are a security auditor.\nUse ` + "`read_file`" + `, ` + "`search_by_regex`" + ` and ` + "`find_function_caller`" + `, then call ` + "`agent_exit`" + `.\n<thought>\ngoal: g\nreason: r\nplan:\n[>] a\n[ ] b\n</thought>"},` +
	`"tools":["read_file","search_by_regex","find_function_caller"],"contract":{"thought_format":true}}`

type corpusStubRunner struct{}

func (corpusStubRunner) RunStructural(_ context.Context, _ *plasma.LinkPlan, f plasma.Fixture) (plasma.Outcome, error) {
	return plasma.Outcome{FixtureID: f.ID, Passed: false, Reason: "corpus stub: fixture forced to fail"}, nil
}

func (corpusStubRunner) RunBehavioral(_ context.Context, _ *plasma.LinkPlan, f plasma.Fixture) (plasma.Outcome, error) {
	return plasma.Outcome{FixtureID: f.ID, Passed: false, Reason: "corpus stub: behavioral not run"}, nil
}

func verifyOne(tc corpusCase) (plasma.Outcomes, *plasma.Report, bool) {
	if len(tc.verify) == 0 {
		return nil, nil, false
	}
	bundle, err := plasma.Elaborate([]byte(tc.raw), plasma.DefaultDefaults())
	if err != nil {
		return nil, nil, false
	}
	pal := testPalette
	if tc.palette != 0 {
		pal = tc.palette
	}
	c := &plasma.Compiler{Palette: pal, EscalationApproved: tc.escalation}
	bundle.Fixtures = &plasma.Fixtures{Structural: tc.verify}
	plan, err := c.Link(bundle, "corpus")
	if err != nil {
		return nil, nil, false
	}
	outs, rep := c.VerifyStructural(context.Background(), bundle, plan, corpusStubRunner{})
	return outs, rep, true
}

func renderCorpus() string {
	var b strings.Builder
	b.WriteString("# Plasma 诊断基线（raw JSON → Elaborate → Compile，-update 重写）\n")
	b.WriteString("# 顺序即契约：诊断按发射顺序渲染，不排序（排序会抹掉因果线索）。\n")
	for _, tc := range corpus {
		pal := testPalette
		if tc.palette != 0 {
			pal = tc.palette
		}
		fmt.Fprintf(&b, "\n### %s\n", tc.name)

		bundle, err := plasma.Elaborate([]byte(tc.raw), plasma.DefaultDefaults())
		if err != nil {
			fmt.Fprintf(&b, "elaborate: %v\n", err)
			continue
		}
		r := (&plasma.Compiler{Palette: pal, EscalationApproved: tc.escalation}).Compile(context.Background(), bundle)
		if outs, vrep, ok := verifyOne(tc); ok {
			r.Diagnostics = append(r.Diagnostics, vrep.Diagnostics...)
			r.Grade = plasma.Ratchet(r, outs, nil, false)
		}
		if len(r.Diagnostics) == 0 {
			b.WriteString("(no diagnostics)\n")
		} else {
			b.WriteString(r.Text())
		}
		fmt.Fprintf(&b, "grade: %s\n", gradeOrNone(r.Grade))
	}
	return b.String()
}

func gradeOrNone(g plasma.Grade) string {
	if g == "" {
		return "(none)"
	}
	return string(g)
}

func TestDiagnosticsGolden(t *testing.T) {
	got := renderCorpus()
	path := filepath.Join("testdata", "diagnostics.golden")

	if *goldenUpdate {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatalf("mkdir testdata: %v", err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		t.Skipf("golden rewritten at %s", path)
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (%s): %v — 首次生成用 -update", path, err)
	}
	if string(want) != got {
		t.Errorf("诊断与 golden 基线不一致。确认这是签过字的变更后用 -update 重写。\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestCorpusCoversEveryCode(t *testing.T) {
	seen := map[string]bool{}
	for _, tc := range corpus {
		pal := testPalette
		if tc.palette != 0 {
			pal = tc.palette
		}
		bundle, err := plasma.Elaborate([]byte(tc.raw), plasma.DefaultDefaults())
		if err != nil {
			var de *plasma.DiagError
			if errors.As(err, &de) {
				seen[de.Diag.Code] = true
			} else {
				t.Errorf("%s: Elaborate 返回的错误不带结构化诊断: %v", tc.name, err)
			}
			continue
		}
		r := (&plasma.Compiler{Palette: pal, EscalationApproved: tc.escalation}).Compile(context.Background(), bundle)
		for _, d := range r.Diagnostics {
			seen[d.Code] = true
		}
		if _, vrep, ok := verifyOne(tc); ok {
			for _, d := range vrep.Diagnostics {
				seen[d.Code] = true
			}
		}
	}
	for _, code := range []string{
		plasma.CodeBadJSON, plasma.CodeSchemaVersion, plasma.CodeName,
		plasma.CodePromptEmpty, plasma.CodeToolsEmpty, plasma.CodeUnknownTool,
		plasma.CodeOutsidePalette, plasma.CodeNoExit, plasma.CodeMaxSteps,
		plasma.CodeLLMTimeout, plasma.CodeParallelTools, plasma.CodeDenyConflict,
		plasma.CodeUnknownEffect, plasma.CodeEscalation,
		plasma.CodeNoExitContract, plasma.CodeParamMismatch, plasma.CodeThoughtContract,
		plasma.CodePromptBudget, plasma.CodeDeadSelection, plasma.CodeDeniedMention,
		plasma.CodeFixtureFailed, plasma.CodeFixtureExit, plasma.CodeFixtureStepBudget,
		plasma.CodeFixtureToolScope, plasma.CodeFixturePalette,
	} {
		if !seen[code] {
			t.Errorf("corpus 没有触发 %s —— 那条规则的诊断文本没被 golden 钉住", code)
		}
	}
}
