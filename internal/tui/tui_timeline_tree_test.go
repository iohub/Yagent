package tui

import (
	"testing"
)

func entry(id string, kind TimelineKind, delegationID string) *TimelineEntry {
	return &TimelineEntry{ID: id, Kind: kind, DelegationID: delegationID}
}

func assertRows(t *testing.T, rows []timelineTreeRow, want []struct {
	entryIndex int
	depth      int
	guides     string
}) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("行数不符: got %d, want %d\nrows=%+v", len(rows), len(want), rows)
	}
	for i := range want {
		got := rows[i]
		if got.entryIndex != want[i].entryIndex {
			t.Errorf("第%d行 entryIndex: got %d, want %d", i, got.entryIndex, want[i].entryIndex)
		}
		if got.depth != want[i].depth {
			t.Errorf("第%d行 depth: got %d, want %d", i, got.depth, want[i].depth)
		}
		if got.guides != want[i].guides {
			t.Errorf("第%d行 guides: got %q, want %q", i, got.guides, want[i].guides)
		}
	}
}

func TestBuildTimelineTreeRows_NestedDelegation(t *testing.T) {
	entries := []*TimelineEntry{
		entry("dir", TimelineKindLLMCall, ""),

		entry("call1", TimelineKindTool, ""),

		entry("r1", TimelineKindLLMCall, "call1"),

		entry("call2", TimelineKindTool, "call1"),

		entry("d1", TimelineKindLLMCall, "call2"),
	}

	rows := buildTimelineTreeRows(entries)

	assertRows(t, rows, []struct {
		entryIndex int
		depth      int
		guides     string
	}{
		{0, 0, ""},
		{1, 0, ""},
		{2, 1, "├─ "},
		{3, 1, "└─ "},
		{4, 2, "   └─ "},
	})

	wantIsLast := []bool{true, true, false, true, true}
	for i, w := range wantIsLast {
		if rows[i].isLast != w {
			t.Errorf("第%d行 isLast: got %v, want %v", i, rows[i].isLast, w)
		}
	}
}

func TestBuildTimelineTreeRows_MissingParentGoesToRoot(t *testing.T) {
	entries := []*TimelineEntry{
		entry("a", TimelineKindLLMCall, ""),
		entry("b", TimelineKindLLMCall, "ghost"),
	}

	rows := buildTimelineTreeRows(entries)

	assertRows(t, rows, []struct {
		entryIndex int
		depth      int
		guides     string
	}{
		{0, 0, ""},
		{1, 0, ""},
	})
}

func TestBuildTimelineTreeRows_DelegationPointsToNonTool(t *testing.T) {
	entries := []*TimelineEntry{
		entry("x", TimelineKindLLMCall, ""),

		entry("y", TimelineKindLLMCall, "x"),
	}

	rows := buildTimelineTreeRows(entries)

	assertRows(t, rows, []struct {
		entryIndex int
		depth      int
		guides     string
	}{
		{0, 0, ""},
		{1, 0, ""},
	})
}

func TestBuildTimelineTreeRows_DelegationMustPrecede(t *testing.T) {
	entries := []*TimelineEntry{
		entry("child", TimelineKindLLMCall, "toolID"),

		entry("toolID", TimelineKindTool, ""),
	}

	rows := buildTimelineTreeRows(entries)

	assertRows(t, rows, []struct {
		entryIndex int
		depth      int
		guides     string
	}{
		{0, 0, ""},
		{1, 0, ""},
	})
}

