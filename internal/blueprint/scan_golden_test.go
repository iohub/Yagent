package blueprint

import (
	"reflect"
	"strings"
	"testing"
)

func TestScanSelfGolden(t *testing.T) {
	snap, err := Scan("../..", DefaultOptions())
	if err != nil {
		t.Fatalf("本仓自扫失败: %v", err)
	}
	if snap.ModulePath != "yagent" {
		t.Fatalf("ModulePath = %q, 要 %q", snap.ModulePath, "yagent")
	}
	if len(snap.Leaves) != 53 {
		// 53 (was 52): one new piece, internal/sandbox -- OS-level sandbox policy (Policy / SBPL
		// compile / probe / Wrap / Linux mock), the first landing step of Phase 1+2 in
		// docs/sandbox-implementation-design.md. Only 1 out-edge: -> internal/config (reads
		// GlobalSandbox / SandboxConfig's profile and min_tier enum); config does not point
		// back, so no cycle. It had 0 in-edges at the time; the wiring (run_bash foreground /
		// background, PTC startSession, main.go helper) was added in the second step of the
		// same landing -- for the 3 in-edges see the 202/202 paragraph below. Files: policy.go
		// / wrap.go (untagged) + seatbelt.go (darwin) + linux_mock.go (linux) + 3 *_test.go +
		// AGENTS.md, all inside the piece, no sub-package.
		// Verified the source with `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/sandbox/...`.
		//
		// 52 (was 51): PTC Phase 1 adds one piece, internal/ptc -- the host-side kernel (path
		// hardening, manifest, verification cache, ptc_runner.py subprocess protocol); see
		// `git log --diff-filter=A -- internal/ptc`. It only imports three in-module packages,
		// none points back, no cycle: -> embedbin (dispatching to ~/.yagent/bin),
		// -> projectid (script root is split into per-project id directories), -> toolspec
		// (PTCPort / PTCatalogEntry / Limits contract). The only in-edge comes from
		// internal/tools (the six ptc_* tools and the Surface implementation of PTCPort).
		// 17 files in the piece (9 source + 8 test), no sub-package. For the edge count change
		// see the 198/198 paragraph below.
		//
		// 50 (was 51): keyword completion removed, the whole internal/dict piece is gone
		// (`git ls-tree HEAD -- internal/dict` -> only completion.go / defaults.go /
		// defaults_kw.txt, which import only the standard library, 0 out-edges; the single
		// reference site in the repo was `yagent/internal/dict` in
		// internal/tui/tui_model.go). internal/tui/completion.go and completion_test.go,
		// removed in the same change, were both inside an existing piece, so the piece count
		// is unchanged.
		// 51 (was 50): one new piece, internal/telemetry -- the OTel GenAI-style observability
		// foundation (`git log --diff-filter=A -- internal/telemetry` -> 024f672; first time
		// this directory appears). 14 files: internal/telemetry itself + the
		// internal/telemetry/genai sub-package (genai folds into the parent piece, no piece of
		// its own) + tests; 2 out-edges:
		//   - -> internal/supervise: store.go's flush goroutine goes through supervise.Root().Go
		//     (bare go is hard-banned repo-wide, so a new package's background work must hang
		//     off the root domain);
		//   - -> internal/artifact: genai/content.go hands YAGENT_TELEMETRY_CONTENT=ref content
		//     references to the artifact store (it only imports it; artifact does not point
		//     back, no cycle).
		// Checked the source line by line with
		// `go list -f '{{.ImportPath}}: {{.Imports}}' ./internal/telemetry/...`; other than
		// that the piece imports only the standard library (zero external dependencies is a
		// hard constraint of this layer).
		//
		// 50/182: actually scanning this repo adds two pieces (each confirmed with
		// `git ls-tree -d <previous golden commit> <dir>` to be a **new directory**, not the
		// scanner re-slicing existing directories):
		//   - internal/acp: the ACP protocol adapter (4e1163a, the whole stdio stack), 9 files,
		//     6 out-edges (-> app / http / memory / messaging / supervise / thinklink) +
		//     1 in-edge (the root package);
		//   - internal/agents/toolresult: the write-side tool result budget gate (22dc035, P0-B),
		//     1 file, 4 out-edges (-> artifact / compression / tokenutil / toolspec) + 2 in-edges
		//     (internal/agents, internal/agents/director).
		// The other 2 new edges come from director connecting to artifact and tokenutil for the
		// first time (22dc035's oversized delegated result flush; also a new dependency, neither
		// points back to director, no cycle).
		// Total 167 + 7 (acp) + 6 (toolresult) + 2 (director) = 182, each verified with
		// `go list -f '{{.Imports}}' <pkg>`.
		// Note: `scripts` is not part of this increment -- it was already a piece at 9628794
		// (containing only the Go code of scripts/protoc-gen-yagent, 0 import edges) and is
		// counted in the old 48 pieces.
		// Previous 48: one new piece, internal/steering (the realtime steering mailbox, imports
		// only the standard library).
		// The one before, 47: P10 adds the top-level `plasma/` Python package (contract / state /
		// sampling / generate / explain / cli and 13 files in all) -- the first .py code piece in
		// the repo, hence one more piece; `plasma/tests` and `plasma/testdata` do not become
		// pieces of their own (the former folds into its parent, the latter is excluded by the
		// testdata rule). Edge count unchanged (155/155 at P10 time): Python produces no Go import
		// edges.
	}
	out, in := 0, 0
	for i := range snap.Leaves {
		out += snap.Leaves[i].EdgesOutTotal
		in += snap.Leaves[i].EdgesInTotal
	}
	// 194/194 (piece count 50): one **fewer edge** than the previous 195/195 -- internal/tui no
	// longer imports internal/dict (keyword completion removed: the only reference sites were the
	// dict construction in tui_model.go and GetKeywordCompletions in completion.go). dict itself
	// imports only the standard library and is a zero-out-edge leaf piece, so out / in each -1.
	// Re-checked with `go list -f '{{.Imports}}' ./internal/tui` and
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./...` that nothing else changed.
	// 195/195 (piece count 51): one **new dependency** over the previous 194/194 -- internal/app
	// imports internal/artifact for the first time (app.go's initOnce.Do registers artifact.GC,
	// the same startup cleanup site as blackboard.GC). `go list -f '{{.ImportPath}} {{.Imports}}'
	// ./internal/app` confirmed this is the only new edge, and artifact itself only added
	// stdlib imports like log/slog / sort / strings (GC and instrumentation); it does not point
	// back at app (no cycle).
	//
	// 194/194 (piece count 51): one **new dependency** over the previous 193/193 -- internal/telemetry
	// imports internal/util for the first time (store.go rewrites the whole span envelope through
	// util.AtomicWrite: write a temp file in the same directory then rename, the repo's only atomic
	// write implementation, ratcheted by scripts/check_no_inline_atomic_write.sh). Checked with
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/telemetry` that this is the only new
	// edge; util depends only on the standard library and does not point back at telemetry (no
	// cycle). The change also has 0 other edge changes: the new otlp.go / otlp_decode.go import
	// only the standard library.
	//
	// 193/193 (piece count 51): relative to the previous 182/182, the 11 **new dependencies** all
	// come from the new piece internal/telemetry (checked edge by edge with
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./...`):
	//   1. 2 new out-edges: -> internal/supervise (the flush goroutine hangs off the root domain),
	//      -> internal/artifact (genai's content ref mode writes the artifact store);
	//   2. 9 in-edges: internal/{agents, agents/director, app, compression, llm, logging,
	//      memory, messaging, recovery} -> internal/telemetry(-/genai). Both target packages
	//      import only the standard library + supervise/artifact (neither points back), no cycle.
	// 182/182 (piece count 50): relative to the previous 167/167, the 15 **new dependencies** all
	// come from the two new pieces and director's flush chain (each confirmed with
	// `go list -f '{{.Imports}}'`, target packages do not point back):
	//   1. internal/acp 7: root -> acp, acp -> app / http / memory / messaging / supervise / thinklink;
	//   2. internal/agents/toolresult 6: toolresult -> artifact / compression / tokenutil / toolspec,
	//      plus internal/agents, internal/agents/director -> toolresult;
	//   3. internal/agents/director 2: -> artifact, -> tokenutil (oversized delegated result flush).
	// 167/167: the second batch of realtime steering changes (the sub-agent injection point + TUI
	// submit-while-running) brings two **new dependencies**; both packages add only this one edge
	// to internal/steering (steering imports only the standard library, does not point back, no
	// cycle), each confirmed with `go list -f '{{.Imports}}'`:
	//   1. internal/agents (executor_steer.go injects a sub-agent's own context at
	//      RunAgentLoop's step boundary and on the no-tool_calls branch);
	//   2. internal/tui (tui_steer.go Posts text submitted while running into the mailbox on the
	//      task ctx).
	// 165/165: the first batch of realtime steering changes brings two **new dependencies**;
	// both packages add only this one edge to internal/steering (steering imports only the
	// standard library, does not point back, no cycle), each confirmed with
	// `go list -f '{{.Imports}}'`:
	//   1. internal/http (task_gate.go attaches a mailbox to the task ctx, the same assembly site
	//      as the pause gate);
	//   2. internal/agents/director (planner_steer.go injects at the step boundary and before the
	//      wrap-up decision).
	// 163/163: P0-3's "long tool argument generation progress" wires the consumer side of
	// status_update(phase=tool_args) into two places, each bringing one **new dependency**
	// (each confirmed with `go list`, both add only the internal/llm edge, llm does not point
	// back at them, no cycle):
	//   1. internal/tui (tui_update_tasks.go dispatches the payload by llm.ToolArgsProgressPhase);
	//   2. internal/messaging/consumers (consumers/tui.go uses the same predicate, the realtime
	//      channel path).
	// After the same change the delegate slot queue heartbeat (phase=delegate_queue) reuses that
	// same pair of constants, so no further edge was added.
	// 161/161: the agent_exit payload cap ([agent] max_exit_payload_bytes) also got its own copy
	// of the predicate on the Director side (director cannot import the gate package, see
	// check_no_agents_import), so internal/agents/director imports internal/toolspec for the
	// first time -- ExitToolName is the single literal source, and copying a literal would create
	// a second place to change on a rename. `go list -f '{{.Imports}}' ./internal/agents/director`
	// confirmed this is the only new edge; toolspec is still a stdlib-only leaf, no cycle.
	// 160/160: weekly model catalog auto-update (internal/models/autoupdate.go) makes models
	// import internal/supervise (the background download goes through supervise.Root().Go --
	// bare go is hard-banned repo-wide) and internal/util (writing to disk may only go through
	// util.AtomicWrite) for the first time; both are **new dependencies**, confirmed with go
	// list, and neither package points back at models (no cycle).
	// 158/158: the cognitive tools' (deepthinking/design) LLM budget had to become configurable
	// (it used to be a hardcoded 10m and also dropped the cancellation signal via WithoutCancel);
	// the fix brings two **new dependencies**, each confirmed with `go list`:
	//   1. internal/tools imports internal/config for the first time (tools/cog_budget.go reuses
	//      config.DefaultCogToolTimeout so the fallback constant lives in one place only; config
	//      depends only on util, no cycle);
	//   2. internal/agents imports internal/supervise for the first time (executor.go starts a
	//      heartbeat goroutine during tool execution -- bare go is hard-banned repo-wide;
	//      supervise is still a leaf that nothing points back at).
	// 156/156: P12b makes internal/tui import plasma for the first time -- the `/plasma` and
	// `/proposals` slash commands need to read the **same ledger** (store listing, report.json
	// diagnostics, promote results, proposal persistence and verdicts). A second formatter on
	// the TUI side would inevitably drift from the CLI, so plasma's exported functions are reused;
	// `go list` confirmed this is the only new edge and plasma's own import set did not change
	// (it is still a leaf package).
	// 155/155: after P9a removed the Go-side Meta-Agent and handed generation over to plasma,
	//   1. internal/app imports plasma for the first time (assembles the trampoline and the
	//      startup workdir GC, app/plasma.go);
	//   2. internal/agents imports embedbin for the first time (the plasma availability predicate
	//      has to locate plasma.pyz; plasma_gate.go and the spawner read the same on-disk path).
	// Both are **new dependencies** rather than moves, each confirmed with go list.
	// 153/153: P7's `yagent plasma` CLI lives in the root package (cmd_plasma{,_run,_render}.go),
	// so the root package imports plasma and toolspec for the first time (two new edges). The root
	// package is not a leaf, so leaf-ness is unaffected.
	// 151/151: P2 makes plasma import thinklink (reusing ThoughtPlan.Validate instead of
	// rewriting the thought contract) and tokenutil (stage 4's budget must use the same counter as
	// the compression threshold), two new edges. Both are measured leaves.
	// Previous 149/149: P1 makes agents import plasma for the first time (the tool pool ad and
	// admission both switch to PlasmaPalette).
	// 148/148: the new internal/plasma (P0) brings plasma->toolspec, plasma->util, agents->util
	// (`toSnakeCase` single-sourced as `util.SnakeCase`). Verified each with
	// go list -f '{{.Imports}}' before updating.
	// Earlier 145/145: help and authorization moved from a modal to a footer panel, and
	// components/user_help_dialog.go was deleted with it.
	//
	// 202/202 (piece count 53): wiring internal/sandbox into two spawn sites brings 3 **new
	// dependencies** (verified edge by edge with
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/tools ./internal/ptc .` and
	// `grep -rln "yagent/internal/sandbox" --include=*.go .`; the piece count is unchanged --
	// these are existing pieces pointing at the new piece, no new piece and no move):
	//   1. internal/tools -> internal/sandbox (system_operations.go's foreground/background
	//      run_bash each call sandbox.Wrap + sandbox.Engaged);
	//   2. internal/ptc -> internal/sandbox (proc.go's startSession calls sandbox.Wrap);
	//   3. root -> internal/sandbox (the __sandbox_exec helper seam in main.go).
	// sandbox points back only at internal/config (1 out-edge, see the 199/199 paragraph above),
	// no cycle; the root package is not a leaf, so leaf-ness is unaffected.
	//
	// 199/199 (piece count 53): the new internal/sandbox brings 1 **new dependency** --
	// sandbox -> internal/config (policy.go reads GlobalSandbox()'s profile / min_tier /
	// extra_*_paths / deny_paths / env_passthrough, wrap.go reads Enabled and EnvPassthrough).
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/sandbox/...` confirmed it is the only
	// new edge; config does not point back at sandbox, no cycle. sandbox also imports context /
	// syscall and other stdlib packages (the seatbelt.go probe has to run /usr/bin/sandbox-exec);
	// all stdlib, so not module edges.
	//
	// 198/198 (piece count 52): PTC Phase 1 brings 4 **new dependencies**, all around the new
	// piece internal/ptc (verified with
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/ptc ./internal/tools`):
	//   1. 3 new out-edges: -> embedbin (~/.yagent/bin dispatch), -> projectid (script root split
	//      per project id), -> toolspec (PTCPort / PTCatalogEntry / Limits contract);
	//   2. 1 in-edge: internal/tools -> internal/ptc (the six ptc_* tools + Surface implementing
	//      PTCPort).
	// None of the three target packages points back at internal/ptc, and toolspec is still a
	// zero-out-edge leaf. The internal/config reference added to internal/tools in the same change
	// is not a new edge -- config was already in tools' import set (cog_budget.go).
	//
	// 204/204 (piece count 53): making the OTel trace message-body reporting level configurable
	// (`[telemetry] content` + the TUI settings panel) brings 2 **new dependencies**; both
	// packages add only this one edge to internal/telemetry (verified the source with
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/config ./internal/tui`; telemetry
	// imports only the standard library + artifact / supervise / util, none of which it points
	// back at, no cycle):
	//   1. internal/config -> internal/telemetry: config.go's LoadFromFile applies an explicit,
	//      valid [telemetry] content value via telemetry.SetContentMode (missing/invalid ->
	//      ResetContentMode), and persist.go additionally has PersistTelemetryContent to write
	//      the key back;
	//   2. internal/tui -> internal/telemetry: tui_update_commands.go's settings panel row shows
	//      telemetry.ContentModeValue().String(), and applyTelemetryContent sets the runtime
	//      override.
	// 205/205 (piece count 53): PTC funnel instrumentation (26e73ec "feat(ptc): add funnel metrics
	// for Programmatic Tool Calling") brings 1 **new dependency**: internal/tools ->
	// internal/telemetry (the first instrumentation surface). Three files import it for the first
	// time: ptc_operations.go (the six ptc_help/write/edit/read/check/run tools record
	// ptc.tool_calls_total and similar counters), surface.go (surface_total counter),
	// workspace_guard.go (out-of-bounds interception counter). Verified the source with
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/tools ./internal/telemetry`:
	// telemetry imports only the standard library + supervise / util, does not point back at
	// tools, no cycle. `git grep -l internal/telemetry 01d85cb -- internal/tools` is empty,
	// confirming the base had no such edge. The rest of the change adds no new edges:
	// internal/agents/ptc_prompt.go newly imports internal/tools, but
	// internal/agents -> internal/tools already existed (executor.go); likewise for
	// internal/agents -> internal/telemetry. The piece count is still 53 -- all new files fall
	// inside existing pieces.
	if out != 205 || in != 205 {
		t.Fatalf("模块级边数 out=%d in=%d, golden 是 205/205 —— 形状变了，先确认变化来源", out, in)
	}
	for i := 1; i < len(snap.Leaves); i++ {
		if snap.Leaves[i-1].Dir >= snap.Leaves[i].Dir {
			t.Fatalf("Leaves 未按 Dir 排序: %q >= %q", snap.Leaves[i-1].Dir, snap.Leaves[i].Dir)
		}
	}
	var found bool
	for i := range snap.Leaves {
		l := &snap.Leaves[i]
		if l.Dir == "codeseek" {
			found = true
			if !l.Submodule || len(l.Files) != 0 {
				t.Fatalf("codeseek 应是整片 submodule leaf: sub=%v files=%d", l.Submodule, len(l.Files))
			}
		}
	}
	if !found {
		t.Fatal("codeseek submodule 未成为整片 leaf —— 目录分支跳过失效")
	}
	for i := range snap.Leaves {
		dir := snap.Leaves[i].Dir
		for _, seg := range strings.Split(dir, "/") {
			if DefaultBlacklistSet()[seg] {
				t.Fatalf("片路径 %q 含黑名单段 %q", dir, seg)
			}
		}
		if strings.HasPrefix(dir, "internal/blueprint/testdata") {
			t.Fatalf("fixture 目录 %q 不得进本仓实测（黑名单失效会污染 golden）", dir)
		}
	}
	for i := range snap.Leaves {
		if len(snap.Leaves[i].Fingerprint) != 64 {
			t.Fatalf("片 %q 指纹长度 %d, 要 64", snap.Leaves[i].Dir, len(snap.Leaves[i].Fingerprint))
		}
	}
	again, err := Scan("../..", DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snap, again) {
		t.Fatal("本仓两次自扫结果不一致 —— 违反确定性（I15 前置）")
	}
}

func DefaultBlacklistSet() map[string]bool {
	set := make(map[string]bool, len(DefaultBlacklist))
	for _, name := range DefaultBlacklist {
		set[name] = true
	}
	return set
}
