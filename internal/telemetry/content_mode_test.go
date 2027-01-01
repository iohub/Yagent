package telemetry

import (
	"sync"
	"testing"
)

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

func TestContentModeOverride(t *testing.T) {
	t.Cleanup(ResetContentMode)
	t.Setenv("YAGENT_TELEMETRY", "off")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(t.Context()) })

	ResetContentMode()
	if got := ContentModeValue(); got != ContentOff {
		t.Fatalf("env off 时 ContentModeValue() = %v, want off", got)
	}

	SetContentMode(ContentFull)
	if got := ContentModeValue(); got != ContentFull {
		t.Fatalf("SetContentMode(full) 后 ContentModeValue() = %v, want full", got)
	}
	SetContentMode(ContentRef)
	if got := ContentModeValue(); got != ContentRef {
		t.Fatalf("SetContentMode(ref) 后 ContentModeValue() = %v, want ref", got)
	}
	SetContentMode(ContentOff)
	if got := ContentModeValue(); got != ContentOff {
		t.Fatalf("SetContentMode(off) 后 ContentModeValue() = %v, want off", got)
	}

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

	t.Setenv("YAGENT_TELEMETRY_CONTENT", "")
	ResetContentMode()
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init default: %v", err)
	}
	if got := ContentModeValue(); got != ContentOff {
		t.Fatalf("Reset 后 ContentModeValue() = %v, want off（回落默认）", got)
	}
}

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
	for _, m := range modes {
		wg.Add(1)
		go func(m ContentMode) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				SetContentMode(m)
			}
		}(m)
	}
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
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			ResetContentMode()
		}
	}()
	wg.Wait()
}