func TestBuildTimelineTreeRows_SkipThinking(t *testing.T) {
	entries := []*TimelineEntry{
		entry("dir", TimelineKindLLMCall, ""),
		entry("th0", TimelineKindThinking, ""),

		entry("call1", TimelineKindTool, ""),
		entry("th1", TimelineKindThinking, "call1"),

		entry("r1", TimelineKindLLMCall, "call1"),
		entry("call2", TimelineKindTool, "call1"),
		entry("th2", TimelineKindThinking, "call2"),

		entry("d1", TimelineKindLLMCall, "call2"),
	}

	rows := buildTimelineTreeRows(entries)

	assertRows(t, rows, []struct {
		entryIndex int
		depth      int
		guides     string
	}{
		{0, 0, ""},
		{2, 0, ""},
		{4, 1, "├─ "},
		{5, 1, "└─ "},
		{7, 2, "   └─ "},
	})

	for _, r := range rows {
		if entries[r.entryIndex].Kind == TimelineKindThinking {
			t.Errorf("Thinking 条目不应出现在树行: entryIndex=%d", r.entryIndex)
		}
	}
}

func TestBuildTimelineTreeRows_EmptyAndSingle(t *testing.T) {
	if rows := buildTimelineTreeRows(nil); len(rows) != 0 {
		t.Fatalf("nil 输入应返回空, got %d 行", len(rows))
	}
	if rows := buildTimelineTreeRows([]*TimelineEntry{}); len(rows) != 0 {
		t.Fatalf("空切片应返回空, got %d 行", len(rows))
	}

	rows := buildTimelineTreeRows([]*TimelineEntry{
		entry("only", TimelineKindTool, ""),
	})
	if len(rows) != 1 {
		t.Fatalf("单条应返回 1 行, got %d", len(rows))
	}
	if rows[0].entryIndex != 0 || rows[0].depth != 0 || rows[0].guides != "" || !rows[0].isLast {
		t.Errorf("单根不符: %+v", rows[0])
	}
}

func TestBuildTimelineTreeRows_RootAndSiblingOrderMatchesAppend(t *testing.T) {
	entries := []*TimelineEntry{
		entry("rootA", TimelineKindTool, ""),

		entry("kid1", TimelineKindLLMCall, "rootA"),

		entry("rootB", TimelineKindTool, ""),

		entry("kid2", TimelineKindLLMCall, "rootA"),

		entry("rootC", TimelineKindTool, ""),
	}

	rows := buildTimelineTreeRows(entries)

	var gotIDs []string
	for _, r := range rows {
		gotIDs = append(gotIDs, entries[r.entryIndex].ID)
	}
	wantIDs := []string{"rootA", "kid1", "kid2", "rootB", "rootC"}
	if len(gotIDs) != len(wantIDs) {
		t.Fatalf("行序列长度不符: got %v, want %v", gotIDs, wantIDs)
	}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Errorf("第%d行 ID: got %q, want %q (完整序列 got=%v)", i, gotIDs[i], wantIDs[i], gotIDs)
		}
	}

	if rows[1].guides != "├─ " || rows[2].guides != "└─ " {
		t.Errorf("兄弟 connector 不符: rows[1]=%q rows[2]=%q", rows[1].guides, rows[2].guides)
	}
}

func TestBuildTimelineTreeRows_DepthCappedAtMax(t *testing.T) {
	entries := make([]*TimelineEntry, 0, 2*(maxTimelineTreeDepth+2))
	entries = append(entries, entry("t0", TimelineKindTool, ""))

	for d := 1; d <= maxTimelineTreeDepth+2; d++ {
		prevTool := "t" + string(rune('0'+(d-1)))
		entries = append(entries, entry("c"+treeItoa(d), TimelineKindLLMCall, prevTool))
		entries = append(entries, entry("t"+treeItoa(d), TimelineKindTool, "c"+treeItoa(d)))
	}

	rows := buildTimelineTreeRows(entries)
	if len(rows) == 0 {
		t.Fatal("深链应产生行")
	}
	for _, r := range rows {
		if r.depth > maxTimelineTreeDepth {
			t.Errorf("depth 超过上限: row=%+v max=%d", r, maxTimelineTreeDepth)
		}
	}
}

func treeItoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf []byte
	for n > 0 {
		buf = append([]byte{byte('0' + n%10)}, buf...)
		n /= 10
	}
	if neg {
		buf = append([]byte{'-'}, buf...)
	}
	return string(buf)
}
