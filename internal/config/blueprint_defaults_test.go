package config

import (
	"testing"

	"yagent/internal/blueprint"
)

func TestBlueprintDefaultsAgreeWithRenderer(t *testing.T) {
	got := DefaultBlueprintConfig()

	if got.IndexMaxTokens != blueprint.DefaultIndexMaxTokens {
		t.Errorf("[blueprint] index_max_tokens 默认 = %d, 渲染器兜底 = %d —— 两个数必须同源",
			got.IndexMaxTokens, blueprint.DefaultIndexMaxTokens)
	}
	if got.ProseBudgetTokens != blueprint.DefaultProseBudgetTokens {
		t.Errorf("[blueprint] prose_budget_tokens 默认 = %d, 渲染器兜底 = %d",
			got.ProseBudgetTokens, blueprint.DefaultProseBudgetTokens)
	}

	if blueprint.MaxAtomsPerSection != 40 || blueprint.MaxSubmitItems != 8 || blueprint.MaxSupersedes != 4 {
		t.Errorf("蓝图配额常数变了: section=%d items=%d supersedes=%d —— schemas.json 的 maxItems 同步了吗",
			blueprint.MaxAtomsPerSection, blueprint.MaxSubmitItems, blueprint.MaxSupersedes)
	}
	if blueprint.DeriveBudget.String() != "150ms" {
		t.Errorf("派生成本分界 = %v, 设计稿 §5.1 写的是 150ms", blueprint.DeriveBudget)
	}
	if blueprint.DefaultOrphanTTL.String() != "2160h0m0s" {

		t.Errorf("孤儿子节老化 = %v, 设计稿 §5.3 写的是 90 天", blueprint.DefaultOrphanTTL)
	}
}
