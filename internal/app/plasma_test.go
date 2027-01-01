package app

import (
	"errors"
	"strings"
	"testing"

	"yagent/internal/config"
)

func TestBuildPlasmaGenerator_ExtractErrorIsVisible(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cfg := &config.Config{}
	cfg.Plasma.Enable = true

	gen, reason := buildPlasmaGenerator(cfg, nil, nil, errors.New("disk full"))
	if gen != nil {
		t.Fatalf("判据失败时不该装配生成器（会得到\"判定通过但每次 exit 1\"的半装配态）")
	}
	for _, want := range []string{"提取失败", "disk full", "修复"} {
		if !strings.Contains(reason, want) {
			t.Errorf("降级原因 %q 缺 %q —— Surface.Skipped 只显示这一句，缺了读的人会以为包没做出来", reason, want)
		}
	}
}
