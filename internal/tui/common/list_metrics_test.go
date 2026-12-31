package common

import "testing"

// TestListBudget_MaxRowsZeroMeansFillTerminal 锁定 maxRows<=0 的语义：
// "不设额外上限，按终端剩余高度铺满"。这是"屏幕够高却展示不全"那条反馈的修复点 ——
// 原实现把 maxRows 当必填上限，传 0 会被 min(height-chrome, 0) 压成 1 行。
// 返回值是**预算容量**（不是实际展示的行数）：needed 只要不超过它就不必滚动。
func TestListBudget_MaxRowsZeroMeansFillTerminal(t *testing.T) {
	// chrome=11、终端 60 行 → 有 49 行可用；15 行条目放得下，不出现指示行。
	if rows, showMore := ListBudget(11, 0, 60, 15); rows != 49 || showMore {
		t.Errorf("ListBudget(11, 0, 60, 15) = (%d, %v), want (49, false)", rows, showMore)
	}
	// 条目比可用高度还多时才滚动：49 → 扣掉 ↑/↓ 指示行 = 47。
	if rows, showMore := ListBudget(11, 0, 60, 200); rows != 47 || !showMore {
		t.Errorf("ListBudget(11, 0, 60, 200) = (%d, %v), want (47, true)", rows, showMore)
	}
	// 负数同样表示"不设上限"（调用方可能用 -1 表达"别封顶"）。
	if rows, _ := ListBudget(11, -1, 60, 15); rows != 49 {
		t.Errorf("ListBudget(11, -1, 60, 15) = %d, want 49（负 maxRows 也应按不封顶处理）", rows)
	}
}

// TestListBudget_MaxRowsPositiveUnchanged 正数 maxRows 的行为必须与改动前完全一致：
// ModelSelect / ProfileSelect / info 面板以及引导向导都依赖它。
func TestListBudget_MaxRowsPositiveUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		chrome, maxRows, height int
		needed                  int
		wantRows                int
		wantShowMore            bool
	}{
		{"高度不受限时被 maxRows 封顶", 10, 15, 60, 15, 15, false},
		{"封顶后仍需滚动则让出 2 行", 10, 15, 60, 40, 13, true},
		{"高度不够时以高度为准", 10, 15, 20, 40, 8, true},
		{"连指示行都放不下就放弃指示行", 10, 15, 12, 40, 2, false},
		{"chrome 吃光高度时兜底 1 行", 10, 15, 3, 40, 1, false},
		{"恰好放下不滚动", 10, 15, 25, 15, 15, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, showMore := ListBudget(tc.chrome, tc.maxRows, tc.height, tc.needed)
			if rows != tc.wantRows || showMore != tc.wantShowMore {
				t.Errorf("ListBudget(%d, %d, %d, %d) = (%d, %v), want (%d, %v)",
					tc.chrome, tc.maxRows, tc.height, tc.needed, rows, showMore, tc.wantRows, tc.wantShowMore)
			}
		})
	}
}
