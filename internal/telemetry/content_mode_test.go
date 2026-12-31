package telemetry

import (
	"sync"
	"testing"
)

// TestParseContentMode 钉住三态解析口径：trim + 小写后命中才算合法，
// 其余（空串 / 拼错 / 相邻写法）一律 (0, false) 让调用方按「没写」处理。
func TestParseContentMode(t *testing.T) {
	valid := []struct {
		in   string
		want ContentMode
	}{
		{"off", ContentOff},
		{"ref", ContentRef},
		{"full", ContentFull},
		{"  FULL  ", ContentFull},
		{"Ref", ContentRef},
		{"\toff\n", ContentOff},
	}
	for _, tc := range valid {
		got, ok := ParseContentMode(tc.in)
		if !ok || got != tc.want {
			t.Errorf("ParseContentMode(%q) = (%v, %v), want (%v, true)", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{"", "   ", "none", "fulltext", "ON", "true", "1"}
	for _, in := range invalid {
		if got, ok := ParseContentMode(in); ok {
			t.Errorf("ParseContentMode(%q) = (%v, true), want (_, false)", in, got)
		}
	}
}

// TestContentModeOverride 覆盖运行期 override 的优先级与回落：
// override > env > 默认 off；Reset 后回落到 env / 默认档。
func TestContentModeOverride(t *testing.T) {
	t.Cleanup(ResetContentMode)
	t.Setenv("YAGENT_TELEMETRY", "off")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(t.Context()) })

	// env=off / 默认 off：两者都落到 off（-1 哨兵不能把 off 当成「已覆盖」）。
	ResetContentMode()
	if got := ContentModeValue(); got != ContentOff {
		t.Fatalf("env off 时 ContentModeValue() = %v, want off", got)
	}

	// SetContentMode 覆盖 env / state。
	SetContentMode(ContentFull)
	if got := ContentModeValue(); got != ContentFull {
		t.Fatalf("SetContentMode(full) 后 ContentModeValue() = %v, want full", got)
	}
	SetContentMode(ContentRef)
	if got := ContentModeValue(); got != ContentRef {
		t.Fatalf("SetContentMode(ref) 后 ContentModeValue() = %v, want ref", got)
	}
	// 显式覆盖 off 也必须生效（0 与「未覆盖」靠 -1 哨兵区分）。
	SetContentMode(ContentOff)
	if got := ContentModeValue(); got != ContentOff {
		t.Fatalf("SetContentMode(off) 后 ContentModeValue() = %v, want off", got)
	}

	// 回落：Reset 后重新读 env。
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "ref")
	SetContentMode(ContentFull)
	if got := ContentModeValue(); got != ContentFull {
		t.Fatalf("env ref + override full 时 ContentModeValue() = %v, want full（override 优先）", got)
	}
	ResetContentMode()
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init env ref: %v", err)
	}
	if got := ContentModeValue(); got != ContentRef {
		t.Fatalf("Reset 后 ContentModeValue() = %v, want ref（回落 env）", got)
	}

	// 再 Reset 一次 + env 置空 → 回落默认 off。
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "")
	ResetContentMode()
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init default: %v", err)
	}
	if got := ContentModeValue(); got != ContentOff {
		t.Fatalf("Reset 后 ContentModeValue() = %v, want off（回落默认）", got)
	}
}

// TestContentModeConcurrent 并发读写 ContentModeValue / SetContentMode（配合 -race 跑）：
// 写入点每次调用都在求值，切换时绝不能数据竞争或 panic。
func TestContentModeConcurrent(t *testing.T) {
	t.Cleanup(ResetContentMode)
	t.Setenv("YAGENT_TELEMETRY", "off")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(t.Context()) })

	modes := []ContentMode{ContentOff, ContentRef, ContentFull}
	var wg sync.WaitGroup
	// 写者：不停切换三态。
	for _, m := range modes {
		wg.Add(1)
		go func(m ContentMode) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				SetContentMode(m)
			}
		}(m)
	}
	// 读者：并发求值，只检查取到的值始终是三态之一。
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				switch got := ContentModeValue(); got {
				case ContentOff, ContentRef, ContentFull:
				default:
					t.Errorf("ContentModeValue() = %v, 不在三态内", got)
					return
				}
			}
		}()
	}
	// 复位者：与写者交错，验证 -1 哨兵路径也是并发安全的。
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			ResetContentMode()
		}
	}()
	wg.Wait()
}
