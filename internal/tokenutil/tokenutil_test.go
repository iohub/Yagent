package tokenutil

import (
	"strings"
	"testing"
)

func TestEstimateTokens_Empty(t *testing.T) {
	if got := EstimateTokens(""); got != 0 {
		t.Errorf("EstimateTokens(\"\") = %d, want 0", got)
	}
}

func TestEstimateTokens_English(t *testing.T) {
	text := "Hello, world!"
	got := EstimateTokens(text)
	if got <= 0 {
		t.Errorf("EstimateTokens(english) = %d, want > 0", got)
	}
	if got < len(text)/4 {
		t.Errorf("EstimateTokens(english) = %d, expected >= %d (len/4)", got, len(text)/4)
	}
}

func TestEstimateTokens_Chinese(t *testing.T) {
	text := "你好，世界！这是一个中文测试。"
	got := EstimateTokens(text)
	fallback := len(text) / 4
	if got <= fallback {
		t.Errorf("EstimateTokens(chinese) = %d, expected > %d (len/4 fallback)", got, fallback)
	}
	if got < 8 {
		t.Errorf("EstimateTokens(chinese) = %d, expected >= 8", got)
	}
}

func TestEstimateTokens_LargeChinese(t *testing.T) {
	text := strings.Repeat("这是一个中文测试句子。", 100)
	got := EstimateTokens(text)
	if got <= 0 {
		t.Error("EstimateTokens(large chinese) = 0, want > 0")
	}
	if got < 250 {
		t.Errorf("EstimateTokens(large chinese) = %d, expected >= 250", got)
	}
}

func TestEstimateTokens_Mixed(t *testing.T) {
	text := "Hello, 世界！This is a mixed test."
	got := EstimateTokens(text)
	if got <= 0 {
		t.Errorf("EstimateTokens(mixed) = %d, want > 0", got)
	}
}
