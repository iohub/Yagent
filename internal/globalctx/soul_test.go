package globalctx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func writeSoul(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestSoulForRoot_InjectsTitleNameAndBody(t *testing.T) {
	root := t.TempDir()
	writeSoul(t, root, "SOUL.md", "ALWAYS-ANSWER-IN-CHINESE-MARKER\n")

	got := SoulForRoot(root)
	if !strings.HasPrefix(got, "\n\n") {
		t.Errorf("section must start with a blank line so it appends cleanly, got %q", got[:min(len(got), 10)])
	}
	if !strings.Contains(got, soulTitle) {
		t.Errorf("title missing:\n%s", got)
	}
	if !strings.Contains(got, "### SOUL.md") {
		t.Errorf("file heading missing:\n%s", got)
	}
	if !strings.Contains(got, "ALWAYS-ANSWER-IN-CHINESE-MARKER") {
		t.Errorf("body missing:\n%s", got)
	}
	if strings.Contains(got, "truncated") {
		t.Errorf("under-budget file must not claim truncation:\n%s", got)
	}
}

func TestSoulForRoot_CaseInsensitiveName(t *testing.T) {
	for _, name := range []string{"SOUL.md", "soul.md", "Soul.md", "sOuL.MD"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeSoul(t, root, name, "case-marker\n")
			got := SoulForRoot(root)
			if got == "" {
				t.Fatalf("%s was not picked up", name)
			}
			if !strings.Contains(got, "case-marker") {
				t.Errorf("body missing for %s:\n%s", name, got)
			}
			if !strings.Contains(got, "### "+name) {
				t.Errorf("heading must carry the real on-disk name %s:\n%s", name, got)
			}
		})
	}
}

func TestSoulForRoot_AbsentOrEmptyRoot(t *testing.T) {
	root := t.TempDir()
	if got := SoulForRoot(root); got != "" {
		t.Errorf("no SOUL.md must yield nothing, got:\n%s", got)
	}
	if got := SoulForRoot(""); got != "" {
		t.Errorf("empty root must yield nothing, got:\n%s", got)
	}
	if got := SoulForRoot(filepath.Join(root, "does-not-exist")); got != "" {
		t.Errorf("unreadable root must yield nothing, got:\n%s", got)
	}
	// 同名文件只在子目录里：只看根目录直属条目，不递归。
	sub := filepath.Join(root, "internal")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSoul(t, sub, "SOUL.md", "nested-marker\n")
	if got := SoulForRoot(root); got != "" {
		t.Errorf("a nested SOUL.md must not be injected, got:\n%s", got)
	}
}

func TestSoulForRoot_WhitespaceOnlyFileYieldsNothing(t *testing.T) {
	root := t.TempDir()
	writeSoul(t, root, "SOUL.md", " \n\t\n  \r\n")
	if got := SoulForRoot(root); got != "" {
		t.Errorf("blank SOUL.md must yield nothing, got:\n%s", got)
	}
	writeSoul(t, root, "SOUL.md", "")
	if got := SoulForRoot(root); got != "" {
		t.Errorf("empty SOUL.md must yield nothing, got:\n%s", got)
	}
}

func TestSoulForRoot_BudgetTruncationIsVisible(t *testing.T) {
	root := t.TempDir()
	// 用多字节字符铺满，顺带验证截断不劈开 rune。
	writeSoul(t, root, "SOUL.md", strings.Repeat("偏", soulSectionMaxBytes))

	got := SoulForRoot(root)
	if !strings.Contains(got, "> [soul] SOUL.md truncated,") ||
		!strings.Contains(got, "(budget 12.0KB)") {
		t.Errorf("over-budget must leave a visible omission line:\n%.400s", got)
	}
	body := got[strings.Index(got, "### SOUL.md")+len("### SOUL.md\n"):]
	if i := strings.Index(body, "\n\n> [soul]"); i >= 0 {
		body = body[:i]
	}
	if len(body) > soulSectionMaxBytes {
		t.Errorf("injected body %d bytes exceeds budget %d", len(body), soulSectionMaxBytes)
	}
	if !utf8.ValidString(got) {
		t.Error("truncation must not split a rune (invalid UTF-8 in output)")
	}
}

