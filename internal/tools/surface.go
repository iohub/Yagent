package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/toolspec"
)

// Surface 是一个 Agent 在一次运行中的工具面：
//   - 按画像解析出该当有的工具并构造适配器（取代 5 个 lookupToolFunc switch）；
//   - 承载 deferred schema 状态：Cold 工具只在目录里出现 name+Brief，
//     模型调 load_tool（或被我们兜底 teach 一次）后才带完整参数声明；
//   - materialize 是 append-only 的，绝不回收，避免工具列表来回抖动。
//
// 每步都要重新取 Defs()：这是 deferred 生效的前提，也顺带修掉了
// "本回合注册的 Custom Agent 要到下一回合才可见"的老限制。
type Surface struct {
	mu sync.Mutex

	profile  toolspec.Profile
	deps     *toolspec.Deps
	opts     SurfaceOptions
	adapters map[string]*Adapter
	tiers    map[string]toolspec.Frequency
	// advertised 是缓存的完整声明列表；materialize/Add 之后失效。
	advertised []llm.ToolDef
	catalog    string
	// materialized 记录已取回完整 schema 的 Cold 工具。
	materialized map[string]bool
	skipped      []toolspec.SkippedTool
	// ptcCatalog 是"允许被 PTC 脚本回调"的规格目录（Callers 含 CallerProgrammatic），
	// manifest 的唯一来源。只登记资格，可见性（冷工具是否已取回）在 PTCManifest 里判。
	ptcCatalog map[string]toolspec.PTCatalogEntry
}

// SurfaceOptions 控制 deferred 行为。Deferred=false 时所有工具一律带完整声明，
// 相当于把本次重构的行为退回历史，是留給排障的开关。
type SurfaceOptions struct {
	Deferred     bool
	BudgetTokens int
}

// NewSurface 按画像与依赖构造工具面。deps 里的能力缺失不会报错：
// 对应工具会被跳过并记进 Skipped()，由装配自检汇总打印。
func NewSurface(profile toolspec.Profile, deps *toolspec.Deps, opts SurfaceOptions) *Surface {
	if deps == nil {
		deps = &toolspec.Deps{AgentName: profile.Agent}
	}
	s := &Surface{
		profile:      profile,
		deps:         deps,
		opts:         opts,
		adapters:     make(map[string]*Adapter),
		tiers:        make(map[string]toolspec.Frequency),
		materialized: make(map[string]bool),
		ptcCatalog:   make(map[string]toolspec.PTCatalogEntry),
	}
	// deferred 的开关归 Surface 所有：调用方（或测试探针）预填的这两个字段不能被
	// 当成"已开启"，否则 opts.Deferred=false 也关不干净。
	if opts.Deferred {
		// load_tool 的执行器就是 Surface 自己；必须在 Match 之前挂上，
		// 否则它的 Available 判定会把自己排除掉。
		deps.LoadTool = s.executeLoadTool
		deps.DeferSchemas = true
	} else {
		deps.LoadTool = nil
		deps.DeferSchemas = false
	}
	// PTC 端口也是 Surface 自己（与 deps.LoadTool 同形）：必须在 rebuild() 之前挂上，
	// 否则六个 ptc_* 工具的 Available（ptcAvailable 先看 d.PTC 是否 nil）会把它们全判否。
	// [tools.ptc] 没开时明确置 nil —— 调用方预填的端口不能越权打开 PTC。
	if config.GlobalPTC().Enabled {
		deps.PTC = s
	} else {
		deps.PTC = nil
	}
	s.rebuild()
	// 漏斗第一档（只加埋点，不改装配）：装配完才判得出这次 PTC 落在 disabled / unavailable /
	// exposed 哪一档 —— 没开、开了但前置条件不满足、还是模型真的看得到 ptc_run，三种情况
	// 对"采纳率低"的解释完全不同，指标不拆开就没法区分。
	telemetry.RecordPTCSurface(s.ptcStage(), profile.Agent)
	return s
}

