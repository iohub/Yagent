package agents

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"yagent/internal/blackboard"
	"yagent/internal/config"
	"yagent/internal/memory"
	"yagent/internal/plasma"
	"yagent/internal/telemetry/genai"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

// 本文件取代 director.go 的三处手工装配（buildToolAdapters / buildDelegateAdapters / getToolFunc）：
// 装配规则、能力标签、授权要求都在注册表里，Director 只提供依赖（toolDeps）与委派流水线（delegateTo）。

// builtinAgent 是一个可被 delegate_ 委派的内建子 Agent。
type builtinAgent interface {
	Run(ctx context.Context, input string) (AgentResult, error)
}

// delegateSpec 描述一个内建委派目标：target 是 delegate_ 去掉前缀后的名字，
// noteAgent 是便签目录名（"repo_agent" 等，别改名，否则 /resume 恢复的旧便签路径对不上）。
type delegateSpec struct {
	target    string
	noteAgent string
	// spawn 每次调用返回一个新实例：内建 Agent 是进程级单例，并发委派复用同一份自身状态就是竞态。
	spawn func(ctx context.Context) builtinAgent
}

// delegateTargets 列出可委派的内建目标。每个 spawn 都必须先判**具体类型**的 nil 再返回，否则
// `return a.RepoAgent` 会返回"装着 nil 的 interface"（!= nil），delegateTo 的 "not wired" 守卫永不成立。
func (a *DirectorAgent) delegateTargets() map[string]delegateSpec {
	return map[string]delegateSpec{
		"repo": {"repo", "repo_agent", func(ctx context.Context) builtinAgent {
			if a.RepoAgent == nil {
				return nil
			}
			return a.RepoAgent.SpawnForDelegation(ctx)
		}},
		"coding": {"coding", "coding_agent", func(ctx context.Context) builtinAgent {
			if a.CodingAgent == nil {
				return nil
			}
			return a.CodingAgent.SpawnForDelegation(ctx)
		}},
		"chat": {"chat", "chat_agent", func(ctx context.Context) builtinAgent {
			if a.ChatAgent == nil {
				return nil
			}
			return a.ChatAgent.SpawnForDelegation(ctx)
		}},
		"devops": {"devops", "devops_agent", func(ctx context.Context) builtinAgent {
			if a.DevOpsAgent == nil {
				return nil
			}
			return a.DevOpsAgent.SpawnForDelegation(ctx)
		}},
		"browser": {"browser", "browser_agent", func(ctx context.Context) builtinAgent {
			if a.BrowserAgent == nil {
				return nil
			}
			return a.BrowserAgent.SpawnForDelegation(ctx)
		}},
	}
}

// toolDeps 组装一次工具装配所需的依赖。boardID 按会话变化（SetBoardScope 里写），
// 所以 Deps 与 Surface 都在运行期重建，不能在构造期固化。
func (a *DirectorAgent) toolDeps() *toolspec.Deps {
	d := depsFor("director", a.env, a.guard, a.boardID, a.blueprint, a.external)
	d.Files = a.files
	d.Search = a.search
	d.Flow = a.flow
	d.Deep = a.deepThinker
	d.Repo = a.repo
	d.Delegate = a.delegateTo
	d.Disabled = a.disabledAgents
	// 生成器可用性由这一侧决定，降级原因随端口一起走（Surface.Skipped 才有话可说，ADR-15）。
	d.Plasma = plasmaGate{gen: a.plasmaGen, reason: a.plasmaWhy}
	return d
}

// rebuildSurface 按当前依赖重建工具面，并重新挂回已注册的生成式 Agent：registerCustomAgent 追加的
// 是"当前那一份 Surface"，而本函数会整份换掉 —— 漏了这一步，加载期装进来的 Agent 下一轮对话就消失。
func (a *DirectorAgent) rebuildSurface() *tools.Surface {
	s := surfaceFor(toolspec.ProfileDirector, a.toolDeps(), a.Name())
	if len(a.materializedAcrossTurns) > 0 {
		names := make([]string, 0, len(a.materializedAcrossTurns))
		for name := range a.materializedAcrossTurns {
			names = append(names, name)
		}
		s.RestoreMaterialized(names)
	}
	a.surface = s
	a.mountRegisteredAgents()
	return s
}

