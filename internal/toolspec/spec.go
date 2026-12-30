package toolspec

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

type Spec struct {
	Name   string
	Brief  string
	Effect Effect

	Frequency    Frequency
	Mutates      bool
	Serial       bool
	BlocksOnUser bool
	// Callers 声明谁可以调用这个工具；零值 CallerDirect = 只有模型直接调用，
	// 与 PTC 引入之前的全部既有工具语义完全一致（direct 工具面不看这个字段）。
	Callers Caller

	NeedsAuth  bool
	PathParams []string

	Trunc     TruncTier
	Display   DisplayMode
	ModelSlot string

	ResultPaths string

	// ResultBudgetExempt 声明该工具的结果不进"写入侧结果预算闸门"
	// （internal/agents/toolresult.Gate）。只给 read_artifact / read_note 这类分页读取器：
	// 它们本身就是取回全文的唯一入口，再截一刀只会得到一个"指向截断副本的另一个
	// artifact id"。与 Trunc（压缩层的截断优先级）是两回事 —— TruncProtected 说的是
	// "压缩时永不截断"，这里说的是"压根不进入预算闸门"。
	ResultBudgetExempt bool

	Audience []string

	Available func(*Deps) (bool, string)
	Describe  func(*Deps) string
	Inline    *Schema
	Build     func(*Deps) (ToolFunc, error)
}

func (s *Spec) IsReadOnly() bool { return !s.Mutates && !s.Serial }

// Programmatic 报告该工具是否允许被 PTC 脚本按名回调（Spec.Callers 含
// CallerProgrammatic 位）。零值 Callers → false，既有工具一个都不变。
func (s *Spec) Programmatic() bool { return s.Callers.Has(CallerProgrammatic) }

// Caller 声明一个工具可以被谁调用 —— PTC（Programmatic Tool Calling）的准入边界。
//
// 直接调用恒被允许（这是历史默认，没有分支要判）；这个类型只表达"额外允许被
// PTC 脚本回调"。所以零值 CallerDirect 等价于"仅直接调用"。
type Caller uint8

const (
	// CallerDirect 是零值：仅模型直接 tool_call 能调用它。
	CallerDirect Caller = 0
	// CallerProgrammatic 额外允许 PTC 脚本调用。数值上等于 CallerAll：
	// direct 是零值（恒允许），这个位只叠加"程序调用"。
	CallerProgrammatic Caller = 1 << 0
	// CallerAll 是"直接调用 + 程序调用"。
	CallerAll = CallerDirect | CallerProgrammatic
)

// Has 报告 c 是否声明了 want 里的任意一个调用方。
func (c Caller) Has(want Caller) bool { return c&want != 0 }

// String 只给日志与诊断用：direct 是零值，读出来的字符串必须把这一点讲明。
func (c Caller) String() string {
	if c.Has(CallerProgrammatic) {
		return "direct+programmatic"
	}
	return "direct"
}

func (s *Spec) tier(p Profile) Frequency { return p.resolveTier(s) }

var (
	registryMu sync.RWMutex
	registry   = map[string]*Spec{}
)