// ptcStage 把这次装配在 PTC 漏斗上的位置归一成三档之一：
//   - disabled：   [tools.ptc].enabled = false（上一段已把 deps.PTC 置 nil，六个工具全被判否）；
//   - unavailable：enabled 但前置条件不满足（python3 不在 PATH / 脚本根不可用），六个工具
//     一起进了 Skipped()；
//   - exposed：    enabled 且 ptc_run 真的在工具面上。
//
// 只读 s.adapters：本方法只由 NewSurface 在构造收尾调用，此刻没有并发读者，不为一次
// 计数去拷一份 Names()（那要分配 + 排序）。
func (s *Surface) ptcStage() string {
	if !config.GlobalPTC().Enabled {
		return telemetry.PTCStageDisabled
	}
	if _, ok := s.adapters["ptc_run"]; ok {
		return telemetry.PTCStageExposed
	}
	return telemetry.PTCStageUnavailable
}

// NewSurfaceFromAdapters 组装一个只装给定适配器的工具面：不查注册表、不分 deferred
// （opts 零值 ⇒ hidden() 恒 false ⇒ Lookup 一律 StateReady）。
//
// 它存在的理由不是省事，而是**不让测试自带第二个载体**：执行循环问"这个工具有没有、
// 只读吗、声明是什么"只能经 Surface 回答之后，测试也必须用 Surface 表达"这个 Agent
// 有哪些工具"。C3 之前测试往 ExecutorConfig.Adapters 里塞、生产只填 Surface，于是
// 并行谓词扫着一条生产永远为空的列表 —— 测试全绿而并行一次都没发生（设计稿 R1）。
func NewSurfaceFromAdapters(agentDisplay string, adapters ...*Adapter) *Surface {
	s := &Surface{
		profile:      toolspec.Profile{Agent: agentDisplay},
		deps:         &toolspec.Deps{AgentName: agentDisplay},
		adapters:     make(map[string]*Adapter, len(adapters)),
		tiers:        make(map[string]toolspec.Frequency, len(adapters)),
		materialized: make(map[string]bool),
	}
	for _, ad := range adapters {
		if ad == nil || ad.Name() == "" {
			continue
		}
		s.adapters[ad.Name()] = ad
		s.tiers[ad.Name()] = toolspec.Hot
	}
	s.invalidate()
	return s
}

// rebuild 解析画像 → 评估可用性 → 构造适配器 → 计算档位与目录。
// 落选的工具一律带原因记进 Skipped()，不做静默丢弃。
func (s *Surface) rebuild() {
	specs := toolspec.MatchAll(s.profile, s.deps)
	ordered := make([]string, 0, len(specs))
	for _, spec := range specs {
		if ok, reason := spec.AvailableFor(s.deps); !ok {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: reason})
			continue
		}
		fn, err := spec.Build(s.deps)
		if err != nil {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: err.Error()})
			continue
		}
		ad := NewAdapter(spec.Name, spec.Description(s.deps), fn).
			WithSchema(spec.Parameters()).
			WithReadOnly(spec.IsReadOnly()).
			WithBrief(spec.Brief)
		s.adapters[spec.Name] = ad
		s.tiers[spec.Name] = s.profile.Tier(spec)
		s.recordPTC(spec)
		ordered = append(ordered, spec.Name)
	}

	// 外部工具（MCP）走第二条通道：不进全局注册表，按画像矩阵过滤后追加。
	// 画像是"谁能拿到外部能力"的唯一表达 —— 少了这道过滤，chat / browser 也会看到
	// 第三方工具，而 §4.5 的矩阵正是那次评审物。
	for _, spec := range s.deps.ExternalSpecs {
		if spec == nil {
			continue
		}
		if !spec.Effect.Has(s.profile.Grant) || spec.Effect.Has(s.profile.Deny) {
			continue
		}
		if s.adapters[spec.Name] != nil {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: "与静态工具同名，静态优先"})
			continue
		}
		if ok, reason := spec.AvailableFor(s.deps); !ok {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: reason})
			continue
		}
		fn, err := spec.Build(s.deps)
		if err != nil {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: err.Error()})
			continue
		}
		ad := NewAdapter(spec.Name, spec.Description(s.deps), fn).
			WithSchema(spec.Parameters()).
			WithReadOnly(spec.IsReadOnly()).
			WithBrief(spec.Brief)
		s.adapters[spec.Name] = ad
		s.tiers[spec.Name] = spec.Frequency
		s.recordPTC(spec)
		ordered = append(ordered, spec.Name)
	}
	// 统一挂 guard：历史上三处 appender 各自记得再调一次，漏一处就是一个不受
	// 工作区边界检查的工具。集中构造之后这个坑不存在了。
	SetGuardOnAdapters(adaptersFor(s.adapters, ordered), guardOf(s.deps))
	s.applyBudget(ordered)
	s.invalidate()
}