// mountRegisteredAgents 把注册表里的生成式 Agent 挂到当前 Surface 上（metaHandler.List 字典序，跨进程确定）。
func (a *DirectorAgent) mountRegisteredAgents() {
	if a.surface == nil || a.metaHandler == nil {
		return
	}
	for _, ca := range a.metaHandler.List() {
		if skipped := a.surface.Add(customAgentSpec(ca)); len(skipped) > 0 {
			// 同名/依赖缺失都会落到这里。不是致命错误（工具面仍然可用），但必须可见。
			slog.Warn("custom agent tool mount skipped", "delegate", "delegate_"+ca.Name,
				"reasons", describeSkipped(skipped))
		}
	}
}

// carryOverMaterialized 把本轮已取回的冷工具带回进程级记忆，下轮重建 Surface 时直接恢复，不必重复 load_tool。
func (a *DirectorAgent) carryOverMaterialized() {
	if a.surface == nil {
		return
	}
	if a.materializedAcrossTurns == nil {
		a.materializedAcrossTurns = map[string]bool{}
	}
	for _, name := range a.surface.Materialized() {
		a.materializedAcrossTurns[name] = true
	}
}

// surfaceOrDefault 返回当前工具面；构造期之后的任何路径都应已有，兜底重建只为防御。
func (a *DirectorAgent) surfaceOrDefault() *tools.Surface {
	if a.surface == nil {
		return a.rebuildSurface()
	}
	return a.surface
}

// delegateTo 是全部 delegate_ 工具的唯一实现：解析 context_refs → 便签板 → 子任务 rollout →
// 档位路由 → 运行 → 写便签 → 分级摘要（超预算落 artifact）。
func (a *DirectorAgent) delegateTo(ctx context.Context, target string, params map[string]interface{}) (out interface{}, retErr error) {
	task, ok := params["task"].(string)
	if !ok || strings.TrimSpace(task) == "" {
		return nil, fmt.Errorf("task parameter required")
	}

	if target == "meta" {
		return a.runMetaDesign(ctx, task)
	}

	spec, known := a.delegateTargets()[target]
	if !known {
		// Meta 在运行期注册的 Custom Agent 走这条路。
		if ca, found := a.metaHandler.Get("delegate_" + target); found {
			return a.runCustomAgent(ctx, ca, task)
		}
		return nil, fmt.Errorf("unknown delegate target %q", target)
	}

	agent := spec.spawn(ctx)
	if agent == nil {
		return nil, fmt.Errorf("sub-agent %q is not wired", target)
	}

	packedTask, unresolved := a.packDelegateTask(task, params, target)
	ctx = blackboard.WithBoardID(ctx, a.boardID)
	if rolloutWriter := a.createRolloutWriter(ctx, target, task); rolloutWriter != nil {
		defer rolloutWriter.Close()
		ctx = memory.WithRolloutWriter(ctx, rolloutWriter)
	}
	ctx = a.routeCtx(ctx, target, task)

	// 子 invoke_agent span（设计文档 §6 要点 4 / §7 #5）：子 Agent 是同进程同步调用，所以
	// 这是父 execute_tool span 的真子节点 —— 父 ctx 就是 directorToolRunner.Call 一路传下来
	// 的那份（已带 execute_tool span，且 board/rollout/route 的值都在，StartInvokeAgent 只
	// 往上叠一层，原值不丢）。**不置 Root**：一条 task 只有根 span 另起 trace。
	//
	// agent.name 走受控枚举（§6 要点 6）：内置目标名（coding / repo / …）原样命中白名单，
	// Custom Agent 的真实名落到 genai 的 agent id 属性，绝不进 agent name 属性（那会打爆基数）。
	// conversation.id 与根 span 同值（a.taskID，一次 task 一个）；取不到时回落 rollout
	// session id，仍取不到就是空 —— 不编一个假 ID。
	agentName, agentID := genai.SanitizeAgentName(target)
	convID := a.taskID
	if convID == "" {
		convID = memory.RolloutSessionIDFrom(ctx)
	}
	runCtx, span := genai.StartInvokeAgent(ctx, genai.InvokeAgentOptions{
		AgentName:      agentName,
		AgentID:        agentID,
		ConversationID: convID,
		Description:    "yagent sub-agent delegation",
	})
	defer span.End()
	invokeStart := time.Now()
	// 命名返回值 + defer：子 Agent 报错、收尾摘要报错、panic 展开三条路径都要记 duration
	// 并关 span（LIFO：先记 / 置错，最后 End）。遥测 off 时 span 为 nil，均安全。
	defer func() {
		genai.RecordInvokeAgentDuration(agentName, time.Since(invokeStart).Seconds())
		if retErr != nil {
			span.SetError(retErr)
		}
	}()

	result, err := agent.Run(runCtx, packedTask)
	// 结果交给本次调用的载体，由 directorToolRunner 在 ad.Call 返回后注入记忆并写 RunState。
	// 这里不直接碰 Director 上的全局槽 —— 并行委派下那会串味（见 delegationOutcome）。
	recordDelegationOutcome(ctx, result)
	noteRef := a.writeDelegateNote(spec.noteAgent, "delegate_"+target, task, result, err)
	// 便签引用进遥测账本（ADR-6 的 note_ref）：只记工具名的话，事后无法从一次委派追到它写下的结论。
	recordDelegationNoteRef(ctx, noteRef)
	return a.applyEnhancedCommander(target, task, result, err, noteRef, unresolved)
}

