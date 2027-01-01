package tui

import (
	"fmt"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// renderTimelineFullscreenView / initTimelineDetailViewport / calcRightPaneWidth /
//

func TestComputeTimelineLayout_Matrix(t *testing.T) {
	heights := []int{20, 24, 40, 60}

	for termW := 30; termW <= 240; termW++ {
		for _, termH := range heights {
			t.Run(fmt.Sprintf("w%d_h%d", termW, termH), func(t *testing.T) {
				layout := computeTimelineLayout(termW, termH)

				avail := termW - 3
				if avail < 1 {
					avail = 1
				}
				wantContentH := termH - 4
				if wantContentH < 3 {
					wantContentH = 3
				}

				if layout.TotalW != termW {
					t.Fatalf("TotalW = %d, want %d", layout.TotalW, termW)
				}
				if layout.ContentH != wantContentH {
					t.Fatalf("ContentH = %d, want %d（termH=%d 减外壳 4 行，floor 3）",
						layout.ContentH, wantContentH, termH)
				}

				if got := layout.LeftW + layout.RightW; got != avail {
					t.Fatalf("LeftW+RightW = %d, want %d（avail=max(termW-3,1)=%d，LeftW=%d RightW=%d）",
						got, avail, avail, layout.LeftW, layout.RightW)
				}

				if layout.WaterfallW == 0 {
					if layout.TreeW != layout.LeftW {
						t.Fatalf("WaterfallW==0 时 TreeW = %d, want %d（== LeftW）",
							layout.TreeW, layout.LeftW)
					}
					if layout.Gap != 0 {
						t.Fatalf("WaterfallW==0 时 Gap = %d, want 0（让位就是整段让给树）", layout.Gap)
					}
				} else {
					if got := layout.TreeW + layout.Gap + layout.WaterfallW; got != layout.LeftW {
						t.Fatalf("TreeW+Gap+WaterfallW = %d, want %d（TreeW=%d Gap=%d WaterfallW=%d）",
							got, layout.LeftW, layout.TreeW, layout.Gap, layout.WaterfallW)
					}
					if layout.WaterfallW < timelineWaterfallMin || layout.WaterfallW > timelineWaterfallMax {
						t.Fatalf("WaterfallW = %d, want ∈[%d,%d]",
							layout.WaterfallW, timelineWaterfallMin, timelineWaterfallMax)
					}
				}
				if layout.Gap != 0 && layout.Gap != 1 {
					t.Fatalf("Gap = %d, want 0 或 1（列间只留一列发丝间隔）", layout.Gap)
				}

				nonNegative := func(name string, val int) {
					t.Helper()
					if val < 0 {
						t.Fatalf("%s = %d, want >= 0", name, val)
					}
				}
				nonNegative("ContentH", layout.ContentH)
				nonNegative("LeftW", layout.LeftW)
				nonNegative("RightW", layout.RightW)
				nonNegative("TreeW", layout.TreeW)
				nonNegative("WaterfallW", layout.WaterfallW)
				nonNegative("Gap", layout.Gap)

				if termW >= 43 && layout.RightW < 30 {
					t.Fatalf("termW = %d 时 RightW = %d, want >= 30（左列 termW/4 硬上限腾出的详情面板下限）", termW, layout.RightW)
				}

				if layout.LeftW > termW/4 {
					t.Fatalf("LeftW = %d, want <= termW/4 = %d", layout.LeftW, termW/4)
				}
			})
		}
	}
}

func wantLayout(t *testing.T, got timelineLayout, leftW, rightW, treeW, wfW, gap, contentH int) {
	t.Helper()
	if got.LeftW != leftW {
		t.Errorf("LeftW = %d, want %d", got.LeftW, leftW)
	}
	if got.RightW != rightW {
		t.Errorf("RightW = %d, want %d", got.RightW, rightW)
	}
	if got.TreeW != treeW {
		t.Errorf("TreeW = %d, want %d", got.TreeW, treeW)
	}
	if got.WaterfallW != wfW {
		t.Errorf("WaterfallW = %d, want %d", got.WaterfallW, wfW)
	}
	if got.Gap != gap {
		t.Errorf("Gap = %d, want %d", got.Gap, gap)
	}
	if got.ContentH != contentH {
		t.Errorf("ContentH = %d, want %d", got.ContentH, contentH)
	}
}

func TestComputeTimelineLayout_PinnedValues(t *testing.T) {
	t.Run("narrow_30x20", func(t *testing.T) {
		wantLayout(t, computeTimelineLayout(30, 20), 7, 20, 7, 0, 0, 16)
	})

	t.Run("precritical_99x40", func(t *testing.T) {
		wantLayout(t, computeTimelineLayout(99, 40), 24, 72, 24, 0, 0, 36)
	})

	t.Run("critical_100x40", func(t *testing.T) {
		wantLayout(t, computeTimelineLayout(100, 40), 25, 72, 16, 8, 1, 36)
	})

	t.Run("wide_240x60", func(t *testing.T) {
		wantLayout(t, computeTimelineLayout(240, 60), 60, 177, 39, 20, 1, 56)
	})

	t.Run("waterfall_absent_at_99", func(t *testing.T) {
		if got := computeTimelineLayout(99, 40).WaterfallW; got != 0 {
			t.Errorf("termW=99 时 WaterfallW = %d, want 0（treeW=15 < 16 应整段让位）", got)
		}
	})
	t.Run("waterfall_appears_at_100", func(t *testing.T) {
		l := computeTimelineLayout(100, 40)
		if l.WaterfallW != 8 {
			t.Errorf("termW=100 时 WaterfallW = %d, want 8", l.WaterfallW)
		}
		if l.TreeW != 16 {
			t.Errorf("termW=100 时 TreeW = %d, want 16", l.TreeW)
		}
		if l.Gap != 1 {
			t.Errorf("termW=100 时 Gap = %d, want 1", l.Gap)
		}
	})
}

func TestTimelineResizeTakesSizesFromLayout(t *testing.T) {
	for _, sz := range []struct{ w, h int }{{40, 20}, {80, 24}, {100, 40}, {120, 40}, {240, 60}} {
		t.Run(fmt.Sprintf("w%d_h%d", sz.w, sz.h), func(t *testing.T) {
			m := newTestModel()

			m.timelineFullscreenMode = true
			m.timelineEntries = []*TimelineEntry{{
				ID: "call_1", Kind: TimelineKindTool, Name: "read_file", Status: ToolStatusSuccess,
			}}
			initTimelineDetailViewport(m)
			if m.timelineDetailVP == nil {
				t.Fatal("initTimelineDetailViewport 没有建出详情 viewport")
			}

			updated, _ := m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
			nm, ok := updated.(*model)
			if !ok {
				t.Fatalf("Update 返回的模型类型 = %T, want *model", updated)
			}

			want := computeTimelineLayout(sz.w, sz.h)
			if got, wantW := nm.timelineDetailVP.Width(), calcRightPaneWidth(nm); got != wantW {
				t.Errorf("resize 后 viewport 宽 = %d, want %d（calcRightPaneWidth，与 init 同源）", got, wantW)
			}
			if got := nm.timelineDetailVP.Height(); got != want.ContentH {
				t.Errorf("resize 后 viewport 高 = %d, want %d（computeTimelineLayout.ContentH）",
					got, want.ContentH)
			}
		})
	}
}

func TestTimelineFullscreenAlwaysAltScreen(t *testing.T) {
	for _, sz := range []struct{ w, h int }{{0, 0}, {30, 20}, {80, 24}, {120, 40}, {240, 60}} {
		t.Run(fmt.Sprintf("w%d_h%d", sz.w, sz.h), func(t *testing.T) {
			m := newTestModel()
			m.termWidth, m.termHeight = sz.w, sz.h
			m.timelineFullscreenMode = true
			m.timelineEntries = []*TimelineEntry{{
				ID: "call_1", Kind: TimelineKindTool, Name: "read_file", Status: ToolStatusSuccess,
			}}

			v := renderTimelineFullscreenView(m)
			if !v.AltScreen {
				t.Fatalf("renderTimelineFullscreenView 返回 AltScreen=false（termW=%d termH=%d）",
					sz.w, sz.h)
			}
			if sz.w > 0 && sz.h > 0 && v.Content == "" {
				t.Fatalf("AltScreen 视图内容为空（termW=%d termH=%d）", sz.w, sz.h)
			}
		})
	}
}