// applyBudget 在超出每步声明预算时，把 Warm 工具按声明体积从大到小降级成 Cold。
// 只动 Warm：Hot 是显式选择，Cold 已经在目录里，流程控制类由 Validate() 挡住不许降级。
func (s *Surface) applyBudget(ordered []string) {
	if !s.opts.Deferred || s.opts.BudgetTokens <= 0 {
		return
	}
	for {
		if s.opts.BudgetTokens-s.estimatedTokens(ordered) >= 0 {
			return
		}
		candidate := s.warmestLargest(ordered)
		if candidate == "" {
			return // 预算再紧也不能动 Hot：流程控制与元工具降级会让模型失去收尾能力
		}
		s.tiers[candidate] = toolspec.Cold
	}
}

// warmestLargest 返回当前仍为 Warm 且声明体积最大的工具名；没有候选时返回空串。
func (s *Surface) warmestLargest(ordered []string) string {
	best, bestSize := "", -1
	for _, name := range ordered {
		if s.tiers[name] != toolspec.Warm {
			continue
		}
		if size := s.declarationSize(name); size > bestSize {
			best, bestSize = name, size
		}
	}
	return best
}

// declarationSize 是该工具完整声明的字节数。
func (s *Surface) declarationSize(name string) int {
	ad, ok := s.adapters[name]
	if !ok {
		return 0
	}
	data, err := json.Marshal(ad.ToToolDef())
	if err != nil {
		return 0
	}
	return len(data)
}

// estimatedTokens 估算将要发出的声明总量。
// 用字节数近似而不是 tiktoken：这个数字只用来决定降级顺序，每步都要算，
// 不值得为它引入 tokenizer 的 CPU 开销；误差对"谁先降级"的判断无影响。
func (s *Surface) estimatedTokens(ordered []string) int {
	total := 0
	for _, name := range ordered {
		if s.tiers[name] == toolspec.Cold && !s.materialized[name] {
			total += len(name) + len(catalogBrief(s.adapters[name], name)) + 8 // 目录里一行
			continue
		}
		total += s.declarationSize(name) / 4
	}
	return total
}

func (s *Surface) invalidate() {
	s.advertised = nil
	s.catalog = ""
}

// Defs 返回本步要发给模型的完整工具声明（按名排序，保持 provider 端前缀稳定）。
func (s *Surface) Defs() []llm.ToolDef {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.advertised != nil {
		return s.advertised
	}

	defs := make([]llm.ToolDef, 0, len(s.adapters))
	for name, ad := range s.adapters {
		if s.hidden(name) {
			continue
		}
		defs = append(defs, ad.ToToolDef())
	}
	// 没有任何待取回的冷工具时，load_tool 只是噪音。
	if _, pending := s.pendingCatalog(); !pending {
		defs = dropToolByName(defs, "load_tool")
	}
	SortToolDefs(defs)
	s.advertised = defs
	return defs
}

// Catalog 是注入 system prompt 的冷工具目录；无冷工具时返回空串。
func (s *Surface) Catalog() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.catalog != "" {
		return s.catalog
	}
	lines, ok := s.catalogLines()
	if !ok {
		s.catalog = ""
		return ""
	}
	s.catalog = strings.Join(lines, "\n")
	return s.catalog
}

// catalogLines 生成目录正文。目录只在有冷工具时才存在，此时 load_tool 也必须在场。
func (s *Surface) catalogLines() ([]string, bool) {
	names, pending := s.pendingCatalog()
	if !pending {
		return nil, false
	}
	lines := []string{
		"## Deferred tools",
		"You currently see only their name and one-line summary. Call `load_tool` with the names you need to fetch their full parameter schema, then call them. Batch several names into one call.",
	}
	for _, name := range names {
		lines = append(lines, "- "+name+": "+catalogBrief(s.adapters[name], name))
	}
	return lines, true
}

