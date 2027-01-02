// SOUL.md：用户偏好 / 个人设置注入（工作区根目录唯一一份）。
//
// 与 internal/agents/module_docs.go 同族：预算硬编码、正文每次现读不缓存、超预算留下
// 看得见的省略行、软链逃逸一律不读。差别只在作用域——那一份是**目录级**的写码约束，
// 只喂给按路径点到的子 Agent；这一份是**用户级**的偏好，进每一个 Agent 的 system prompt。
package globalctx

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// soulFileName 是大小写不敏感比较的基准名（匹配用 strings.EqualFold）。
	soulFileName = "soul.md"

	// 预算刻意不做成配置键：这个旋钮没有人调，写成配置就是第二个"存在但不生效"的假开关
	// （与 module_docs.go 的 moduleDocsMaxBytes 同一条理由）。超预算必须留下看得见的
	// 省略行，而不是静默少一段偏好。
	soulSectionMaxBytes = 12 * 1024

	// soulTitle / soulHint 说明这一段的来源与效力边界：用户偏好不是安全规则，也不能
	// 盖掉本轮对话里的显式指示。
	soulTitle = "# User Preferences (SOUL.md)"
	soulHint  = "The following are the user's personal preferences and personal settings, " +
		"loaded verbatim from SOUL.md at the workspace root. They describe how the user wants " +
		"the agent to behave (language, tone, workflow habits, conventions). Follow them unless " +
		"they conflict with safety rules, system rules, or explicit instructions in the current conversation."
)

// SoulForRoot 返回工作区根目录 SOUL.md 的注入段；没有（或不可用）时返回 ""。
//
// 只看工作区根的**直属**条目：不递归、不向父目录上溯——用户的个人设置只有"这份工作区的
// 根"这一个定义位置，别处找出来的同名文件属于猜谜（猜错了就会把无关偏好塞进每个 Agent）。
// 文件名大小写兼容（SOUL.md / soul.md / Soul.md …）：不同文件系统对大小写的态度不一致，
// 用户实际写的名字不该决定这段是否生效。
// 正文每次现读、不缓存：缓存它就得再发明一套失效判据——而"我改了 SOUL.md 为什么不生效"
// 是用户最不可能接受的一种静默。
func SoulForRoot(root string) string {
	if root == "" {
		return ""
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return "" // 读不到目录：不是错误，就是没有偏好
	}

	// os.ReadDir 已按文件名升序；这里再显式排一次：多个大小写变体同时存在时"取哪一个"
	// 只由本函数的排序决定，不依赖目录顺序的实现细节（前缀缓存要求确定性）。
	names := make([]string, 0, 1)
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), soulFileName) {
			continue
		}
		if e.IsDir() {
			continue // 叫 soul.md 的目录不是用户偏好
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		fp := filepath.Join(abs, name)
		// 软链可以指向工作区外；只认仍落在工作区里的那一份（同 module_docs.go 的守卫）。
		real, err := filepath.EvalSymlinks(fp)
		if err != nil {
			continue
		}
		if !strings.HasPrefix(real, abs+string(filepath.Separator)) {
			continue
		}
		st, err := os.Stat(real)
		if err != nil || st.IsDir() {
			continue
		}
		data, err := os.ReadFile(real)
		if err != nil {
			continue
		}
		raw := string(data)
		if strings.TrimSpace(raw) == "" {
			return "" // 建了空文件（或只写了空白）：等于没有偏好
		}
		return renderSoulSection(name, raw)
	}
	return ""
}

// renderSoulSection 把正文渲染成注入段：以 \n\n 开头，与 module_docs 的附加段同形。
func renderSoulSection(name, raw string) string {
	body, omitted := truncateSoul(strings.TrimRight(raw, " \t\r\n"))
	var b strings.Builder
	b.WriteString("\n\n" + soulTitle + "\n" + soulHint + "\n")
	b.WriteString("\n### " + name + "\n")
	b.WriteString(body)
	b.WriteString("\n")
	if omitted > 0 {
		b.WriteString(fmt.Sprintf("\n> [soul] %s truncated, %s omitted (budget %s)\n",
			name, soulKib(omitted), soulKib(soulSectionMaxBytes)))
	}
	return b.String()
}

// truncateSoul 把正文截到 soulSectionMaxBytes，并回落在 rune 边界上（不产出半个 UTF-8 字符）。
// 返回截断后的文本与被省略的字节数（0 表示未截断）。
func truncateSoul(raw string) (string, int64) {
	if len(raw) <= soulSectionMaxBytes {
		return raw, 0
	}
	cut := soulSectionMaxBytes
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	return raw[:cut], int64(len(raw) - cut)
}

func soulKib(n int64) string {
	return fmt.Sprintf("%.1fKB", float64(n)/1024)
}