// delegate_meta 的实现已整体搬到 plasma_meta.go（runMetaDesign）：这条路径只剩驱动器 + 判定 + 装配。

// runCustomAgent 用 plan 解析出的工具名清单装配该 Agent 的工具面并跑一轮；步数/超时/压缩等
// 运行参数来自 bundle.runtime（LinkPlan.Config），由 executeCustomAgent 的 applyExecutorConfig 套上。
func (a *DirectorAgent) runCustomAgent(ctx context.Context, ca *CustomAgent, task string) (string, error) {
	// 升级门在装配**之前**：未批准时越权工具根本不在清单里，装出来的 Agent 是能力残缺的版本。
	if err := a.ensureEscalationApproved(ctx, ca.Name); err != nil {
		return "", err
	}

	// 生效工具面与能力上限：plasma 产物读加载期登记的坐标（批准后换成复核过的），老路径回落到 CustomAgent 字段 + PlasmaPalette。
	toolsUsed := ca.ToolsUsed
	palette := plasma.PlasmaPalette
	if info, ok := a.plasmaAgentInfoOf(ca.Name); ok {
		toolsUsed = info.Tools
		palette = info.Palette
	}

	deps := a.toolDeps()
	selected, unknown, rejected := toolspec.MatchNames(toolsUsed, palette, deps)
	if len(unknown) > 0 {
		slog.Warn("custom agent asked for unregistered tools", "agent", ca.Name, "unknown", unknown)
	}
	if len(rejected) > 0 {
		slog.Warn("custom agent asked for tools outside the director palette", "agent", ca.Name, "rejected", rejected)
	}
	names := make([]string, 0, len(selected)+1)
	for _, s := range selected {
		names = append(names, s.Name)
	}

	profile := toolspec.Profile{Agent: ca.Name, Names: names}
	surface := surfaceFor(profile, deps, ca.DisplayName)

	return a.executeCustomAgent(ctx, ca, surface, task)
}

