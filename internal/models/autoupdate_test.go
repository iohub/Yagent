package models

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/supervise"
)

// autoUpdateTaskName 与 StartAutoUpdate 里 supervise 租约的名字保持一致。
const autoUpdateTaskName = "models/auto-update"

// writeCatalog 落一份本地目录，mtime 非零时用 Chtimes 设成给定时间。
func writeCatalog(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatalf("chtimes %s: %v", path, err)
		}
	}
}

// catalogServer 起一个固定状态码与 body 的假目录服务端，并统计请求次数。
func catalogServer(t *testing.T, status int, body string) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// waitFor 在 timeout 内轮询 cond，超时即让测试失败。
func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s（等待 %s 超时）", msg, timeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUpdateIfStale_FreshFileSkipsDownload(t *testing.T) {
	t.Cleanup(resetCatalog)
	path := filepath.Join(t.TempDir(), "models.json")
	writeCatalog(t, path, fixtureCatalog, time.Now())
	srv, hits := catalogServer(t, http.StatusOK, fixtureCatalog)

	updated, err := UpdateIfStale(context.Background(), path, srv.URL, false, time.Now())
	if err != nil {
		t.Fatalf("UpdateIfStale() error = %v, want nil", err)
	}
	if updated {
		t.Error("UpdateIfStale() updated = true, want false（mtime 新鲜不该更新）")
	}
	if n := atomic.LoadInt32(hits); n != 0 {
		t.Errorf("server hits = %d, want 0（新鲜文件不得联网）", n)
	}
}

