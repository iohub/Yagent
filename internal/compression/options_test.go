package compression

import "testing"

func TestDefaultOptionsIsAllZero(t *testing.T) {
	if got := DefaultOptions(); got != (Options{}) {
		t.Errorf("DefaultOptions() = %+v, want 全零（零值 = 走本包既有兜底）", got)
	}
}

func TestOptionsZeroValueFallsBackToPackageDefaults(t *testing.T) {
	if got := ResolveThreshold("", DefaultOptions().Threshold); got != DefaultContextCompressionThreshold {
		t.Errorf("零值 Threshold 解析成 %d, want 兜底 %d", got, DefaultContextCompressionThreshold)
	}
	if keep := DefaultOptions().KeepTokens; keep > 0 {
		t.Errorf("零值 KeepTokens = %d, want 0（调用方据此回落到 DefaultToolResultKeepTokens=%d）", keep, DefaultToolResultKeepTokens)
	}
}