// pendingCatalog 返回还没取回 schema 的冷工具名（排序后）。
func (s *Surface) pendingCatalog() ([]string, bool) {
	if !s.opts.Deferred {
		return nil, false
	}
	var names []string
	for name, tier := range s.tiers {
		if tier != toolspec.Cold || s.materialized[name] {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, false
	}
	sort.Strings(names)
	return names, true
}

// hidden 报告该工具此刻是否不该出现在完整声明里。
// deferred 关闭时没有任何东西是隐藏的 —— 这个开关必须能整体退回历史行为。
func (s *Surface) hidden(name string) bool {
	if !s.opts.Deferred {
		return false
	}
	if name == "load_tool" {
		_, pending := s.pendingCatalog()
		return !pending
	}
	return s.tiers[name] == toolspec.Cold && !s.materialized[name]
}

// ToolState 是 Lookup 的三态结果。
type ToolState int

const (
	// StateReady：已带完整声明，正常执行。
	StateReady ToolState = iota
	// StateColdKnown：注册表里有、但模型还没取回 schema。
	StateColdKnown
	// StateUnknown：这个 Agent 根本没有这个工具。
	StateUnknown
)

// Lookup 按名取适配器与其可见性状态。执行循环据此决定"正常执行 / 先 teach 一次 / 报未找到"。
func (s *Surface) Lookup(name string) (*Adapter, ToolState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ad, ok := s.adapters[name]
	if !ok {
		return nil, StateUnknown
	}
	if s.hidden(name) {
		return ad, StateColdKnown
	}
	return ad, StateReady
}

// Materialize 取回若干冷工具的完整 schema 并让它们从下一步起进入完整声明。
// 返回给模型的文本包含每个工具的 name/description/parameters。
func (s *Surface) Materialize(names []string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.opts.Deferred {
		return "", fmt.Errorf("deferred schema 未启用（[tools.deferred] enabled=false）")
	}
	if len(names) == 0 {
		return "", fmt.Errorf("names 不能为空")
	}
	if len(names) > maxLoadToolNames {
		names = names[:maxLoadToolNames]
	}

	var loaded []string
	var unknown []string
	var notDeferred []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		ad, ok := s.adapters[name]
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		if !s.hidden(name) {
			// 已经在完整声明里了（非 Cold，或已取回过）：不再重复登记，只回一句提示。
			notDeferred = append(notDeferred, name)
			continue
		}
		s.materialized[name] = true
		s.invalidate()
		loaded = append(loaded, schemaText(ad, name))
	}

	var b strings.Builder
	for _, l := range loaded {
		b.WriteString(l)
		b.WriteString("\n")
	}
	if len(loaded) > 0 {
		b.WriteString("Now call the tool with these parameters.\n")
	}
	if len(notDeferred) > 0 {
		fmt.Fprintf(&b, "Already available (no need to load): %s\n", strings.Join(notDeferred, ", "))
	}
	if len(unknown) > 0 {
		fmt.Fprintf(&b, "Unknown: %s\n", strings.Join(unknown, ", "))
		if pending, ok := s.pendingCatalog(); ok {
			fmt.Fprintf(&b, "Deferred tools available to load: %s\n", strings.Join(pending, ", "))
		} else {
			b.WriteString("No deferred tools remain in this run.\n")
		}
	}
	if len(loaded) == 0 && len(notDeferred) == 0 && len(unknown) == 0 {
		return "", fmt.Errorf("names 里没有可加载的工具")
	}
	return b.String(), nil
}

func (s *Surface) executeLoadTool(_ context.Context, params map[string]interface{}) (interface{}, error) {
	names := stringSliceParam(params, "names")
	if len(names) == 0 {
		return nil, fmt.Errorf("load_tool requires a non-empty 'names' array")
	}
	return s.Materialize(names)
}

// Add 追加运行期注册的规格（Meta 设计的 Custom Agent 的 delegate_<name>）。
// 追加后立即执行得到支持，且因为 Defs() 每步重算，同一回合的下一步就对模型可见。
func (s *Surface) Add(specs ...*toolspec.Spec) []toolspec.SkippedTool {
	s.mu.Lock()
	defer s.mu.Unlock()

	var skipped []toolspec.SkippedTool
	added := make([]*Adapter, 0, len(specs))
	for _, spec := range specs {
		if spec == nil {
			continue
		}
		if s.adapters[spec.Name] != nil {
			// 重复追加会悄悄换掉执行器（旧适配器仍可能被正在飞行的步骤引用）。
			// 现在只有 Meta 注册路径可能走到这里，同名 Custom Agent 已被
			// metaHandler.Register 拒绝，所以这层是防御性的：记录并忽略。
			skipped = append(skipped, toolspec.SkippedTool{Name: spec.Name, Reason: "同名工具已存在，忽略重复注册"})
			continue
		}
		if ok, reason := spec.AvailableFor(s.deps); !ok {
			skipped = append(skipped, toolspec.SkippedTool{Name: spec.Name, Reason: reason})
			continue
		}
		fn, err := spec.Build(s.deps)
		if err != nil {
			skipped = append(skipped, toolspec.SkippedTool{Name: spec.Name, Reason: err.Error()})
			continue
		}
		ad := NewAdapter(spec.Name, spec.Description(s.deps), fn).
			WithSchema(spec.Parameters()).
			WithReadOnly(spec.IsReadOnly()).
			WithBrief(spec.Brief)
		s.adapters[spec.Name] = ad
		s.tiers[spec.Name] = spec.Frequency
		s.recordPTC(spec)
		added = append(added, ad)
	}
	if len(added) > 0 {
		SetGuardOnAdapters(added, guardOf(s.deps))
		s.invalidate()
	}
	return skipped
}

