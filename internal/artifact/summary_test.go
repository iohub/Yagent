package artifact

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEstTokens(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"empty", "", 0},
		{"pure ascii 8 chars", "abcdefgh", 2},
		{"pure ascii 400 chars", strings.Repeat("a", 400), 100},
		{"pure chinese 7 chars", "天气晴朗很好啊", 7},
		{"mixed", "ab中", 0 + 1},
	}
	for _, c := range cases {
		if got := EstTokens(c.in); got != c.want {
			t.Errorf("%s: EstTokens = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestReduceWithinBudget(t *testing.T) {
	text := strings.Repeat("a", 400)
	got, truncated := Reduce(text, "20260219-120000-3fa9c2d1", 100)
	if truncated {
		t.Error("text exactly at budget should not be truncated")
	}
	if got != text {
		t.Error("text within budget should be returned as-is")
	}
}

func TestReduceSlightlyOverBudget(t *testing.T) {
	text := strings.Repeat("a", 404)
	got, truncated := Reduce(text, "20260219-120000-3fa9c2d1", 100)
	if !truncated {
		t.Fatal("text one token over budget should be truncated")
	}
	if got == text {
		t.Error("truncated summary must differ from full text")
	}
	if !strings.Contains(got, "Full result stored as artifact 20260219-120000-3fa9c2d1.") {
		t.Errorf("summary should contain artifact id marker, got: %s", got)
	}
}

const markerSep = "\n\n[Truncated:"

func assertReduceContract(t *testing.T, text, got, id string, budget int) (prefix, marker string) {
	t.Helper()

	idx := strings.Index(got, markerSep)
	if idx < 0 {
		t.Fatalf("summary has no %q separator:\n%s", markerSep, got)
	}
	prefix, marker = got[:idx], got[idx:]

	if !strings.HasPrefix(text, prefix) {
		t.Errorf("prefix is not a verbatim prefix of the full text: %q", prefix)
	}
	if kept, total := utf8.RuneCountInString(prefix), utf8.RuneCountInString(text); !strings.Contains(
		marker, fmt.Sprintf("%d of %d chars", kept, total)) {
		t.Errorf("marker counts must match kept=%d total=%d, got: %s", kept, total, marker)
	}
	if !strings.Contains(marker, id) {
		t.Errorf("marker must carry the artifact id %s: %s", id, marker)
	}
	if strings.Count(got, markerSep) != 1 {
		t.Errorf("summary should contain exactly one truncation marker:\n%s", got)
	}
	if est := EstTokens(got); est > budget {
		t.Errorf("EstTokens(summary) = %d, want <= %d", est, budget)
	}
	if want := budget - ReserveForMarker; want > 0 && EstTokens(prefix) < want/2 {
		t.Errorf("summary kept only %d tokens of the %d available: %q", EstTokens(prefix), want, prefix)
	}
	if !strings.HasSuffix(got, "\n") {
		t.Errorf("summary should end with a newline:\n%q", got)
	}
	return prefix, marker
}

func TestReducePureASCII(t *testing.T) {
	const id = "20260219-120000-3fa9c2d1"
	text := strings.Repeat("a", 2004) // 501 token > DefaultBudgetTokens
	got, truncated := Reduce(text, id, DefaultBudgetTokens)
	if !truncated {
		t.Fatal("expected truncation")
	}
	prefix, _ := assertReduceContract(t, text, got, id, DefaultBudgetTokens)
	if strings.HasSuffix(prefix, "\n") {
		t.Errorf("no-newline text cannot end on a line boundary: %q", prefix)
	}
}

func TestReducePureChinese(t *testing.T) {
	const id = "20260219-120000-00000000"
	text := strings.Repeat("中", 600) // 600 token > DefaultBudgetTokens
	got, truncated := Reduce(text, id, DefaultBudgetTokens)
	if !truncated {
		t.Fatal("expected truncation")
	}
	prefix, _ := assertReduceContract(t, text, got, id, DefaultBudgetTokens)
	if !strings.HasPrefix(prefix, "中") {
		t.Errorf("summary should start with the kept chinese prefix: %q", prefix)
	}
}

func TestReduceSingleLineNoNewline(t *testing.T) {
	const id = "20260219-120000-00000001"
	text := strings.Repeat("b", 2004)

	got, truncated := Reduce(text, id, DefaultBudgetTokens)
	if !truncated {
		t.Fatal("expected truncation")
	}
	prefix, _ := assertReduceContract(t, text, got, id, DefaultBudgetTokens)
	if strings.Contains(prefix, "\n") {
		t.Errorf("no-newline input must not gain one: %q", prefix)
	}
}

func TestReduceWindowFallbackNewline(t *testing.T) {
	const id = "20260219-120000-00000002"
	text := strings.Repeat("aaaa\n", 100) // 500 ascii = 125 token > budget 100
	const budget = 100
	got, truncated := Reduce(text, id, budget)
	if !truncated {
		t.Fatal("expected truncation")
	}
	prefix, _ := assertReduceContract(t, text, got, id, budget)

	if !strings.HasSuffix(prefix, "\n") {
		t.Errorf("kept prefix should fall back to a newline boundary: %q", prefix)
	}
	rest := text[len(prefix):]
	next := strings.Index(rest, "\n")
	if next < 0 {
		t.Fatal("fixture must still have a following line")
	}
	if est := EstTokens(prefix + rest[:next+1]); est <= budget-ReserveForMarker {
		t.Errorf("next newline boundary also fits the target (%d <= %d), so the fallback cut one line too early",
			est, budget-ReserveForMarker)
	}
}

func TestDisabled(t *testing.T) {
	t.Setenv("YAGENT_ARTIFACT_DISABLE", "1")
	if !Disabled() {
		t.Error("Disabled() = false, want true when YAGENT_ARTIFACT_DISABLE=1")
	}

	t.Setenv("YAGENT_ARTIFACT_DISABLE", "0")
	if Disabled() {
		t.Error("Disabled() = true, want false when YAGENT_ARTIFACT_DISABLE=0")
	}

	t.Setenv("YAGENT_ARTIFACT_DISABLE", "")
	if Disabled() {
		t.Error("Disabled() = true, want false when unset")
	}
}
