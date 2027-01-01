package plasma_test

import (
	"testing"

	_ "yagent/internal/agents"
	_ "yagent/internal/tools"
	"yagent/internal/toolspec"
)

func TestRegistryIsProductionShaped(t *testing.T) {
	if n := len(toolspec.Specs()); n != 57 {
		t.Fatalf("注册表 %d 条，生产基线是 57 —— 测试与生产不同形，did-you-mean 与能力派生都会失真", n)
	}
	if problems := toolspec.Validate(); len(problems) > 0 {
		t.Fatalf("注册表自检不干净，编译阶段的判据建立在坏注册表上: %v", problems)
	}
}
