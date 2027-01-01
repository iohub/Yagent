package tui

import (
	"image/color"
	"math"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func sgrParams(t *testing.T, s lipgloss.Style, mark string) string {
	t.Helper()
	run := ansiRe.FindStringSubmatch(s.Render("x"))
	if run == nil {
		t.Fatalf("参照样式没发出 SGR")
	}
	i := strings.Index(run[1], mark)
	if i < 0 {
		t.Fatalf("参照样式参数段 %q 里没有 %s", run[1], mark)
	}
	return run[1][i:]
}

func bandSeq(t *testing.T) string {
	t.Helper()
	return sgrParams(t, lipgloss.NewStyle().Background(dashSectionBg), "48;")
}

func bandGaps(row, want string) string {
	var gaps strings.Builder
	on := false
	for len(row) > 0 {
		m := ansiRe.FindStringSubmatchIndex(row)
		if m == nil {
			break
		}
		if text := row[:m[0]]; text != "" && !on {
			gaps.WriteString(text)
		}
		switch params := row[m[2]:m[3]]; {
		case params == "" || params == "0":
			on = false
		case strings.Contains(params, want):
			on = true
		case strings.Contains(params, "48;"):
			on = false
		}
		row = row[m[1]:]
	}
	if !on {
		gaps.WriteString(row)
	}
	return gaps.String()
}

func channel(c color.Color) [3]uint8 {
	r, g, b, _ := c.RGBA()
	return [3]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)}
}

func lum(rgb [3]uint8) float64 {
	var y float64
	for i, w := range [3]float64{0.2126, 0.7152, 0.0722} {
		f := float64(rgb[i]) / 255
		if f > 0.03928 {
			f = math.Pow((f+0.055)/1.055, 2.4)
		} else {
			f /= 12.92
		}
		y += w * f
	}
	return y
}

func contrast(fg, bg color.Color) float64 {
	a, b := lum(channel(fg)), lum(channel(bg))
	if a < b {
		a, b = b, a
	}
	return (a + 0.05) / (b + 0.05)
}

func categoryRows(t *testing.T) map[string]string {
	t.Helper()
	testLang(t)

	tokenRow := buildTokenPanel(s1Model().tokenSnapshot(), s1Spec(46))[0]

	cs := compressDashboardModel().compressSnapshot()
	compressRow := ""
	for _, r := range buildCompressBlock(cs, compressPanelSpec{innerWidth: 46, maxRows: 2}) {
		if strings.HasPrefix(stripANSI(r), "⧉ COMPRESS") {
			compressRow = r
		}
	}
	if compressRow == "" {
		t.Fatal("⧉ COMPRESS 标题行没渲染出来")
	}

	rows := map[string]string{
		"◆ Tokens":   tokenRow,
		"⚙ Activity": dashSectionRow("⚙", "Activity", "", "", 46),
		"⧉ COMPRESS": compressRow,
	}
	for want, row := range rows {
		if got := stripANSI(row); !strings.HasPrefix(got, want) {
			t.Fatalf("取错了行：前缀 %q, got %q", want, got)
		}
	}
	return rows
}

func TestCategoryRows_BandSpansEveryCell(t *testing.T) {
	seq := bandSeq(t)
	for name, row := range categoryRows(t) {
		if gaps := bandGaps(row, seq); gaps != "" {
			t.Errorf("%s 有 %d 格没上底色：%q\n原始串 %q", name, len([]rune(gaps)), gaps, row)
		}
	}
}

func TestCategoryRows_BandIsDarkTone(t *testing.T) {
	bg := channel(dashSectionBg)
	if l := lum(bg); l > 0.06 {
		t.Errorf("横带亮度 = %.4f，太亮了（底色应当明显压在日常背景之下）", l)
	}
	frame := channel(dashBorderFg)
	for i := range bg {
		if math.Abs(float64(bg[i])/float64(frame[i])-0.4) > 0.06 {
			t.Errorf("横带第 %d 通道 = %d，不是 dashBorderFg(%v) 的四成亮度，配色不成一族",
				i, bg[i], frame)
		}
	}
}

func TestCategoryRows_OnBandTextIsReadable(t *testing.T) {
	for _, tc := range []struct {
		what string
		fg   color.Color
	}{
		{"glyph（dashAccent）", dashAccent},
		{"名称（dashTitleFg）", dashTitleFg},
		{"⧉ 行的节省量（dashOutFg）", dashOutFg},
		{"带上的次要文字（dashBandDimFg）", dashBandDimFg},
		{"键帽按键（dashKeyFg）", dashKeyFg},
	} {
		if r := contrast(tc.fg, dashSectionBg); r < 4.5 {
			t.Errorf("%s 压在横带上只有 %.2f:1（要求 ≥4.5:1）", tc.what, r)
		}
	}
	for _, tooDim := range []string{"241", "244"} {
		if r := contrast(lipgloss.Color(tooDim), dashSectionBg); r >= 4.5 {
			t.Errorf("色号 %s 在带子上有 %.2f:1 —— 那 dashBandDimFg 就不该另立一档", tooDim, r)
		}
	}
}

func TestCategoryRows_ShareOneHeaderPalette(t *testing.T) {
	wants := []string{
		sgrParams(t, lipgloss.NewStyle().Foreground(dashAccent), "38;"),
		sgrParams(t, lipgloss.NewStyle().Foreground(dashTitleFg), "38;"),
	}
	for name, row := range categoryRows(t) {
		var params []string
		for _, run := range ansiRe.FindAllStringSubmatch(row, -1) {
			if run[1] != "" {

				params = append(params, run[1])
			}
		}
		if len(params) < 2 {
			t.Fatalf("%s 的 glyph/名称段不见了：%q", name, row)
		}
		for i, want := range wants {
			if !strings.Contains(params[i], want) {
				t.Errorf("%s 第 %d 段 = %q，缺少前景 %s", name, i, params[i], want)
			}
		}
	}
}

func TestDashboard_ActivityRowIsBanded(t *testing.T) {
	testLang(t)
	seq := bandSeq(t)
	m := compressDashboardModel()
	for _, line := range strings.Split(m.renderDashboard(dashboardPanelWidth, 30), "\n") {
		if !strings.Contains(stripANSI(line), "⚙ Activity") {
			continue
		}
		if gaps := bandGaps(line, seq); strings.ReplaceAll(gaps, " ", "") != "││" {
			t.Errorf("Activity 类别行只有边框与内边距该在带外，实际 %q\n原始串 %q", gaps, line)
		}
		return
	}
	t.Fatal("面板里没有 ⚙ Activity 行")
}

func TestCategoryRows_FoldToContentWhenTooNarrow(t *testing.T) {
	seq := bandSeq(t)
	row := dashSectionRow("◆", "Tokens", "", dashBandKeycap("alt+d", "收缩"), 14)
	if got := stripANSI(row); got != "◆ Tokens" {
		t.Errorf("窄行 = %q, want \"◆ Tokens\"（右段放不下就该整段去掉）", got)
	}
	if gaps := bandGaps(row, seq); gaps != "" {
		t.Errorf("短带子也必须逐段涂底：%q", gaps)
	}
}
