package models

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"yagent/internal/supervise"
	"yagent/internal/util"
)

const (
	// DefaultAutoUpdateURL 是模型目录按周自动更新的下载地址。
	DefaultAutoUpdateURL = "https://models.dev/models.json?type=all"

	// AutoUpdateInterval 是本地副本的保鲜期：mtime 距现在不足一周时启动不联网，
	// 缺失或超过一周才在后台重新下载。
	AutoUpdateInterval = 7 * 24 * time.Hour

	// autoUpdateTimeout 是单次下载（连接 + 读完 body）的总超时。
	autoUpdateTimeout = 30 * time.Second
)

// maxAutoUpdateBytes 是 body 大小上限（32MB，真实目录约 1MB），超限判为异常响应
// 不写盘。是变量而非常量，只为测试能把它调小来触发超限分支。
var maxAutoUpdateBytes int64 = 32 << 20

// StartAutoUpdate 起一次性后台任务：本地目录缺失、mtime 超过 AutoUpdateInterval
// 或 force 为真时，从 url 下载、校验、原子写入 path 并热重载全局索引。
//
// path 为空（拿不到 home 目录）时 no-op；url 为空时用 DefaultAutoUpdateURL。
// 失败只 slog.Warn —— 更新是尽力而为的增强，现有文件与已加载的索引必须原样保留。
// 走 supervise.Root().Go 而不是裸 go：具名 + recover，且是一次性任务（不是常驻
// ticker），进程退出时 Drain 能等到它。
func StartAutoUpdate(path, url string, force bool) {
	if path == "" {
		return
	}
	if url == "" {
		url = DefaultAutoUpdateURL
	}
	supervise.Root().Go("models/auto-update", func(ctx context.Context) {
		if _, err := UpdateIfStale(ctx, path, url, force, time.Now()); err != nil {
			slog.Warn("Model catalog auto-update failed, keeping current catalog",
				"path", path, "url", url, "error", err)
		}
	})
}

// UpdateIfStale 是自动更新的核心：force 为假且本地文件存在、mtime 距 now 不足
// AutoUpdateInterval 时直接返回 (false, nil)，不联网；否则 GET url，校验通过后
// 原子写入 path 并 LoadFile 热重载索引，返回 (true, nil)。
//
// 任何一步失败都不写盘、不动现有文件与索引，错误交给调用方记日志。
func UpdateIfStale(ctx context.Context, path, url string, force bool, now time.Time) (bool, error) {
	if !force {
		if st, err := os.Stat(path); err == nil && now.Sub(st.ModTime()) < AutoUpdateInterval {
			return false, nil
		}
	}

	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Errorf("build request %s: %w", url, err)
	}
	client := &http.Client{Timeout: autoUpdateTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("download %s: unexpected status %s", url, resp.Status)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAutoUpdateBytes+1))
	if err != nil {
		return false, fmt.Errorf("download %s: read body: %w", url, err)
	}
	if int64(len(data)) > maxAutoUpdateBytes {
		return false, fmt.Errorf("download %s: body exceeds %d bytes", url, maxAutoUpdateBytes)
	}
	if err := ValidateBytes(data); err != nil {
		return false, fmt.Errorf("validate downloaded catalog: %w", err)
	}

	if err := util.AtomicWrite(path, data, util.AtomicWriteOptions{
		DirPerm:   0o755,
		FilePerm:  0o600,
		TmpSuffix: ".tmp",
		Label:     "models.json",
	}); err != nil {
		return false, err
	}
	if err := LoadFile(path); err != nil {
		// ValidateBytes 已通过，正常不会失败；真失败了也按失败上报（索引保持旧值）。
		return true, fmt.Errorf("reload %s: %w", path, err)
	}
	slog.Info("Model catalog updated",
		"path", path, "url", url, "bytes", len(data),
		"elapsed", time.Since(start).Round(time.Millisecond))
	return true, nil
}