// registerCustomAgent 把新设计的 Agent 注册成一个 delegate_<name> 工具，当场可执行、同一回合的
// 下一步就对模型可见（Defs() 每步重算）；返回 false 表示同名已存在（metaHandler 拒绝覆盖）。
func (a *DirectorAgent) registerCustomAgent(ca *CustomAgent) bool {
	delegateName := "delegate_" + ca.Name
	if err := a.metaHandler.Register(ca); err != nil {
		slog.Info("Custom agent already registered", "name", delegateName)
		return false
	}

	// Surface.Add 是 Custom Agent 唯一的注册通道：它挂的就是"模型下一步要看的东西"，同名重复注册会被拒绝并记进返回值。
	if a.surface == nil {
		a.rebuildSurface()
		return true // rebuildSurface 会从注册表里把它挂上
	}
	if skipped := a.surface.Add(customAgentSpec(ca)); len(skipped) > 0 {
		slog.Warn("custom agent tool registration skipped", "delegate", delegateName,
			"reasons", describeSkipped(skipped))
	}
	slog.Info("Custom agent registered", "delegate_name", delegateName, "display_name", ca.DisplayName, "tools", ca.ToolsUsed)
	return true
}

// customAgentSpec 是一个生成式 Agent 的**唯一** Spec 表达式：registerCustomAgent（本回合立即可用）
// 与 mountRegisteredAgents（每次 rebuildSurface 重新挂回）共用，写两份必然漂移。
func customAgentSpec(ca *CustomAgent) *toolspec.Spec {
	delegateName := "delegate_" + ca.Name
	return &toolspec.Spec{
		Name:      delegateName,
		Effect:    toolspec.EffectDelegate,
		Frequency: toolspec.Hot,
		Mutates:   true,
		Audience:  []string{"director"},
		Brief:     "委派给自定义 Agent " + ca.DisplayName,
		Available: func(d *toolspec.Deps) (bool, string) {
			return d.Delegate != nil, "Director 未装配委派能力"
		},
		Describe: func(d *toolspec.Deps) string {
			return fmt.Sprintf("Delegate to %s — a custom specialized agent designed by Meta-Agent. %s",
				ca.DisplayName, ca.Description)
		},
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			if d.Delegate == nil {
				return nil, fmt.Errorf("delegate 未装配")
			}
			return func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
				return d.Delegate(ctx, ca.Name, params)
			}, nil
		},
	}
}

func describeSkipped(skipped []toolspec.SkippedTool) []string {
	out := make([]string, 0, len(skipped))
	for _, s := range skipped {
		out = append(out, s.Name+": "+s.Reason)
	}
	return out
}

// customAgentPromptSection 生成 system prompt 里的自定义 Agent 清单（取自注册表与 metaHandler）。
// 三条纪律：顺序是 metaHandler.List 的字典序且拼在 system prompt 末尾（唯一的易变段，抖动不及其余各段
// 的前缀缓存）；每行按 `[plasma] catalog_line_chars` 截断（描述来自 bundle，长度不可控）；
// 截断必须留省略账（哪几行被剪、阈值多少、去哪看全文）—— 静默剪短与静默丢失同形。
func (a *DirectorAgent) customAgentPromptSection() string {
	agents := a.metaHandler.List()
	if len(agents) == 0 {
		return ""
	}
	lineChars := config.GlobalPlasma().CatalogLineChars
	var b strings.Builder
	b.WriteString("\n\n### Custom Agents\nThese agents were generated by plasma and are available for delegation:\n\n")
	clipped := 0
	for _, ca := range agents {
		desc, cut := clipCatalogLine(ca.Description, lineChars)
		if cut {
			clipped++
		}
		fmt.Fprintf(&b, "- **%s** (`delegate_%s`): %s\n", ca.DisplayName, ca.Name, desc)
	}
	if clipped > 0 {
		fmt.Fprintf(&b, "\n(%d of %d descriptions truncated to %d chars by [plasma] catalog_line_chars; "+
			"full text: `yagent plasma list`)\n", clipped, len(agents), lineChars)
	}
	b.WriteString("\nUse these agents via their delegate tools for tasks matching their specializations.\n")
	return b.String()
}
