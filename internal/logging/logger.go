package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"yagent/internal/telemetry"
)

// Mode represents the application's runtime mode.
type Mode string

const (
	ModeTUI  Mode = "tui"
	ModeHTTP Mode = "http"
)

var (
	currentMode  Mode
	logDir       string
	appLogFile   *os.File
	appLogWriter io.Writer
	initialized  bool
	mu           sync.Mutex
	// taskID 管理变量，带 RWMutex 保护
	currentTaskID string
	taskMu        sync.RWMutex
)

// syncedWriter wraps an io.Writer with a mutex for concurrent safety.
type syncedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (sw *syncedWriter) Write(p []byte) (n int, err error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.w.Write(p)
}

// traceHandler 是 slog.Handler 的装饰器：每条**带 ctx** 的日志自动多两个字段
// trace_id / span_id（设计文档 §7 #10）。它是"兜底"而不是唯一来源 —— 没改成
// slog.*Context 的老日志照样能打，只是没有 trace 字段（record 与从前逐字节一致）。
//
// 为什么必须装饰 handler 而不是改调用点逐个加字段：一份 trace 要有用就得每条日志都带，
// 靠自觉迟早漏。ctx 上没有 span（遥测 off / 未初始化 / 测试里的裸 context.Background()）
// 时 TraceID 返回空串 → 一个字段都不加，行为与未套这一层完全相同。
type traceHandler struct{ slog.Handler }

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if tid := telemetry.TraceID(ctx); tid != "" {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", tid))
		if sid := telemetry.SpanID(ctx); sid != "" {
			r.AddAttrs(slog.String("span_id", sid))
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{h.Handler.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{h.Handler.WithGroup(name)}
}

// newTraceTextHandler 把 traceHandler 套在 text handler 外面 —— 装配点只有 Init 的三处，
// 一律走它，避免"某个 mode 忘了套"（那会让该模式下所有日志静默丢 trace）。
func newTraceTextHandler(w io.Writer, opts *slog.HandlerOptions) slog.Handler {
	return traceHandler{slog.NewTextHandler(w, opts)}
}

// Init initializes the global logging system based on the application mode.
// Must be called from main() after mode detection, before any meaningful work.
func Init(mode Mode) error {
	mu.Lock()
	defer mu.Unlock()

	currentMode = mode
	logDir = getLogDir()

	// Ensure log directory exists
	if err := os.MkdirAll(logDir, 0755); err != nil {
		setupFallbackHandler(mode, fmt.Errorf("create log dir: %w", err))
		return fmt.Errorf("logging: failed to create log directory %s: %w", logDir, err)
	}

	// Open app log file
	logFile, err := openLogFile(logDir, "app")
	if err != nil {
		setupFallbackHandler(mode, fmt.Errorf("open log file: %w", err))
		return fmt.Errorf("logging: failed to open app log file: %w", err)
	}
	appLogFile = logFile
	appLogWriter = &syncedWriter{w: logFile}

	// Determine log level (configurable via env var for debugging)
	level := parseLogLevel()

	opts := &slog.HandlerOptions{Level: level}

	switch mode {
	case ModeTUI:
		// TUI mode: ONLY file output — never stdout/stderr
		slog.SetDefault(slog.New(newTraceTextHandler(appLogWriter, opts)))
	case ModeHTTP:
		// HTTP mode: stderr + file (stderr for operational visibility, file for persistence)
		multiWriter := &syncedWriter{w: io.MultiWriter(os.Stderr, appLogFile)}
		slog.SetDefault(slog.New(newTraceTextHandler(multiWriter, opts)))
	default:
		// Unknown mode: safe default — file only
		slog.SetDefault(slog.New(newTraceTextHandler(appLogWriter, opts)))
	}

	initialized = true
	slog.Info("logging initialized", "mode", mode, "log_dir", logDir)

	return nil
}

// setupFallbackHandler sets a safe handler when file logging fails.
// In TUI mode: io.Discard (never corrupt terminal).
// In HTTP mode: os.Stderr (still visible to operator).
func setupFallbackHandler(mode Mode, cause error) {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	switch mode {
	case ModeTUI:
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, opts)))
	case ModeHTTP:
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, opts)))
	default:
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, opts)))
	}
	// Use the newly set default logger to log the error
	slog.Error("logging fallback activated", "mode", mode, "cause", cause.Error())
}

// parseLogLevel reads YAGENT_LOG_LEVEL env var.
// Defaults to slog.LevelInfo for more verbose logging.
func parseLogLevel() slog.Level {
	envLevel := os.Getenv("YAGENT_LOG_LEVEL")
	switch envLevel {
	case "DEBUG":
		return slog.LevelDebug
	case "INFO":
		return slog.LevelInfo
	case "WARN":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// getLogDir returns the log directory path.
func getLogDir() string {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "yagent", "logs")
	}
	return filepath.Join(homeDir, ".yagent", "logs")
}

// openLogFile opens or creates a date-stamped log file.
func openLogFile(dir, prefix string) (*os.File, error) {
	filename := fmt.Sprintf("%s-%s.log", prefix, time.Now().Format("2006-01-02"))
	path := filepath.Join(dir, filename)
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
}

// Close flushes and closes log file resources. Call in defer from main().
func Close() {
	mu.Lock()
	defer mu.Unlock()
	if appLogFile != nil {
		appLogFile.Close()
		appLogFile = nil
		appLogWriter = nil
	}
}

// GetLogDir returns the current log directory path.
// Used by other packages (tool_logger, llm) for path consistency.
func GetLogDir() string {
	mu.Lock()
	defer mu.Unlock()
	if logDir != "" {
		return logDir
	}
	return getLogDir()
}

// GetTaskLogDir returns the task-specific log directory path.
// Format: ~/.yagent/logs/{taskID}/
// If taskID is empty, returns the global log directory.
func GetTaskLogDir(taskID string) string {
	if taskID == "" {
		return GetLogDir()
	}
	return filepath.Join(GetLogDir(), taskID)
}

// SetCurrentTaskID sets the current taskID for log file routing.
// If taskID is non-empty, creates the task-specific log directory.
// If taskID is empty, clears the current taskID (logs go to default directory).
// Thread-safe via RWMutex.
func SetCurrentTaskID(taskID string) {
	taskMu.Lock()
	defer taskMu.Unlock()

	// If setting a new taskID, ensure the directory exists
	if taskID != "" {
		dir := filepath.Join(GetLogDir(), taskID)
		if err := os.MkdirAll(dir, 0755); err != nil {
			slog.Warn("Failed to create task log directory",
				"task_id", taskID, "dir", dir, "error", err)
		}
	}

	currentTaskID = taskID
	slog.Debug("Current taskID set", "task_id", taskID)
}

// GetCurrentTaskID returns the current taskID.
func GetCurrentTaskID() string {
	taskMu.RLock()
	defer taskMu.RUnlock()
	return currentTaskID
}

// GetFallbackWriter returns a safe io.Writer for fallback scenarios.
// TUI mode: app log file (or io.Discard if not initialized).
// HTTP mode: os.Stderr.
// Used by tool_logger.go when its own file open fails.
func GetFallbackWriter() io.Writer {
	mu.Lock()
	defer mu.Unlock()
	switch currentMode {
	case ModeTUI:
		if appLogWriter != nil {
			return appLogWriter
		}
		return io.Discard
	case ModeHTTP:
		return os.Stderr
	default:
		if appLogWriter != nil {
			return appLogWriter
		}
		return io.Discard
	}
}