func TestSoulForRoot_SkipsDirectoryNamedSoulMd(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "soul.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := SoulForRoot(root); got != "" {
		t.Errorf("a directory named soul.md is not user preferences, got:\n%s", got)
	}
	// 目录 + 真文件并存时应取那份真文件。大小写不敏感的卷上无法并存（写 SOUL.md 会落到
	// 同一个目录名上），那种环境下这一半断言无从执行，直接跳过。
	if err := os.WriteFile(filepath.Join(root, "SOUL.md"), []byte("real-file-marker\n"), 0o644); err != nil {
		t.Skipf("filesystem is case-insensitive, cannot place soul.md/ and SOUL.md side by side: %v", err)
	}
	got := SoulForRoot(root)
	if !strings.Contains(got, "real-file-marker") || !strings.Contains(got, "### SOUL.md") {
		t.Errorf("regular SOUL.md must win over the same-named directory:\n%s", got)
	}
}

func TestSoulForRoot_SkipsSymlinkOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeSoul(t, outside, "SOUL.md", "OUTSIDE-SECRET-MARKER\n")
	if err := os.Symlink(filepath.Join(outside, "SOUL.md"), filepath.Join(root, "SOUL.md")); err != nil {
		t.Skipf("cannot create symlinks in this environment: %v", err)
	}
	if got := SoulForRoot(root); got != "" {
		t.Errorf("a SOUL.md symlinked out of the workspace must not be injected, got:\n%s", got)
	}
}

func TestSoulForRoot_NeverCachesBody(t *testing.T) {
	root := t.TempDir()
	writeSoul(t, root, "SOUL.md", "VERSION-ONE\n")
	if got := SoulForRoot(root); !strings.Contains(got, "VERSION-ONE") {
		t.Fatalf("first read missing body:\n%s", got)
	}
	writeSoul(t, root, "SOUL.md", "VERSION-TWO\n")
	got := SoulForRoot(root)
	if !strings.Contains(got, "VERSION-TWO") || strings.Contains(got, "VERSION-ONE") {
		t.Errorf("body must be read fresh on every call:\n%s", got)
	}
}

func TestSoulForRoot_Deterministic(t *testing.T) {
	root := t.TempDir()
	writeSoul(t, root, "SOUL.md", "deterministic-marker\n")
	a, b := SoulForRoot(root), SoulForRoot(root)
	if a == "" || a != b {
		t.Errorf("consecutive calls must be byte-identical (prefix cache), equal: %v", a == b)
	}
	// 同一 root 下多个大小写变体：仍必须每次取到同一份。
	if err := os.WriteFile(filepath.Join(root, "soul.md"), []byte("second-variant\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, d := SoulForRoot(root), SoulForRoot(root)
	if c != d || c == "" {
		t.Errorf("with two case variants the winner must still be stable: c==d %v", c == d)
	}
}

func TestFormatPrompt_AppendsSoulAtTheVeryEnd(t *testing.T) {
	root := t.TempDir()
	writeSoul(t, root, "SOUL.md", "SOUL-MARKER-FOR-FORMATPROMPT\n")

	g := &GlobalCtx{ProjectPath: root, SpeakLang: "Chinese", CustomizePrompt: "extra", FullYoloMode: true}
	got := g.FormatPrompt("BASE-PROMPT")

	if !strings.Contains(got, "SOUL-MARKER-FOR-FORMATPROMPT") || !strings.Contains(got, soulTitle) {
		t.Fatalf("SOUL section missing from FormatPrompt output:\n%s", got)
	}
	if !strings.HasSuffix(got, "\n") {
		t.Error("FormatPrompt output must end with a newline")
	}
	if idx := strings.Index(got, soulTitle); idx < 0 || idx < strings.Index(got, "### Autonomous Mode") {
		t.Errorf("SOUL section must come after every other section (stable → volatile):\n%s", got)
	}
	trimmed := strings.TrimRight(got, "\n")
	if !strings.HasSuffix(trimmed, "SOUL-MARKER-FOR-FORMATPROMPT") {
		t.Errorf("SOUL section must be the last thing in the prompt:\n%s", got)
	}

	bare := &GlobalCtx{ProjectPath: t.TempDir(), SpeakLang: "Chinese"}
	if out := bare.FormatPrompt("BASE-PROMPT"); strings.Contains(out, soulTitle) {
		t.Errorf("without SOUL.md the section must be absent:\n%s", out)
	}
}