// Materialized 返回已取回 schema 的工具名（排序后），供 rollout 持久化。
func (s *Surface) Materialized() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.materialized))
	for name, on := range s.materialized {
		if on {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// RestoreMaterialized 在 /resume 时恢复上次的取回记录，避免续跑重新付一遍 load_tool。
func (s *Surface) RestoreMaterialized(names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, name := range names {
		if _, ok := s.adapters[name]; ok && !s.materialized[name] {
			s.materialized[name] = true
			changed = true
		}
	}
	if changed {
		s.invalidate()
	}
}

// Skipped 返回因依赖缺失而没注册的工具及原因。
func (s *Surface) Skipped() []toolspec.SkippedTool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]toolspec.SkippedTool(nil), s.skipped...)
}

// Adapters 返回全部已构造的适配器（按名排序），供测试与目录展示对齐。
func (s *Surface) Adapters() []*Adapter {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.adapters))
	for name := range s.adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	return adaptersFor(s.adapters, names)
}

// Names 返回工具面里的全部工具名（排序后），golden 测试用。
func (s *Surface) Names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.adapters))
	for name := range s.adapters {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Tier 报告某工具在当前档位下的实际频率档。deferred 关闭时一律是 Hot ——
// 档位是 deferred 的概念，关掉后不存在"冷工具"。
func (s *Surface) Tier(name string) toolspec.Frequency {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.opts.Deferred {
		return toolspec.Hot
	}
	return s.tiers[name]
}

func adaptersFor(m map[string]*Adapter, names []string) []*Adapter {
	out := make([]*Adapter, 0, len(names))
	for _, n := range names {
		if ad, ok := m[n]; ok {
			out = append(out, ad)
		}
	}
	return out
}

func guardOf(deps *toolspec.Deps) *WorkspaceGuard {
	g, ok := deps.Guard.(*WorkspaceGuard)
	if !ok {
		return nil
	}
	return g
}

func dropToolByName(defs []llm.ToolDef, name string) []llm.ToolDef {
	out := defs[:0]
	for _, d := range defs {
		if d.Function.Name == name {
			continue
		}
		out = append(out, d)
	}
	return out
}

// maxLoadToolNames 与 schemas.json 里 load_tool 的 maxItems 保持一致。
const maxLoadToolNames = 8

func schemaText(ad *Adapter, name string) string {
	payload := map[string]interface{}{
		"name":        name,
		"description": ad.Description(),
		"parameters":  ad.schema,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return name + ": schema unavailable: " + err.Error()
	}
	return string(data)
}

// catalogBrief 给冷工具目录里的一行简介。取值顺序：
// 适配器自带的 Brief > 静态注册表 Brief > 描述首句。
//
// 为什么把适配器放最前：toolspec.Brief(name) 查的是静态注册表，
// 动态工具（外部 MCP）在那里查不到 —— 顺序写反的话 Spec.Brief 对它们形同虚设，
// 目录里会出现一行截断的英文描述。
func catalogBrief(ad *Adapter, name string) string {
	if ad != nil {
		if b := ad.Brief(); b != "" {
			return b
		}
	}
	if b := toolspec.Brief(name); b != "" {
		return b
	}
	if ad == nil {
		return name
	}
	return truncateRunes(toolspec.FirstSentence(ad.Description()), 60)
}

// ---------- PTC 端口（toolspec.PTCPort） ----------

// recordPTC 把"允许被 PTC 脚本回调"的规格登记进 ptcCatalog —— manifest 的唯一来源。
// 调用方必须已持锁（rebuild 在构造期调用，Add 全程持锁）。
//
// 只收 Programmatic() 为真的：direct-only 的工具连条目都不该存在，否则 PTCCall 就得在
// 一张更宽的 map 上再判一次资格，而漏判一次就是脚本能调 run_bash。Output 取 Inline.Output
// 优先（动态规格自带），否则回落 schemas.json 的 output（静态规格）。
func (s *Surface) recordPTC(spec *toolspec.Spec) {
	if !spec.Programmatic() {
		return
	}
	out := ptcOutputSchema(spec)
	if len(out) == 0 {
		// Validate 已经保证 programmatic 工具必须有 output；这里再挡一次是为了不把
		// "没有输出声明"的条目放进 manifest —— 脚本会照着空 schema 猜字段名。
		return
	}
	if s.ptcCatalog == nil {
		s.ptcCatalog = make(map[string]toolspec.PTCatalogEntry)
	}
	s.ptcCatalog[spec.Name] = toolspec.PTCatalogEntry{
		Name:        spec.Name,
		Description: spec.Description(s.deps),
		Parameters:  spec.Parameters(),
		Output:      out,
	}
}

func ptcOutputSchema(spec *toolspec.Spec) map[string]interface{} {
	if spec.Inline != nil && len(spec.Inline.Output) > 0 {
		return spec.Inline.Output
	}
	out, _ := toolspec.GetOutputSchema(spec.Name)
	return out
}

// PTCManifest 返回此刻允许被 PTC 脚本调用的工具声明（按名排序）。
//
// 只收 hidden(name)==false（= StateReady）的条目：冷工具还没取回 schema 就进 manifest，
// 等于让脚本调用一个连参数都不知道的工具；而 PTC 脚本自己无权把冷工具"变热"
// （那是模型 direct 调 load_tool 的事，PTCCall 里也不做 Materialize）。
func (s *Surface) PTCManifest() []toolspec.PTCatalogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]toolspec.PTCatalogEntry, 0, len(s.ptcCatalog))
	for name, entry := range s.ptcCatalog {
		if _, ok := s.adapters[name]; !ok {
			continue
		}
		if s.hidden(name) {
			continue
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// PTCCall 按名调用一个允许被脚本回调的工具。
//
// 四道关，缺一不可：
//  1. Lookup → 必须 StateReady：未知工具、以及 deferred 下还没取回 schema 的冷工具都拒；
//  2. ptcCatalog 里有条目：Programmatic 资格的运行期复核（画像与外部规格都可能变）；
//  3. 参数二次校验：required 齐全、未知键拒绝、基本类型匹配 schema —— 脚本是生成出来的，
//     "拼错一个字段名被静默忽略"会得到一个拿着默认值跑出来的错误结论；
//  4. Adapter.Call：guard.Check / RequestAuth → fn → json.Marshal。
//
// 返回的是工具结果本身；纯字符串结果包成 {"text": ...}（toolspec.Schema.Output 的
// object 约定）—— 所有工具对生成代码都是同一种形状，不用猜"读出来的到底是不是 dict"。
func (s *Surface) PTCCall(ctx context.Context, name, argsJSON string) (interface{}, error) {
	ad, state := s.Lookup(name)
	if state != StateReady || ad == nil {
		return nil, fmt.Errorf("工具 %s 不允许被 PTC 脚本调用（此刻不在工具面上）", name)
	}
	entry, ok := s.ptcEntry(name)
	if !ok {
		return nil, fmt.Errorf("工具 %s 不允许被 PTC 脚本调用（未声明 CallerProgrammatic）", name)
	}
	args, err := decodePTCArgs(argsJSON, entry.Parameters)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("%s: 参数无法序列化: %w", name, err)
	}
	raw, err := ad.Call(ctx, string(payload))
	if err != nil {
		return nil, err
	}
	var result interface{}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return nil, fmt.Errorf("%s: 工具结果不是合法 JSON: %w", name, err)
	}
	if str, ok := result.(string); ok {
		return map[string]interface{}{"text": str}, nil
	}
	return result, nil
}

