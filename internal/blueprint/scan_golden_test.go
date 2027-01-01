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
		// 53（前 52）：新增 internal/sandbox 一片 —— OS 级沙箱策略（Policy / SBPL 编译 /
		// 探针 / Wrap / Linux mock），docs/sandbox-implementation-design.md 的 Phase 1+2
		// 落地第一步。只 1 条出边：→ internal/config（读 GlobalSandbox / SandboxConfig
		// 的 profile 与 min_tier 枚举），config 不回指、不成环；当时 0 条入边，
		// 接线（run_bash 前后台 / PTC startSession / main.go helper）已在同一次落地的
		// 第二步补上 —— 3 条入边见下面 202/202 那段。文件：policy.go / wrap.go
		// （无标签）+ seatbelt.go（darwin）+ linux_mock.go（linux）+ 3 个 *_test.go +
		// AGENTS.md，全在片内、无子包。
		// 用 `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/sandbox/...` 对过来源。
		//
		// 52（前 51）：PTC Phase 1 新增一片 internal/ptc —— 宿主侧内核（路径加固、manifest、
		// 校验缓存、ptc_runner.py 子进程协议），`git log --diff-filter=A -- internal/ptc` 可查。
		// 它只 import 三个 module 内包、均不回指、不成环：→ embedbin（~/.yagent/bin 的分发）、
		// → projectid（脚本根按项目 id 分目录）、→ toolspec（PTCPort / PTCatalogEntry /
		// Limits 契约）。唯一入边来自 internal/tools（六个 ptc_* 工具与 Surface 实现的
		// PTCPort）。片内 17 个文件（9 源 + 8 测试），无子包。边数变化见下面 198/198 那段。
		//
		// 50（前 51）：删除关键词补全功能，internal/dict 整片移除（`git ls-tree HEAD
		// -- internal/dict` → 只有 completion.go / defaults.go / defaults_kw.txt 三个文件，
		// 只 import 标准库，0 条出边；全仓唯一引用点是 internal/tui/tui_model.go 的
		// `yagent/internal/dict`）。同次改动删掉的 internal/tui/completion.go 与
		// completion_test.go 都在既有片内，不改变片数。
		// 51（前 50）：新增 internal/telemetry 一片 —— OTel GenAI 风格可观测性底座
		// （`git log --diff-filter=A -- internal/telemetry` → 024f672；本仓首次出现
		// 该目录）。14 个文件：internal/telemetry 本体 + internal/telemetry/genai 子包
		// （genai 折叠进父片、不单独成片）+ 测试；2 条出边：
		//   - → internal/supervise：store.go 的落盘 goroutine 走 supervise.Root().Go
		//     （裸 go 全仓硬禁，新包的唯一后台工作必须挂根域）；
		//   - → internal/artifact：genai/content.go 把 YAGENT_TELEMETRY_CONTENT=ref 的
		//     内容引用交给 artifact store（只 import 它，artifact 不回指，不成环）。
		// 用 `go list -f '{{.ImportPath}}: {{.Imports}}' ./internal/telemetry/...` 逐条
		// 对过来源；除此之外该片只 import 标准库（零外部依赖是这层的硬约束）。
		//
		// 50/182：本仓实扫新增两片（均用 `git ls-tree -d <上次 golden 提交> <dir>` 确认过
		// 是**新目录**，不是扫描器把既有目录重新切片）：
		//   - internal/acp：ACP 协议适配器（4e1163a，stdio 一整套），9 个文件，6 条出边
		//     （→app / http / memory / messaging / supervise / thinklink）+ 1 条入边（根包）；
		//   - internal/agents/toolresult：写入侧工具结果预算闸门（22dc035，P0-B），1 个文件，
		//     4 条出边（→artifact / compression / tokenutil / toolspec）+ 2 条入边
		//     （internal/agents、internal/agents/director）。
		// 另 2 条新边来自 director 首次直连 artifact 与 tokenutil（22dc035 的
		// 超预算委派结果落盘，同样是新增依赖，两条都不回指 director、不成环）。
		// 合计 167 + 7（acp）+ 6（toolresult）+ 2（director）= 182，逐条用
		// `go list -f '{{.Imports}}' <pkg>` 对过来源。
		// 注意：`scripts` 不在这次增量里 —— 9628794 时它已是一片（内容只有
		// scripts/protoc-gen-yagent 的 Go 代码，0 条 import 边），算在旧的 48 片内。
		// 上一版 48：新增 internal/steering（实时 steering 邮箱，只 import 标准库）多出一片。
		// 再上一版 47：P10 新增顶层 `plasma/` Python 包（contract/state/sampling/generate/explain/cli 等
		// 13 个文件）—— 它是仓库里第一个 .py 代码片，因此多出一片；`plasma/tests` 与
		// `plasma/testdata` 不单独成片（前者折叠进父片、后者被 testdata 规则排除）。
		// 边数不变（155/155，P10 当时）：Python 不产生 Go import 边。
		t.Fatalf("片数 = %d, golden 是 52 —— 形状变了，先确认变化来源再更新数字", len(snap.Leaves))
	}
	out, in := 0, 0
	for i := range snap.Leaves {
		out += snap.Leaves[i].EdgesOutTotal
		in += snap.Leaves[i].EdgesInTotal
	}
	// 194/194（片数 50 时）：相对上一版 195/195 **少 1 条边** —— internal/tui 不再
	// import internal/dict（关键词补全删除：唯一的引用点是 tui_model.go 的词典构造与
	// completion.go 的 GetKeywordCompletions）。dict 自身只 import 标准库、是零出边的
	// 叶子片，因此 out / in 各 -1。用 `go list -f '{{.Imports}}' ./internal/tui` 与
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./...` 复核过没有别的变化。
	// 195/195（片数 51 时）：相对上一版 194/194 多 1 条**新增依赖** —— internal/app
	// 首次 import internal/artifact（app.go 的 initOnce.Do 里挂 artifact.GC，与
	// blackboard.GC 同一处启动清理）。用
	// `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/app` 确认过只多这一条边，
	// artifact 自身只多 import 了 log/slog / sort / strings 等标准库（GC 与埋点），
	// 不回指 app（不成环）。
	//
	// 194/194（片数 51 时）：相对上一版 193/193 多 1 条**新增依赖**——internal/telemetry
	// 首次 import internal/util（store.go 的 span 信封整份重写走 util.AtomicWrite：写同目录
	// 临时文件再 rename，全仓唯一原子写实现，棘轮 scripts/check_no_inline_atomic_write.sh）。
	// 用 `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/telemetry` 确认过只多这一条边，
	// util 只依赖标准库、不回指 telemetry（不成环）。同一改动另有 0 条边变化：新增的
	// otlp.go / otlp_decode.go 只 import 标准库。
	//
	// 193/193（片数 51 时）：相对上一版 182/182 的 11 条**新增依赖**全部来自新片
	// internal/telemetry（`go list -f '{{.ImportPath}} {{.Imports}}' ./...` 逐条对过）：
	//   ① 新片 2 条出边：→ internal/supervise（落盘 goroutine 挂根域）、
	//      → internal/artifact（genai 的 content ref 模式写 artifact store）；
	//   ② 9 条入边：internal/{agents, agents/director, app, compression, llm, logging,
	//      memory, messaging, recovery} → internal/telemetry(-/genai)。两个目标包都
	//      只 import 标准库 + supervise/artifact（都不回指），不成环。
	// 182/182（片数 50 时）：相对上一版 167/167 的 15 条**新增依赖**，来源全部落在两个
	// 新片与 director 的落盘链上（逐条用 `go list -f '{{.Imports}}'` 确认，目标包都不回指）：
	//   ① internal/acp 7 条：根包 → acp，acp → app / http / memory / messaging / supervise / thinklink；
	//   ② internal/agents/toolresult 6 条：toolresult → artifact / compression / tokenutil / toolspec，
	//      以及 internal/agents、internal/agents/director → toolresult；
	//   ③ internal/agents/director 2 条：→ artifact、→ tokenutil（超预算委派结果落盘）。
	// 167/167：实时 steering 的第二批改动（子 Agent 注入点 + TUI 运行中提交）带来两条
	// **新增依赖**，两个包都只多 internal/steering 这一条（steering 只 import 标准库，
	// 不回指，不成环），逐条用 `go list -f '{{.Imports}}'` 确认过来源：
	//   ① internal/agents（executor_steer.go 在 RunAgentLoop 的 step 边界与无 tool_calls
	//      分支注入子 Agent 自己的上下文）；
	//   ② internal/tui（tui_steer.go 把运行中提交的文本 Post 到任务 ctx 上的邮箱）。
	// 165/165：实时 steering 的第一批改动带来两条**新增依赖**，两个包都只多
	// internal/steering 这一条（steering 只 import 标准库，不回指，不成环），逐条用
	// `go list -f '{{.Imports}}'` 确认过来源：
	//   ① internal/http（task_gate.go 在任务 ctx 上挂 mailbox，与暂停闸门同一个装配点）；
	//   ② internal/agents/director（planner_steer.go 在 step 边界与收尾判定前注入）。
	// 163/163：P0-3 的「长工具参数生成进度」把 status_update(phase=tool_args) 的消费侧
	// 接到了两处，各带来一条**新增依赖**（逐条用 `go list` 确认过来源，两处都只多
	// internal/llm 这一条，llm 不回指它们，不成环）：
	//   ① internal/tui（tui_update_tasks.go 按 llm.ToolArgsProgressPhase 分派 payload）；
	//   ② internal/messaging/consumers（consumers/tui.go 同判据，实时通道那一路）。
	// 同一次改动之后委派槽排队心跳（phase=delegate_queue）复用同一对常量，没有再新增边。
	// 161/161：agent_exit 载荷上限（[agent] max_exit_payload_bytes）的判据在 Director 侧也立了
	// 一份（director 不能 import 门面包，见 check_no_agents_import），于是
	// internal/agents/director 首次直接 import internal/toolspec —— ExitToolName 是唯一的
	// 字面量来源，抄一份字面量等于给改名留第二条要改的地方。用
	// `go list -f '{{.Imports}}' ./internal/agents/director` 确认过只多这一条边，
	// toolspec 仍是只依赖标准库的叶子，不成环。
	// 160/160：模型目录按周自动更新（internal/models/autoupdate.go）让 models 首次
	// import internal/supervise（后台下载走 supervise.Root().Go —— 裸 go 全仓硬禁）
	// 与 internal/util（落盘只准走 util.AtomicWrite）；两条都是**新增依赖**，
	// 用 go list 确认过来源，且两个包都不回指 models（不成环）。
	// 158/158：认知类工具（deepthinking/design）的 LLM 预算必须能配（此前是硬编码 10m，
	// 且用 WithoutCancel 丢掉了取消信号），修复带来两条**新增依赖**，逐条用 `go list` 确认过来源：
	//   ① internal/tools 首次 import internal/config（tools/cog_budget.go 复用
	//      config.DefaultCogToolTimeout，兜底常量只留一处；config 只依赖 util，不成环）；
	//   ② internal/agents 首次 import internal/supervise（executor.go 在工具执行期起心跳
	//      goroutine —— 裸 go 全仓硬禁，supervise 仍是不回指的叶子）。
	// 156/156：P12b 让 internal/tui 首次 import plasma —— `/plasma` 与 `/proposals`
	// 两个斜杠命令要读的是**同一批账目**（store 列表、report.json 诊断、promote 结果、
	// 提案落盘与判决）。在 TUI 侧另写一份格式化必然与 CLI 漂，
	// 所以复用的是 plasma 的导出函数；`go list` 逐条确认过只多这一条边，
	// plasma 自身的 import 集合没动（它仍是 leaf 包）。
	// 155/155：P9a 删掉 Go 侧 Meta-Agent、把生成职责交给 plasma 之后，
	//   ① internal/app 首次 import plasma（装配 trampoline 与启动期 workdir GC，app/plasma.go）；
	//   ② internal/agents 首次 import embedbin（plasma 可用性判据要定位 plasma.pyz，
	//      plasma_gate.go 与 spawner 读同一个落盘路径）。
	// 两条都是**新增依赖**而不是搬家，逐条用 go list 确认过来源。
	// 153/153：P7 的 `yagent plasma` CLI 落在根包（cmd_plasma{,_run,_render}.go），
	// 于是根包首次 import plasma 与 toolspec（两条新边）。根包不是叶子，不影响叶子性。
	// 151/151：P2 让 plasma 再 import thinklink（复用 ThoughtPlan.Validate，不重写 thought 契约）
	// 与 tokenutil（阶段 4 的预算必须与压缩阈值同一个计数器），两条新边。两者都已实测是叶子包。
	// 上一版 149/149：P1 让 agents 首次 import plasma（工具池广告与准入同改用 PlasmaPalette）。
	// 148/148：新增 internal/plasma（P0）带来 plasma→toolspec、plasma→util、agents→util
	//（`toSnakeCase` 单源化成 `util.SnakeCase`）。更新前用 go list -f '{{.Imports}}' 逐条确认过。
	// 更早 145/145：求助与授权从弹窗改成 footer 面板，components/user_help_dialog.go 随之删除。
	//
	// 202/202（片数 53 时）：把 internal/sandbox 接到两个 spawn 点上带来 3 条**新增依赖**
	// （用 `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/tools ./internal/ptc .`
	// 与 `grep -rln "yagent/internal/sandbox" --include=*.go .` 逐条对过，片数不变 ——
	// 都是既有片对新片，没有新片也没有搬家）：
	//   ① internal/tools → internal/sandbox（system_operations.go 的前后台 run_bash 各调
	//      一次 sandbox.Wrap + sandbox.Engaged）；
	//   ② internal/ptc → internal/sandbox（proc.go 的 startSession 调 sandbox.Wrap）；
	//   ③ 根包 → internal/sandbox（main.go 的 __sandbox_exec helper 接缝）。
	// sandbox 只回指 internal/config（1 条出边，见上面 199/199 那段），不成环；
	// 根包不是叶子，不影响叶子性。
	//
	// 199/199（片数 53 时）：新增 internal/sandbox 带来 1 条**新增依赖** ——
	// sandbox → internal/config（policy.go 读 GlobalSandbox() 的 profile / min_tier /
	// extra_*_paths / deny_paths / env_passthrough，wrap.go 读 Enabled 与 EnvPassthrough）。
	// 用 `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/sandbox/...` 确认过只多这
	// 一条边；config 不回指 sandbox，不成环。sandbox 自身还 import context / syscall 等
	// 标准库（seatbelt.go 探针要起 /usr/bin/sandbox-exec），都是标准库、不算模块边。
	//
	// 198/198（片数 52 时）：PTC Phase 1 带来 4 条**新增依赖**，全部围绕新片 internal/ptc
	// （用 `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/ptc ./internal/tools` 逐条对过）：
	//   ① 新片 3 条出边：→ embedbin（~/.yagent/bin 分发）、→ projectid（脚本根按项目分目录）、
	//      → toolspec（PTCPort / PTCatalogEntry / Limits 契约）；
	//   ② 1 条入边：internal/tools → internal/ptc（六个 ptc_* 工具 + Surface 实现 PTCPort）。
	// 三个目标包都不回指 internal/ptc，toolspec 仍是零出边叶子。同次改动里 internal/tools
	// 新增的 internal/config 引用不算新边 —— config 早已在 tools 的 import 集里（cog_budget.go）。
	//
	// 204/204（片数 53 时）：OTel trace 消息体上报档位可配（`[telemetry] content` + TUI
	// 设置面板）带来 2 条**新增依赖**，两个包都只多 internal/telemetry 这一条
	// （用 `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/config ./internal/tui` 对过
	// 来源；telemetry 只 import 标准库 + artifact / supervise / util，不回指它们、不成环）：
	//   ① internal/config → internal/telemetry：config.go 的 LoadFromFile 把 [telemetry]
	//      content 的显式合法值落成 telemetry.SetContentMode（没写/非法值则
	//      ResetContentMode），persist.go 另有 PersistTelemetryContent 写回该键；
	//   ② internal/tui → internal/telemetry：tui_update_commands.go 的设置面板行显示
	//      telemetry.ContentModeValue().String()，applyTelemetryContent 落运行期 override。
	// 205/205（片数 53 时）：PTC 漏斗埋点（26e73ec "feat(ptc): add funnel metrics for
	// Programmatic Tool Calling"）带来 1 条**新增依赖**：internal/tools →
	// internal/telemetry（首个埋点面）。三个文件首次 import 它：ptc_operations.go
	// （ptc_help/write/edit/read/check/run 六个工具记 ptc.tool_calls_total 等计数）、
	// surface.go（surface_total 计数）、workspace_guard.go（越界拦截计数）。
	// 用 `go list -f '{{.ImportPath}} {{.Imports}}' ./internal/tools ./internal/telemetry`
	// 对过来源：telemetry 只 import 标准库 + supervise / util，不回指 tools、不成环。
	// `git grep -l internal/telemetry 01d85cb -- internal/tools` 为空，证实 base 无此边。
	// 同批其余改动不产生新边：internal/agents/ptc_prompt.go 新 import 了
	// internal/tools，但 internal/agents → internal/tools 早已存在（executor.go）；
	// internal/agents → internal/telemetry 亦然。片数仍 53 —— 新增文件全部落在既有片内。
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
