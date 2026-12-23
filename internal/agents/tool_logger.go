package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"yagent/internal/logging"

	"log/slog"
)

// toolLogger is a separate logger for tool calls
var toolLogger *slog.Logger
var toolLogFile *os.File

// toolLoggerMu 保护 toolLogger / toolLogFile 全局变量与 ensureToolLogFile 的
// 重开逻辑。只读工具并发执行（toolbatch 游程组）后，多个 goroutine 会同时
// 调用 LogToolCall → ensureToolLogFile（读写全局变量，无锁时为数据竞争；
// 且"重开文件时 Close 旧句柄"与并发 WriteString 共享同一 *os.File 指针，
// 无锁时存在 close-while-write 逻辑竞态）。slog.TextHandler 本身并发安全，
// 锁只需覆盖全局变量检查/替换与文件写入路径。
var toolLoggerMu sync.Mutex

// closeToolLogFileLocked 关掉当前 tool log 句柄并清空引用。
// 调用方必须持有 toolLoggerMu。关闭失败（已关过）不改变状态：引用一样要清掉，
// 否则下一次写会打到已关闭的句柄上。
func closeToolLogFileLocked() {
	if toolLogFile != nil {
		_ = toolLogFile.Close()
		toolLogFile = nil
	}
}

// ensureToolLogFile checks if the current toolLogFile matches the task-aware path.
// If not (e.g., taskID changed), closes the old file and opens a new one.
// 调用方必须持有 toolLoggerMu。
func ensureToolLogFile() {
	currentPath := ""
	if toolLogFile != nil {
		currentPath = toolLogFile.Name()
	}

	taskID := logging.GetCurrentTaskID()
	logDir := logging.GetTaskLogDir(taskID)
	dateStr := time.Now().Format("2006-01-02")
	newPath := filepath.Join(logDir, fmt.Sprintf("tool-%s.log", dateStr))

	if currentPath != newPath {
		closeToolLogFileLocked()
		if err := os.MkdirAll(logDir, 0755); err != nil {
			slog.Warn("Failed to create tool log directory", "dir", logDir, "error", err)
			return
		}
		var fileErr error
		toolLogFile, fileErr = os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
		if fileErr != nil {
			slog.Warn("Failed to open tool log file", "file", newPath, "error", fileErr)
			toolLogFile = nil
			return
		}
		handler := slog.NewTextHandler(toolLogFile, &slog.HandlerOptions{
			Level: slog.LevelInfo,
		})
		toolLogger = slog.New(handler)
	}
}

// InitToolLogger initializes the tool logger in TUI mode.
// Creates the log directory if it doesn't exist.
// On file open failure, degrades gracefully using logging.GetFallbackWriter()
// which ensures TUI mode NEVER falls back to os.Stdout.
func InitToolLogger() error {
	toolLoggerMu.Lock()
	defer toolLoggerMu.Unlock()

	// 旧句柄先关再开：logToolCall 每次工具调用都会调本函数，不关就是每个工具调用
	// 泄漏一个 fd（症状是长任务跑到后面 open 失败，日志与工具回执一起哑掉）。
	closeToolLogFileLocked()

	logDir := logging.GetTaskLogDir(logging.GetCurrentTaskID())

	// Ensure log directory exists
	if err := os.MkdirAll(logDir, 0755); err != nil {
		slog.Warn("Failed to create tool log directory, using fallback writer",
			"dir", logDir, "error", err)
		handler := slog.NewTextHandler(logging.GetFallbackWriter(), &slog.HandlerOptions{
			Level: slog.LevelInfo,
		})
		toolLogger = slog.New(handler)
		return nil
	}

	dateStr := time.Now().Format("2006-01-02")
	logFileName := fmt.Sprintf("tool-%s.log", dateStr)
	logFilePath := filepath.Join(logDir, logFileName)

	var fileErr error
	toolLogFile, fileErr = os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if fileErr != nil {
		slog.Warn("Failed to open tool log file, using fallback writer",
			"file", logFilePath, "error", fileErr)
		// CRITICAL: Never fall back to os.Stdout in TUI mode.
		// Use logging.GetFallbackWriter() which returns discard or app log file in TUI mode.
		handler := slog.NewTextHandler(logging.GetFallbackWriter(), &slog.HandlerOptions{
			Level: slog.LevelInfo,
		})
		toolLogger = slog.New(handler)
		return nil
	}

	handler := slog.NewTextHandler(toolLogFile, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	toolLogger = slog.New(handler)
	return nil
}

// LogDelegateCall records a delegate tool call with timestamp, tool name, agent name,
// and full arguments. Designed for sub-agent delegation tracing.
// Each call opens the file, writes, syncs, and closes - making it fully self-contained
// and immune to global state issues.
func LogDelegateCall(toolName, agentName, argsJSON string) {
	taskID := logging.GetCurrentTaskID()
	logDir := logging.GetTaskLogDir(taskID)
	dateStr := time.Now().Format("2006-01-02")
	logFilePath := filepath.Join(logDir, fmt.Sprintf("delegate-%s.log", dateStr))

	// Ensure directory exists
	if err := os.MkdirAll(logDir, 0755); err != nil {
		slog.Warn("Failed to create delegate log directory", "dir", logDir, "error", err)
		return
	}

	// Open file (create if not exists, append mode)
	f, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if err != nil {
		slog.Warn("Failed to open delegate log file", "file", logFilePath, "error", err)
		return
	}
	defer f.Close()

	timestamp := time.Now().Format("2006-01-02 15:04:05")
	logEntry := fmt.Sprintf("[%s] tool=%s agent=%s args=%s\n",
		timestamp, toolName, agentName, argsJSON)

	if _, err := f.WriteString(logEntry); err != nil {
		slog.Error("Failed to write to delegate log file", "error", err)
		return
	}

	// Sync to ensure data is flushed to disk immediately
	if err := f.Sync(); err != nil {
		slog.Error("Failed to sync delegate log file", "error", err)
	}
}

// LogToolCall records a tool call with timestamp, tool name, agent name,
// arguments (JSON), result, error message, and duration.
// Format: [2025-01-15 10:30:45] tool=agent_exit agent=DirectorAgent duration=12ms args={"reason":"task completed"} result="" error=""
func LogToolCall(toolName, agentName, argsJSON, result, errMsg string, duration time.Duration) {
	toolLoggerMu.Lock()
	defer toolLoggerMu.Unlock()

	ensureToolLogFile()
	if toolLogger == nil {
		return
	}

	timestamp := time.Now().Format("2006-01-02 15:04:05")
	durationStr := formatDuration(duration)

	logEntry := fmt.Sprintf("[%s] tool=%s agent=%s duration=%s args=%s result=%s error=%s\n",
		timestamp, toolName, agentName, durationStr, argsJSON, result, errMsg)

	if _, err := toolLogFile.WriteString(logEntry); err != nil {
		slog.Error("Failed to write to tool log file", "error", err)
	}
}

// formatDuration formats a duration to a human-readable string.
// Returns milliseconds for durations < 1s, otherwise seconds.
func formatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.2fs", d.Seconds())
}