func (s *Surface) ptcEntry(name string) (toolspec.PTCatalogEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.ptcCatalog[name]
	return e, ok
}

// decodePTCArgs 解析并校验脚本传来的参数对象，返回归一化后的 map。
//
// 用 json.Decoder + UseNumber：数字保持 json.Number，不经 float64 兜一圈
// （大整数在 float64 里会失真，而 start_line 这类参数一旦变成 1.0000000000000002
// 就会被类型校验拒掉）。required 齐全、未知键拒绝、基本类型匹配 schema。
func decodePTCArgs(argsJSON string, schema map[string]interface{}) (map[string]interface{}, error) {
	trimmed := strings.TrimSpace(argsJSON)
	if trimmed == "" {
		trimmed = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var raw interface{}
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("参数不是合法 JSON: %v", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("参数不是单个 JSON 对象（后面还有多余内容）")
	}
	obj, ok := raw.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("参数必须是 JSON 对象，收到 %T", raw)
	}

	props, _ := schema["properties"].(map[string]interface{})
	for _, req := range schemaRequired(schema) {
		if _, present := obj[req]; !present {
			return nil, fmt.Errorf("缺少必填参数 %s（可用：%s）", req, ptcArgNames(props))
		}
	}
	for key, val := range obj {
		prop, known := props[key]
		if !known {
			return nil, fmt.Errorf("未知参数 %s（可用：%s）", key, ptcArgNames(props))
		}
		if err := checkPTCArgType(key, val, prop); err != nil {
			return nil, err
		}
	}
	return obj, nil
}