func Register(spec Spec) error {
	if spec.Name == "" {
		return fmt.Errorf("toolspec: Spec.Name is required")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if existing, ok := registry[spec.Name]; ok {
		return fmt.Errorf("toolspec: tool %q already registered (first from effect %v)",
			spec.Name, existing.Effect.Names())
	}
	cp := spec
	registry[spec.Name] = &cp
	return nil
}

func MustRegister(spec Spec) {
	if err := Register(spec); err != nil {
		panic(err)
	}
}

func Get(name string) (*Spec, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	s, ok := registry[name]
	return s, ok
}

func Specs() []*Spec {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]*Spec, 0, len(registry))
	for _, s := range registry {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func Names() []string {
	specs := Specs()
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}

func ResetRegistry() {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry = map[string]*Spec{}
}

type SkippedTool struct {
	Name   string
	Reason string
}

const maxBriefRunes = 40

// programmaticEligibility 报告 s 是否满足 PTC 回调资格里与"输出声明"无关的那几条。
// Validate 与 ValidateDynamic 共用这一份判据 —— 两份同形实现只有一边会漂。
// 每条以 "name: ..." 开头，与 Validate 的报告格式一致。
func programmaticEligibility(s *Spec) []string {
	label := s.Name
	if label == "" {
		label = "<unnamed>"
	}
	var problems []string
	if s.Mutates {
		problems = append(problems, fmt.Sprintf("%s: 声明了 CallerProgrammatic 但 Mutates=true —— 写类工具只允许直接调用", label))
	}
	if s.Serial {
		problems = append(problems, fmt.Sprintf("%s: 声明了 CallerProgrammatic 但 Serial=true —— 串行工具只允许直接调用", label))
	}
	if s.BlocksOnUser {
		problems = append(problems, fmt.Sprintf("%s: 声明了 CallerProgrammatic 但 BlocksOnUser=true —— 会卡在等用户的工具只允许直接调用", label))
	}
	if s.Effect.Has(programmaticForbiddenEffects) {
		problems = append(problems, fmt.Sprintf("%s: 声明了 CallerProgrammatic 但能力 %v 只允许直接调用",
			label, (s.Effect&programmaticForbiddenEffects).Names()))
	}
	return problems
}

func Validate() []string {
	var problems []string
	report := func(format string, args ...interface{}) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	for _, s := range Specs() {
		schema, hasSchema := GetSchema(s.Name)
		if !hasSchema {
			report("%s: 已注册但 schemas.json 里没有对应声明", s.Name)
		}

		if s.Effect == 0 {
			report("%s: Effect 未声明（零值）", s.Name)
		}
		if s.Build == nil {
			report("%s: Build 未提供，执行器无从构造", s.Name)
		}
		if s.Frequency == Cold && len([]rune(s.Brief)) == 0 {
			report("%s: Cold 档必须提供 Brief，否则 deferred 目录里无法呈现", s.Name)
		}
		if s.Brief != "" && len([]rune(s.Brief)) > maxBriefRunes {
			report("%s: Brief 长度 %d 超过上限 %d", s.Name, len([]rune(s.Brief)), maxBriefRunes)
		}

		if s.Effect.Has(writeEffects) && !s.Mutates {
			report("%s: 能力 %v 有副作用但 Mutates=false", s.Name, s.Effect.Names())
		}
		if s.Effect.Has(authEffects) && !s.NeedsAuth {
			report("%s: 能力 %v 需要用户授权但 NeedsAuth=false", s.Name, s.Effect.Names())
		}
		if s.NeedsAuth && len(s.PathParams) > 0 && hasSchema {
			for _, p := range s.PathParams {
				if !schema.HasProperty(p) {
					report("%s: PathParams 声明了 %q，但 schemas.json 的 properties 里没有", s.Name, p)
				}
			}
		}
		if s.BlocksOnUser && (!s.Serial || s.Frequency != Hot) {
			report("%s: BlocksOnUser 要求 Serial=true 且 Frequency=Hot", s.Name)
		}
		if s.Effect.Has(flowEffects) && s.Frequency != Hot {
			report("%s: 流程控制/元工具（%v）不允许 deferred，必须 Hot", s.Name, s.Effect.Names())
		}
		if s.Trunc == TruncProtected && s.Mutates {
			report("%s: TruncProtected 与 Mutates=true 冲突", s.Name)
		}
		if s.ResultBudgetExempt && s.Mutates {
			report("%s: ResultBudgetExempt 与 Mutates=true 冲突", s.Name)
		}
		if s.Programmatic() {
			for _, p := range programmaticEligibility(s) {
				problems = append(problems, p)
			}
			if hasSchema {
				out, ok := GetOutputSchema(s.Name)
				switch {
				case !ok:
					report("%s: 声明了 CallerProgrammatic 但 schemas.json 没有 output 声明 —— 脚本生成看不到返回结构，只能靠猜字段名", s.Name)
				case !jsonSchemaObject(out):
					report("%s: output 声明不是可用的 JSON Schema object（要求 type=object 且 properties 非空）", s.Name)
				}
			}
		}
	}

	for _, name := range SchemaNames() {
		if _, ok := Get(name); !ok {
			problems = append(problems, fmt.Sprintf("%s: schemas.json 有声明但未注册 Spec", name))
		}
	}
	sort.Strings(problems)
	return problems
}

var dynamicNamePattern = regexp.MustCompile(`^mcp__[A-Za-z0-9_-]{1,59}$`)

func ValidateDynamic(specs []*Spec) []string {
	var problems []string
	report := func(format string, args ...interface{}) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	for _, s := range specs {
		if s == nil {
			report("动态规格为 nil")
			continue
		}
		label := s.Name
		if label == "" {
			label = "<unnamed>"
		}
		if !dynamicNamePattern.MatchString(s.Name) {
			report("%s: 名字不合法（要求 mcp__ 前缀、[A-Za-z0-9_-]、总长 ≤ 64）", label)
		}
		if _, exists := Get(s.Name); s.Name != "" && exists {
			report("%s: 动态规格不得与静态工具同名", s.Name)
		}
		if s.Effect == 0 {
			report("%s: Effect 未声明（零值）", label)
		}
		if s.Build == nil {
			report("%s: Build 未提供，执行器无从构造", label)
		}
		if s.Inline == nil {
			report("%s: 动态规格必须自带 Inline schema（外部工具没有 schemas.json 兜底）", label)
		} else {
			if strings.TrimSpace(s.Inline.Description) == "" {
				report("%s: Inline.Description 为空，模型会拿到一个没有说明的工具", label)
			}
			if s.Inline.Parameters == nil {
				report("%s: Inline.Parameters 为空，等于声明一个无参工具", label)
			}
		}
		if s.Frequency == Cold && len([]rune(s.Brief)) == 0 {
			report("%s: Cold 档必须提供 Brief，否则 deferred 目录里无法呈现", label)
		}
		if s.Brief != "" && len([]rune(s.Brief)) > maxBriefRunes {
			report("%s: Brief 长度 %d 超过上限 %d", label, len([]rune(s.Brief)), maxBriefRunes)
		}
		if s.Effect.Has(writeEffects) && !s.Mutates {
			report("%s: 能力 %v 有副作用但 Mutates=false", label, s.Effect.Names())
		}
		if s.Effect.Has(authEffects) && !s.NeedsAuth {
			report("%s: 能力 %v 需要用户授权但 NeedsAuth=false", label, s.Effect.Names())
		}
		if s.Trunc == TruncProtected && s.Mutates {
			report("%s: TruncProtected 与 Mutates=true 冲突", label)
		}
		if s.Programmatic() {
			problems = append(problems, programmaticEligibility(s)...)
			if s.Inline == nil || !jsonSchemaObject(s.Inline.Output) {
				report("%s: 声明了 CallerProgrammatic 但没有可用的 Inline.Output（要求 type=object 且 properties 非空）", label)
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func ValidateProfile(p Profile) []string {
	specs := Match(p, p.testDeps())
	var problems []string
	if len(specs) == 0 {
		problems = append(problems, fmt.Sprintf("profile %q 匹配到 0 个工具", p.Agent))
	}
	if p.RequiresExit {
		found := false
		for _, s := range specs {
			if s.Name == ExitToolName {
				found = true
				break
			}
		}
		if !found {
			problems = append(problems, fmt.Sprintf("profile %q 要求 %s，但被 Grant/Deny 排除", p.Agent, ExitToolName))
		}
	}
	for _, name := range append(append([]string(nil), p.Promote...), p.Demote...) {
		if _, ok := Get(name); !ok {
			problems = append(problems, fmt.Sprintf("profile %q 调档了未注册的工具 %q", p.Agent, name))
		}
	}
	if dup := duplicated(append(append([]string(nil), p.Promote...), p.Demote...)); dup != "" {
		problems = append(problems, fmt.Sprintf("profile %q 同时/重复调档了 %q", p.Agent, dup))
	}
	return problems
}

const ExitToolName = "agent_exit"

const (
	ResultPathsJSON    = ""
	ResultPathsBare    = "bare"
	ResultPathsRipgrep = "rg"
)

func ResultPathsOf(name string) string {
	s, ok := Get(name)
	if !ok {
		return ResultPathsJSON
	}
	return s.ResultPaths
}

func duplicated(xs []string) string {
	seen := map[string]bool{}
	for _, x := range xs {
		if seen[x] {
			return x
		}
		seen[x] = true
	}
	return ""
}

func (p Profile) EffectSummary() string {
	var b strings.Builder
	b.WriteString("grant=[")
	b.WriteString(strings.Join(p.Grant.Names(), ","))
	b.WriteString("] deny=[")
	b.WriteString(strings.Join(p.Deny.Names(), ","))
	b.WriteString("]")
	return b.String()
}
