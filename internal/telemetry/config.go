package telemetry

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ContentMode 控制 Opt-In 内容属性（输入/输出消息正文、系统提示词、工具定义、
// 工具调用参数与结果）的采集级别（设计文档 §9）。
//
// 默认值自「agx 直读 trace」起是 **ContentFull**（环境变量显式写 off / ref 仍可降级）：
// 默认 off 时 span 上没有任何正文字段，agx 这类 GenAI 渲染器打开 trace 只能看到空步。
type ContentMode int

const (
	// ContentOff：不采任何内容属性（YAGENT_TELEMETRY_CONTENT=off 显式开启这条隐私口径）。
	ContentOff ContentMode = iota
	// ContentRef 只写内容在 artifact store 里的引用 ID（*_ref 属性）。
	ContentRef
	// ContentFull 内联正文（默认值：正文直接落在 span 属性上）。
	ContentFull
)

// String 返回 env 里对应的写法（off / ref / full）。
func (m ContentMode) String() string {
	switch m {
	case ContentRef:
		return "ref"
	case ContentFull:
		return "full"
	default:
		return "off"
	}
}

// Config 是 Init 的显式配置；**零值字段回落到环境变量默认**。
type Config struct {
	// Mode: off | local | otlp。"" → YAGENT_TELEMETRY，默认 local。
	// off = 所有 tracer/meter 变 no-op（零分配、零 goroutine）；
	// local = 只写本地 JSONL；otlp = 本地 + 导出（OTLP exporter 属 P2，本次等同 local）。
	Mode string
	// Dir 是 jsonl 根目录。"" → YAGENT_TELEMETRY_DIR，再默认 ~/.yagent/data/traces。
	Dir string
	// RetentionDays 是 jsonl 保留天数。<=0 → YAGENT_TELEMETRY_RETENTION_DAYS，再默认 7。
	RetentionDays int
	// Content 是内容采集级别。零值（ContentOff）→ YAGENT_TELEMETRY_CONTENT，默认 full
	// （显式写 off / ref 才降级；见 ContentMode 的注释）。
	Content ContentMode
}

const (
	envMode          = "YAGENT_TELEMETRY"
	envDir           = "YAGENT_TELEMETRY_DIR"
	envRetentionDays = "YAGENT_TELEMETRY_RETENTION_DAYS"
	envContent       = "YAGENT_TELEMETRY_CONTENT"
)

// runtimeState 是当前生效的遥测装配（不可变快照，替换用 atomic.Pointer）。
type runtimeState struct {
	mode    string // "off" | "local" | "otlp"
	content ContentMode
	store   *store // off 模式为 nil
}

var (
	global atomic.Pointer[runtimeState]
	initMu sync.Mutex
)

// resolveConfig 把 Config 的零值字段逐项回落到环境变量默认。
func resolveConfig(cfg Config) (mode, dir string, retentionDays int, content ContentMode) {
	mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(os.Getenv(envMode)))
	}
	if mode == "" {
		mode = "local"
	}
	switch mode {
	case "off":
		// 保持 off
	case "local":
		// 保持 local
	case "otlp":
		// TODO(P2): OTLP exporter 未实现（设计文档 §10 P2，自有 protobuf 编码、不引 OTel Go SDK）。
		// 本次 otlp 等同 local 处理：只写本地 JSONL。
	default:
		mode = "local"
	}

	dir = strings.TrimSpace(cfg.Dir)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv(envDir))
	}
	if dir == "" {
		dir = defaultTracesDir()
	}

	retentionDays = cfg.RetentionDays
	if retentionDays <= 0 {
		retentionDays = envInt(envRetentionDays, defaultRetentionDays)
	}
	if retentionDays <= 0 {
		retentionDays = defaultRetentionDays
	}

	content = cfg.Content
	if content == ContentOff {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(envContent))) {
		case "off":
			content = ContentOff
		case "ref":
			content = ContentRef
		case "full":
			content = ContentFull
		default:
			// 默认 full：正文要落进 span，agx（agx-tui）这类按 GenAI 属性渲染的查看器才看得见
			// 对话与工具参数/结果 —— 默认 off 时用户打开 trace 只能看到一堆空步。
			// 只要显式写 YAGENT_TELEMETRY_CONTENT=off（或 ref）就能把正文关掉/降级成引用。
			content = ContentFull
		}
	}
	return mode, dir, retentionDays, content
}

// defaultTracesDir 是默认 jsonl 根目录 ~/.yagent/data/traces（与 ~/.yagent/logs 同级约定）。
func defaultTracesDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".yagent", "data", "traces")
	}
	return filepath.Join(os.TempDir(), "yagent", "data", "traces")
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

// buildState 按 cfg 装配一个可用的 runtimeState（必要时新建并启动 store）。
func buildState(cfg Config) (*runtimeState, error) {
	mode, dir, retentionDays, content := resolveConfig(cfg)
	if mode == "off" {
		return &runtimeState{mode: mode, content: content}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("telemetry: create dir %s: %w", dir, err)
	}
	// 保留期清扫在启动时做一次（§9）。
	cleanOldFiles(dir, retentionDays)
	st := newStore(dir)
	st.start()
	return &runtimeState{mode: mode, content: content, store: st}, nil
}

// currentState 惰性初始化：首次使用读 env、起后台 goroutine（off 模式不起）。
func currentState() *runtimeState {
	if st := global.Load(); st != nil {
		return st
	}
	initMu.Lock()
	defer initMu.Unlock()
	if st := global.Load(); st != nil {
		return st
	}
	st, err := buildState(Config{})
	if err != nil {
		// 连目录都建不起来：退化为 off，永不 panic、永不阻塞业务。
		st = &runtimeState{mode: "off", content: ContentOff}
	}
	global.Store(st)
	return st
}

// Init 显式（可重入）初始化遥测：重建 store，旧的 flush 后停掉。
//
// 测试用它把 Dir 指到 t.TempDir()；app 装配可用它在启动期一次性配置。
// 可重复调用；off 模式下不启动任何 goroutine。
func Init(cfg Config) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("telemetry: init panicked (recovered)")
		}
	}()
	initMu.Lock()
	defer initMu.Unlock()

	old := global.Load()
	st, berr := buildState(cfg)
	if berr != nil {
		_, _, _, content := resolveConfig(cfg)
		global.Store(&runtimeState{mode: "off", content: content})
		shutdownStore(old)
		return berr
	}
	// 先切到新状态，再停旧 store —— 并发写入立刻落到新 store 上。
	global.Store(st)
	shutdownStore(old)
	return nil
}

// shutdownStore 停掉旧 store（最多等 5s，避免 Init 被卡住）。
func shutdownStore(st *runtimeState) {
	if st == nil || st.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = st.store.shutdown(ctx)
}

// Enabled 报告遥测当前是否生效（off 模式或已 Shutdown → false）。
// 不会触发惰性初始化（不在这里起 goroutine）。
func Enabled() (on bool) {
	defer func() {
		if recover() != nil {
			on = false
		}
	}()
	if st := global.Load(); st != nil {
		return st.store != nil && !st.store.closed.Load()
	}
	mode, _, _, _ := resolveConfig(Config{})
	return mode != "off"
}

// ContentModeValue 返回生效的内容采集级别（未初始化时读 env 默认）。
func ContentModeValue() (m ContentMode) {
	defer func() {
		if recover() != nil {
			m = ContentOff
		}
	}()
	if st := global.Load(); st != nil {
		return st.content
	}
	_, _, _, content := resolveConfig(Config{})
	return content
}