// schemaRequired 取 parameters.required（缺失时为空）。
func schemaRequired(schema map[string]interface{}) []string {
	raw, ok := schema["required"].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func ptcArgNames(props map[string]interface{}) string {
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "（无）"
	}
	return strings.Join(names, ", ")
}

// checkPTCArgType 做"基本类型匹配"这一层：string / integer / number / boolean /
// array / object。不深挖 items 与嵌套 required —— 那是被调工具自己的事，这里只拦
// 住"明显传错了类型"（字符串当数字、数组当对象）。
func checkPTCArgType(key string, val, prop interface{}) error {
	spec, ok := prop.(map[string]interface{})
	if !ok {
		return nil // schema 没给对象形状：不猜
	}
	want, _ := spec["type"].(string)
	if want == "" {
		return nil
	}
	if val == nil {
		return fmt.Errorf("参数 %s 不能是 null", key)
	}
	switch want {
	case "string":
		if _, ok := val.(string); !ok {
			return fmt.Errorf("参数 %s 必须是字符串，收到 %T", key, val)
		}
	case "boolean":
		if _, ok := val.(bool); !ok {
			return fmt.Errorf("参数 %s 必须是布尔值，收到 %T", key, val)
		}
	case "integer":
		if !isIntegralPTCArg(val) {
			return fmt.Errorf("参数 %s 必须是整数，收到 %v", key, val)
		}
	case "number":
		switch val.(type) {
		case json.Number, int, int64, float64:
		default:
			return fmt.Errorf("参数 %s 必须是数字，收到 %T", key, val)
		}
	case "array":
		if _, ok := val.([]interface{}); !ok {
			return fmt.Errorf("参数 %s 必须是数组，收到 %T", key, val)
		}
	case "object":
		if _, ok := val.(map[string]interface{}); !ok {
			return fmt.Errorf("参数 %s 必须是对象，收到 %T", key, val)
		}
	}
	return nil
}

func isIntegralPTCArg(val interface{}) bool {
	switch n := val.(type) {
	case int, int64:
		return true
	case json.Number:
		_, err := n.Int64()
		return err == nil
	case float64:
		return n == math.Trunc(n)
	}
	return false
}

func stringSliceParam(params map[string]interface{}, key string) []string {
	raw, ok := params[key].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// loadToolSpec 声明取回入口本身。它必须 Hot 且不可被降级，
// 否则模型会连"怎么取回 schema"都得先取回。
func init() {
	toolspec.MustRegister(toolspec.Spec{
		Name:      "load_tool",
		Effect:    toolspec.EffectToolLoad,
		Frequency: toolspec.Hot,
		Serial:    true,
		Trunc:     toolspec.TruncProtected,
		Brief:     "取回 deferred 工具的完整参数声明",
		Display:   toolspec.DisplayCompact,
		Available: func(d *toolspec.Deps) (bool, string) {
			if !d.DeferSchemas || d.LoadTool == nil {
				return false, "deferred schema 未启用（[tools.deferred] enabled=false）"
			}
			return true, ""
		},
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			if d.LoadTool == nil {
				return nil, fmt.Errorf("load_tool 未绑定")
			}
			return d.LoadTool, nil
		},
	})
}