func TestUpdateIfStale_StaleFileDownloadsAndReloads(t *testing.T) {
	t.Cleanup(resetCatalog)
	path := filepath.Join(t.TempDir(), "models.json")
	writeCatalog(t, path, `{"old/legacy-alpha": {"limit": {"context": 4096}}}`,
		time.Now().Add(-AutoUpdateInterval-time.Hour))
	const fresh = `{"fresh/brand-new": {"limit": {"context": 131072}}}`
	srv, hits := catalogServer(t, http.StatusOK, fresh)

	updated, err := UpdateIfStale(context.Background(), path, srv.URL, false, time.Now())
	if err != nil {
		t.Fatalf("UpdateIfStale() error = %v, want nil", err)
	}
	if !updated {
		t.Error("UpdateIfStale() updated = false, want true（mtime 已过期）")
	}
	if n := atomic.LoadInt32(hits); n != 1 {
		t.Errorf("server hits = %d, want 1", n)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(data) != fresh {
		t.Errorf("落盘内容 = %q, want 下载的目录", string(data))
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("落盘权限 = %o, want 0600", perm)
	}
	if got := ContextWindow("fresh/brand-new"); got != 131072 {
		t.Errorf("ContextWindow(fresh/brand-new) = %d, want 131072（热重载未生效）", got)
	}
	if got := ContextWindow("old/legacy-alpha"); got != 0 {
		t.Errorf("ContextWindow(old/legacy-alpha) = %d, want 0（旧索引应被整体替换）", got)
	}
}

func TestUpdateIfStale_MissingFileDownloads(t *testing.T) {
	t.Cleanup(resetCatalog)
	path := filepath.Join(t.TempDir(), "models.json")
	const fresh = `{"new/model": {"limit": {"context": 65536}}}`
	srv, _ := catalogServer(t, http.StatusOK, fresh)

	updated, err := UpdateIfStale(context.Background(), path, srv.URL, false, time.Now())
	if err != nil || !updated {
		t.Fatalf("UpdateIfStale() = (%v, %v), want (true, nil)", updated, err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Errorf("本地文件未创建: %v", statErr)
	}
	if got := ContextWindow("new/model"); got != 65536 {
		t.Errorf("ContextWindow(new/model) = %d, want 65536", got)
	}
}

func TestUpdateIfStale_Non200KeepsExistingFile(t *testing.T) {
	t.Cleanup(resetCatalog)
	path := filepath.Join(t.TempDir(), "models.json")
	const local = `{"local/model": {"limit": {"context": 8192}}}`
	writeCatalog(t, path, local, time.Now().Add(-AutoUpdateInterval-time.Hour))
	srv, _ := catalogServer(t, http.StatusInternalServerError, `{"boom/model": {"limit": {"context": 1}}}`)

	updated, err := UpdateIfStale(context.Background(), path, srv.URL, false, time.Now())
	if err == nil {
		t.Error("UpdateIfStale() error = nil, want 非 200 失败")
	}
	if updated {
		t.Error("UpdateIfStale() updated = true, want false")
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read %s: %v", path, readErr)
	}
	if string(data) != local {
		t.Errorf("非 200 时原文件被改写: %q", string(data))
	}
}

func TestUpdateIfStale_InvalidBodyKeepsExistingFile(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"非法 JSON", `{not json`},
		{"空对象", `{}`},
		{"JSON null", `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(resetCatalog)
			path := filepath.Join(t.TempDir(), "models.json")
			const local = `{"local/model": {"limit": {"context": 8192}}}`
			writeCatalog(t, path, local, time.Now().Add(-AutoUpdateInterval-time.Hour))
			srv, _ := catalogServer(t, http.StatusOK, tc.body)

			updated, err := UpdateIfStale(context.Background(), path, srv.URL, false, time.Now())
			if err == nil {
				t.Error("UpdateIfStale() error = nil, want 校验失败")
			}
			if updated {
				t.Error("UpdateIfStale() updated = true, want false")
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatalf("read %s: %v", path, readErr)
			}
			if string(data) != local {
				t.Errorf("无效目录被写盘: %q", string(data))
			}
		})
	}
}

func TestUpdateIfStale_ForceRefreshesFreshFile(t *testing.T) {
	t.Cleanup(resetCatalog)
	path := filepath.Join(t.TempDir(), "models.json")
	writeCatalog(t, path, `{"old/legacy-alpha": {"limit": {"context": 4096}}}`, time.Now())
	const fresh = `{"forced/brand-new": {"limit": {"context": 32768}}}`
	srv, hits := catalogServer(t, http.StatusOK, fresh)

	updated, err := UpdateIfStale(context.Background(), path, srv.URL, true, time.Now())
	if err != nil || !updated {
		t.Fatalf("UpdateIfStale(force) = (%v, %v), want (true, nil)", updated, err)
	}
	if n := atomic.LoadInt32(hits); n != 1 {
		t.Errorf("server hits = %d, want 1（force 必须绕过 mtime 新鲜判断）", n)
	}
	if got := ContextWindow("forced/brand-new"); got != 32768 {
		t.Errorf("ContextWindow(forced/brand-new) = %d, want 32768", got)
	}
}

func TestUpdateIfStale_OversizeBodyRejected(t *testing.T) {
	t.Cleanup(resetCatalog)
	old := maxAutoUpdateBytes
	maxAutoUpdateBytes = 16
	t.Cleanup(func() { maxAutoUpdateBytes = old })

	const body = `{"big/model": {"limit": {"context": 1}}}`
	if len(body) <= int(maxAutoUpdateBytes) {
		t.Fatalf("fixture 长度 %d 未超过上限 %d", len(body), maxAutoUpdateBytes)
	}
	path := filepath.Join(t.TempDir(), "models.json")
	srv, _ := catalogServer(t, http.StatusOK, body)

	updated, err := UpdateIfStale(context.Background(), path, srv.URL, false, time.Now())
	if err == nil {
		t.Error("UpdateIfStale() error = nil, want 超限失败")
	}
	if updated {
		t.Error("UpdateIfStale() updated = true, want false")
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("超限响应不应落盘, stat err = %v", statErr)
	}
}

func TestUpdateIfStale_CanceledContextFails(t *testing.T) {
	t.Cleanup(resetCatalog)
	path := filepath.Join(t.TempDir(), "models.json")
	srv, _ := catalogServer(t, http.StatusOK, fixtureCatalog)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	updated, err := UpdateIfStale(ctx, path, srv.URL, false, time.Now())
	if err == nil {
		t.Error("UpdateIfStale() error = nil, want ctx 已取消失败")
	}
	if updated {
		t.Error("UpdateIfStale() updated = true, want false")
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("取消后不应落盘, stat err = %v", statErr)
	}
}

func TestStartAutoUpdate_EmptyPathIsNoop(t *testing.T) {
	t.Cleanup(resetCatalog)
	// 空 path 必须直接返回：不起任务、不 panic、不联网。
	StartAutoUpdate("", "http://127.0.0.1:1/unused", true)
	for _, lease := range supervise.Root().Pending() {
		if lease.Name == autoUpdateTaskName {
			t.Errorf("空 path 仍起了后台任务: %s", lease.String())
		}
	}
}

func TestStartAutoUpdate_DownloadsInBackground(t *testing.T) {
	t.Cleanup(resetCatalog)
	path := filepath.Join(t.TempDir(), "models.json")
	const fresh = `{"bg/model": {"limit": {"context": 16384}}}`
	srv, _ := catalogServer(t, http.StatusOK, fresh)

	StartAutoUpdate(path, srv.URL, false)

	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(path)
		return err == nil
	}, "后台任务未写出本地目录")
	waitFor(t, 5*time.Second, func() bool {
		return len(supervise.Root().Pending()) == 0
	}, "后台任务未退出（应是一次性任务）")
	if got := ContextWindow("bg/model"); got != 16384 {
		t.Errorf("ContextWindow(bg/model) = %d, want 16384（后台热重载未生效）", got)
	}
}
