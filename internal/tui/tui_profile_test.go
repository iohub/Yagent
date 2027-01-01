package tui

// `:profile` / `/profile` 的闸门：**切换只写一个偏好文件，本次进程的任何状态都不许动** ——
// 热切换会立刻踩到 app.Init 的 sync.Once、supervise.Root() 的单例与事件通道没有重放队列。
// 全部用例靠 t.Setenv("HOME") 隔离，绝不写真实 ~/.yagent。

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/app"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/tui/common"
	"yagent/internal/tui/components"
)

// tuiProfileHome 接管 $HOME 并返回临时 home，同时清掉开发机上可能导出的 YAGENT_PROFILE。
func tuiProfileHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("YAGENT_PROFILE", "")
	want := filepath.Join(home, ".yagent")
	if got := config.HomeDir(); got != want {
		t.Fatalf("config.HomeDir() = %q, want %q (HOME 注入失效，后续断言不可信)", got, want)
	}
	return home
}

// profileTestLang 把界面语言钉到**两处**：m.currentLang（模型侧，面板与对话框用它选
// components.Language）和全局 langManager（trText 的消息目录读它）。
//
// 本文件的 `:profile` 响应文案走的是 i18n 目录，只改 m.currentLang 会让断言看到
// "面板中文、消息英文"的半截本地化 —— 所以一律走这里，别直接写 m.currentLang。
// 还原交给 pinLang 的 t.Cleanup（初始化路径同样是生产的 InitLangManager）。
func profileTestLang(t *testing.T, m *model, lang Language) {
	t.Helper()
	pinLang(t, lang)
	m.currentLang = lang
}

// tuiActiveProfilePath 返回 <home>/.yagent/active_profile 的期望路径。
func tuiActiveProfilePath(t *testing.T, home string) string {
	t.Helper()
	return config.ActiveProfilePath(filepath.Join(home, ".yagent"))
}

// seedProfileToml 造一份 <configDir>/<name>.toml，内容刻意只有一行注释：applyProfileSelection 只看 os.Stat。
func seedProfileToml(t *testing.T, home, name string) string {
	t.Helper()
	dir := filepath.Join(home, ".yagent", "config")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	path, err := config.ProfileConfigPath(dir, name)
	if err != nil {
		t.Fatalf("ProfileConfigPath(%q): %v", name, err)
	}
	if err := os.WriteFile(path, []byte("# profile "+name+"\n"), 0o600); err != nil {
		t.Fatalf("write profile %q: %v", name, err)
	}
	return path
}

func readActiveProfilePreference(t *testing.T, home string) string {
	t.Helper()
	got, err := config.ReadActiveProfile(filepath.Join(home, ".yagent"))
	if err != nil {
		t.Fatalf("ReadActiveProfile unexpected error: %v", err)
	}
	return got
}

// yagentTreeSnapshot 记录 $HOME/.yagent 下每个文件的"权限位|内容"：逐文件比对，"改了文件但个数没变"也抓得到。
func yagentTreeSnapshot(t *testing.T, home string) map[string]string {
	t.Helper()
	root := filepath.Join(home, ".yagent")
	snap := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// 目录根本不存在（全新机器）：空快照，不是错误。
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		st, statErr := os.Stat(path)
		if statErr != nil {
			return statErr
		}
		snap[rel] = fmt.Sprintf("%o|%s", st.Mode().Perm(), data)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

// TestProfileCommandOpensDialog 无参命令弹面板：default 行必须在，全新 home 下带完整"未创建"
// 标注，并按界面语言精确断言标题与标注全文（只断言尾部片段挡不住中间省略的退化）。
func TestProfileCommandOpensDialog(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lang  Language
		note  string
		title string
	}{
		{name: "chinese", lang: LangChinese, note: "尚未创建 — 运行 yagent setup", title: "选择配置档"},
		{name: "english", lang: LangEnglish, note: "not created yet — run yagent setup", title: "Select Config Profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tuiProfileHome(t)
			m := chromeTestModel(t, 100, 40)
			profileTestLang(t, m, tc.lang)

			if cmd := m.profileCommand(nil); cmd != nil {
				t.Fatalf("profileCommand(nil) = %v, want nil（它只弹窗，不发起异步动作）", cmd)
			}
			if m.dialogStack.Len() != 1 {
				t.Fatalf("dialogStack.Len() = %d, want 1", m.dialogStack.Len())
			}
			d, ok := m.dialogStack.Top().(*components.ProfileSelectDialog)
			if !ok {
				t.Fatalf("栈顶 = %T, want *components.ProfileSelectDialog", m.dialogStack.Top())
			}
			// 入栈前必须 SetBounds：漏设时 View() 会因 width<40 返回空串（见组件测试）。
			if w, h := d.Bounds(); w != m.termWidth || h != m.termHeight {
				t.Errorf("bounds = (%d,%d), want (%d,%d)", w, h, m.termWidth, m.termHeight)
			}

			out := stripANSI(d.View())
			if !strings.Contains(out, config.DefaultProfileName) {
				t.Errorf("面板没有 default 行：\n%s", out)
			}
			if !strings.Contains(out, tc.note) {
				t.Errorf("全新 home 下 default 行应带完整的未创建标注 %q：\n%s", tc.note, out)
			}
			if !strings.Contains(out, tc.title) {
				t.Errorf("界面语言 %q 下标题应为 %q：\n%s", tc.lang, tc.title, out)
			}
		})
	}
}

// TestProfileCommandWiringFromBothPrefixes 斜杠与冒号必须都进同一个入口：注册表有两份，漏了斜杠分支就退化成搜索。
func TestProfileCommandWiringFromBothPrefixes(t *testing.T) {
	home := tuiProfileHome(t)

	m := chromeTestModel(t, 100, 40)
	if cmd := m.processCommand("/profile"); cmd != nil {
		t.Errorf("/profile 返回了 cmd %v, want nil", cmd)
	}
	if m.dialogStack.Len() != 1 {
		t.Fatalf("/profile 没有打开面板（%d 层）", m.dialogStack.Len())
	}
	m.dialogStack.Pop()

	if cmd := m.processCommand(":profile"); cmd != nil {
		t.Errorf(":profile 返回了 cmd %v, want nil", cmd)
	}
	if m.dialogStack.Len() != 1 {
		t.Fatalf(":profile 没有打开面板（%d 层）", m.dialogStack.Len())
	}
	m.dialogStack.Pop()

	seedProfileToml(t, home, "work")
	if cmd := m.processCommand("/profile work"); cmd != nil {
		t.Errorf("/profile work 返回了 cmd %v, want nil", cmd)
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("/profile work 不该弹面板，却有 %d 层", m.dialogStack.Len())
	}
	if got := readActiveProfilePreference(t, home); got != "work" {
		t.Errorf("active_profile = %q, want work", got)
	}
}

// TestProfileCommandSwitchesToExistingProfile 有参直接切：落盘 + 说清生效时机（只说"已切换"会以为配置已换）。
func TestProfileCommandSwitchesToExistingProfile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lang    Language
		restart string
	}{
		{name: "chinese", lang: LangChinese, restart: "重启"},
		{name: "english", lang: LangEnglish, restart: "restart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := tuiProfileHome(t)
			seedProfileToml(t, home, "work")

			m := chromeTestModel(t, 100, 40)
			profileTestLang(t, m, tc.lang)
			m.profileCommand([]string{"work"})

			if got := readActiveProfilePreference(t, home); got != "work" {
				t.Errorf("active_profile = %q, want work", got)
			}
			if !strings.Contains(m.infoMsg, "work") {
				t.Errorf("infoMsg = %q, want it to name the selected profile", m.infoMsg)
			}
			if !strings.Contains(m.infoMsg, tc.restart) {
				t.Errorf("infoMsg = %q, want it to say the change applies after a %q", m.infoMsg, tc.restart)
			}
		})
	}
}

// TestProfileCommandRejectsMissingProfile 命名档必须已经存在：允许选中空档会让下次启动凭空生成模板，用户却以为切到了自己的。
func TestProfileCommandRejectsMissingProfile(t *testing.T) {
	home := tuiProfileHome(t)
	m := chromeTestModel(t, 100, 40)
	profileTestLang(t, m, LangChinese)

	m.profileCommand([]string{"nosuch"})

	if _, err := os.Stat(tuiActiveProfilePath(t, home)); !os.IsNotExist(err) {
		t.Fatalf("拒绝了不存在的档却写了偏好文件（stat err = %v）", err)
	}
	if !strings.Contains(m.infoMsg, "profile create") {
		t.Errorf("infoMsg = %q, want it to point at `yagent profile create`", m.infoMsg)
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("有参形态不该弹面板，却有 %d 层", m.dialogStack.Len())
	}
}

// TestProfileCommandRejectsInvalidName 非法名字在写盘之前就被拒，且提示里带上原样输入。
func TestProfileCommandRejectsInvalidName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lang  Language
		input string
		want  string
	}{
		{name: "traversal zh", lang: LangChinese, input: "../evil", want: "非法档名"},
		{name: "traversal en", lang: LangEnglish, input: "../evil", want: "Invalid profile name"},
		{name: "dotfile", lang: LangChinese, input: ".hidden", want: "非法档名"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := tuiProfileHome(t)
			m := chromeTestModel(t, 100, 40)
			profileTestLang(t, m, tc.lang)

			m.profileCommand([]string{tc.input})

			if _, err := os.Stat(tuiActiveProfilePath(t, home)); !os.IsNotExist(err) {
				t.Fatalf("非法名 %q 却写了偏好文件（stat err = %v）", tc.input, err)
			}
			if !strings.Contains(m.infoMsg, tc.want) {
				t.Errorf("infoMsg = %q, want it to contain %q", m.infoMsg, tc.want)
			}
		})
	}
}

// TestProfileCommandDefaultClearsPreference "切回 default" = 删偏好文件；内置档没有 config.toml 也必须成功。
func TestProfileCommandDefaultClearsPreference(t *testing.T) {
	home := tuiProfileHome(t)
	if err := config.WriteActiveProfile(filepath.Join(home, ".yagent"), "work"); err != nil {
		t.Fatalf("seed preference: %v", err)
	}
	// 刻意不造 default 的 config.toml：内置档豁免文件存在性检查。
	m := chromeTestModel(t, 100, 40)
	profileTestLang(t, m, LangChinese)

	m.profileCommand([]string{config.DefaultProfileName})

	if _, err := os.Stat(tuiActiveProfilePath(t, home)); !os.IsNotExist(err) {
		t.Fatalf("切回 default 之后偏好文件仍在（stat err = %v）", err)
	}
	if got := readActiveProfilePreference(t, home); got != "" {
		t.Errorf("active_profile = %q, want the empty string", got)
	}
	if !strings.Contains(m.infoMsg, config.DefaultProfileName) {
		t.Errorf("infoMsg = %q, want it to name default", m.infoMsg)
	}
}

// TestProfileDialogConfirmAppliesSelection 面板确认那条链路：出栈 + 落盘 + 提示；只造一个命名档，数字键 2 就是 work。
func TestProfileDialogConfirmAppliesSelection(t *testing.T) {
	home := tuiProfileHome(t)
	seedProfileToml(t, home, "work")

	m := chromeTestModel(t, 100, 40)
	profileTestLang(t, m, LangChinese)
	m.profileCommand(nil)
	if m.dialogStack.Len() != 1 {
		t.Fatalf("面板没有打开（%d 层）", m.dialogStack.Len())
	}

	if _, _, handled := m.handleDialogStackKey(keyMsgFor("2")); !handled {
		t.Fatal("数字键没有被对话框层消费")
	}

	if m.dialogStack.Len() != 0 {
		t.Errorf("确认后对话框没有收起，剩余 %d 层", m.dialogStack.Len())
	}
	if got := readActiveProfilePreference(t, home); got != "work" {
		t.Errorf("active_profile = %q, want work", got)
	}
	if !strings.Contains(m.infoMsg, "work") || !strings.Contains(m.infoMsg, "重启") {
		t.Errorf("infoMsg = %q, want the name plus the restart hint", m.infoMsg)
	}
}

// TestProfileDialogCancelWritesNothing 取消必须什么都不写：这条是"面板只是选择器"的闸门。
func TestProfileDialogCancelWritesNothing(t *testing.T) {
	home := tuiProfileHome(t)
	seedProfileToml(t, home, "work")

	m := chromeTestModel(t, 100, 40)
	profileTestLang(t, m, LangChinese)
	m.profileCommand(nil)

	if _, _, handled := m.handleDialogStackKey(keyMsgFor("esc")); !handled {
		t.Fatal("Esc 没有被对话框层消费")
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("Esc 之后面板还在（%d 层）", m.dialogStack.Len())
	}
	if _, err := os.Stat(tuiActiveProfilePath(t, home)); !os.IsNotExist(err) {
		t.Fatalf("取消却写了偏好文件（stat err = %v）", err)
	}
	if m.infoMsg != "" {
		t.Errorf("infoMsg = %q, want it untouched on cancel", m.infoMsg)
	}
}

// TestApplyProfileSelectionKeepsRuntimeUntouched 方案 A 的三条铁律逐条断言：m.com.Config 指针
// 不变、client.ConfigPath 不变、~/.yagent 下除 active_profile 外零改动 —— 破了就是热切换。
func TestApplyProfileSelectionKeepsRuntimeUntouched(t *testing.T) {
	home := tuiProfileHome(t)
	workPath := seedProfileToml(t, home, "work")
	seedProfileToml(t, home, "infra")

	cfg := &config.Config{}
	client := &llm.Client{Config: cfg, ConfigPath: workPath}
	assistant, err := app.NewYagent(client)
	if err != nil {
		t.Fatalf("NewYagent: %v", err)
	}

	m := chromeTestModel(t, 100, 40)
	m.assistant = assistant
	m.com = &common.Common{Config: cfg}
	profileTestLang(t, m, LangChinese)

	configPtr := m.com.Config
	configPath := client.ConfigPath
	before := yagentTreeSnapshot(t, home)

	m.applyProfileSelection("infra")

	if m.com.Config != configPtr {
		t.Error("m.com.Config 指针被换掉了：配置被热切换了（工具引擎 / 六个 Agent / MCP 都还持着启动那一刻的旧值）")
	}
	if client.ConfigPath != configPath {
		t.Errorf("client.ConfigPath = %q, want %q unchanged", client.ConfigPath, configPath)
	}
	if got := readActiveProfilePreference(t, home); got != "infra" {
		t.Errorf("active_profile = %q, want infra", got)
	}
	// 本次进程还跑在 work 上：提示必须点明这一点，不能只报"已切换"。
	if !strings.Contains(m.infoMsg, "本次进程继续使用 work") {
		t.Errorf("infoMsg = %q, want the old profile named as still in use", m.infoMsg)
	}

	after := yagentTreeSnapshot(t, home)
	for path, sig := range after {
		if path == "active_profile" {
			continue
		}
		old, existed := before[path]
		if !existed {
			t.Errorf("applyProfileSelection 新建了 %s（只允许写 active_profile）", path)
			continue
		}
		if old != sig {
			t.Errorf("%s 被改写了（只允许写 active_profile）", path)
		}
	}
	for path := range before {
		if path == "active_profile" {
			continue
		}
		if _, stillThere := after[path]; !stillThere {
			t.Errorf("applyProfileSelection 删除了 %s（只允许写 active_profile）", path)
		}
	}
}

// TestActiveProfileNameChain "本次进程在用哪个档"的兜底链：client.ConfigPath → 偏好文件 → default。
func TestActiveProfileNameChain(t *testing.T) {
	t.Run("config path decides", func(t *testing.T) {
		home := tuiProfileHome(t)
		workPath := seedProfileToml(t, home, "work")
		// 偏好文件写的是另一个档：ConfigPath 必须压过它（--config 可以指向任意文件名）。
		if err := config.WriteActiveProfile(filepath.Join(home, ".yagent"), "infra"); err != nil {
			t.Fatalf("seed preference: %v", err)
		}
		client := &llm.Client{Config: &config.Config{}, ConfigPath: workPath}
		assistant, err := app.NewYagent(client)
		if err != nil {
			t.Fatalf("NewYagent: %v", err)
		}
		m := chromeTestModel(t, 100, 40)
		m.assistant = assistant

		if got := m.activeProfileName(); got != "work" {
			t.Errorf("activeProfileName() = %q, want work (ConfigPath is the runtime source of truth)", got)
		}
	})

	t.Run("preference when config path is empty", func(t *testing.T) {
		home := tuiProfileHome(t)
		if err := config.WriteActiveProfile(filepath.Join(home, ".yagent"), "infra"); err != nil {
			t.Fatalf("seed preference: %v", err)
		}
		m := chromeTestModel(t, 100, 40)

		if got := m.activeProfileName(); got != "infra" {
			t.Errorf("activeProfileName() = %q, want infra", got)
		}
	})

	t.Run("default when nothing is set", func(t *testing.T) {
		tuiProfileHome(t)
		m := chromeTestModel(t, 100, 40)

		if got := m.activeProfileName(); got != config.DefaultProfileName {
			t.Errorf("activeProfileName() = %q, want default", got)
		}
	})

	t.Run("nil client falls back to preference", func(t *testing.T) {
		home := tuiProfileHome(t)
		if err := config.WriteActiveProfile(filepath.Join(home, ".yagent"), "work"); err != nil {
			t.Fatalf("seed preference: %v", err)
		}
		m := chromeTestModel(t, 100, 40)
		m.assistant = &app.Yagent{} // GetClient() 返回 nil，必须走兜底而不是 panic

		if got := m.activeProfileName(); got != "work" {
			t.Errorf("activeProfileName() = %q, want work", got)
		}
	})
}

// TestApplyProfileSelectionReportsOldProfileBeforeWrite 钉住 current := m.activeProfileName()
// 必须在 WriteActiveProfile 之前：写反时提示会变成"本次进程继续使用 infra — 重启后使用 infra"。
func TestApplyProfileSelectionReportsOldProfileBeforeWrite(t *testing.T) {
	home := tuiProfileHome(t)
	seedProfileToml(t, home, "infra")
	// 偏好文件里是 work（work.toml 是否存在无关紧要：这条用例只关心"写入前读到什么"）。
	if err := config.WriteActiveProfile(filepath.Join(home, ".yagent"), "work"); err != nil {
		t.Fatalf("seed preference: %v", err)
	}

	// ConfigPath 为空：activeProfileName() 会回落到偏好文件，即 work。
	client := &llm.Client{Config: &config.Config{}}
	assistant, err := app.NewYagent(client)
	if err != nil {
		t.Fatalf("NewYagent: %v", err)
	}
	m := chromeTestModel(t, 100, 40)
	m.assistant = assistant
	profileTestLang(t, m, LangChinese)

	m.applyProfileSelection("infra")

	if got := readActiveProfilePreference(t, home); got != "infra" {
		t.Fatalf("active_profile = %q, want infra", got)
	}
	if !strings.Contains(m.infoMsg, "本次进程继续使用 work") {
		t.Errorf("infoMsg = %q, want the pre-write profile (work) named as still in use", m.infoMsg)
	}
	if strings.Contains(m.infoMsg, "本次进程继续使用 infra") {
		t.Error("提示里把新档当成\"本次进程在用\"：current 读晚了，顺序写反了")
	}
}

// tuiProfileFilePath 返回 <configDir>/<name>.toml 的期望路径：刻意自己算一遍，不复用被测代码的返回值。
func tuiProfileFilePath(t *testing.T, name string) string {
	t.Helper()
	path, err := config.ProfileConfigPath(config.ConfigDir(), name)
	if err != nil {
		t.Fatalf("ProfileConfigPath(%q): %v", name, err)
	}
	return path
}

// addedYagentPaths 列出 after 里有、before 里没有的相对路径 —— "改了文件但个数没变"只有它抓得到。
func addedYagentPaths(before, after map[string]string) []string {
	added := make([]string, 0, len(after))
	for path := range after {
		if _, ok := before[path]; !ok {
			added = append(added, path)
		}
	}
	return added
}

// TestProfileCommandCreateFromTemplate 全新机器上 `:profile create work`：用内置模板建出 work.toml，运行期状态原样。
func TestProfileCommandCreateFromTemplate(t *testing.T) {
	for _, tc := range []struct {
		name string
		lang Language
		want []string
	}{
		{name: "chinese", lang: LangChinese, want: []string{"已创建配置档 work", "内置模板", ":profile", "重启"}},
		{name: "english", lang: LangEnglish, want: []string{`created profile "work"`, "built-in template", ":profile", "restart"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := tuiProfileHome(t)

			cfg := &config.Config{}
			activePath := tuiProfileFilePath(t, config.DefaultProfileName)
			client := &llm.Client{Config: cfg, ConfigPath: activePath}
			assistant, err := app.NewYagent(client)
			if err != nil {
				t.Fatalf("NewYagent: %v", err)
			}

			m := chromeTestModel(t, 100, 40)
			m.assistant = assistant
			m.com = &common.Common{Config: cfg}
			profileTestLang(t, m, tc.lang)

			configPtr := m.com.Config
			before := yagentTreeSnapshot(t, home)

			if cmd := m.profileCommand([]string{"create", "work"}); cmd != nil {
				t.Fatalf("profileCommand(create work) = %v, want nil（建档是同步的磁盘操作，不起异步动作）", cmd)
			}

			created := tuiProfileFilePath(t, "work")
			data, err := os.ReadFile(created)
			if err != nil {
				t.Fatalf("work 档没有被创建（%v）", err)
			}
			// 内容来自内嵌模板：抽样一个模板必有的键（字节级比对在 config 包那侧）。
			if !strings.Contains(string(data), "use_provider") {
				t.Errorf("新建的档不像模板内容：%q", string(data))
			}
			if perm := fileMode(t, created); perm != 0o600 {
				t.Errorf("新建档权限 = %o, want 600（里面有明文 api_key）", perm)
			}

			for _, want := range tc.want {
				if !strings.Contains(m.infoMsg, want) {
					t.Errorf("infoMsg = %q, want it to contain %q", m.infoMsg, want)
				}
			}

			if got := readActiveProfilePreference(t, home); got != "" {
				t.Errorf("active_profile = %q, want it untouched（create 不自动选中）", got)
			}
			// 方案 A：运行期状态一个字都不许动。
			if m.com.Config != configPtr {
				t.Error("m.com.Config 指针被换掉了：create 热切换了配置")
			}
			if client.ConfigPath != activePath {
				t.Errorf("client.ConfigPath = %q, want %q unchanged", client.ConfigPath, activePath)
			}
			if m.dialogStack.Len() != 0 {
				t.Errorf("create 不该弹面板，却有 %d 层", m.dialogStack.Len())
			}

			added := addedYagentPaths(before, yagentTreeSnapshot(t, home))
			if len(added) != 1 || added[0] != filepath.Join("config", "work.toml") {
				t.Errorf("新增条目 = %v, want exactly [config/work.toml]", added)
			}
		})
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return st.Mode().Perm()
}

// TestProfileCommandCreateFromNamedSource `from <src>` 抄的是指定档的**字节**，并钉住 `:` 前缀也认得带参形态。
func TestProfileCommandCreateFromNamedSource(t *testing.T) {
	home := tuiProfileHome(t)
	seedProfileToml(t, home, "infra")

	m := chromeTestModel(t, 100, 40)
	profileTestLang(t, m, LangChinese)

	if cmd := m.processCommand(":profile create work from infra"); cmd != nil {
		t.Fatalf("`:profile create work from infra` 返回了 cmd %v, want nil", cmd)
	}

	data, err := os.ReadFile(tuiProfileFilePath(t, "work"))
	if err != nil {
		t.Fatalf("work 档没有被创建（%v）", err)
	}
	if string(data) != "# profile infra\n" {
		t.Errorf("work 内容 = %q, want infra 的字节", data)
	}
	if !strings.Contains(m.infoMsg, "infra") {
		t.Errorf("infoMsg = %q, want it to name the source profile", m.infoMsg)
	}
	if got := readActiveProfilePreference(t, home); got != "" {
		t.Errorf("active_profile = %q, want it untouched", got)
	}
}

// TestProfileCommandCreateAcceptsDoubleDashFrom `--from` 与 `from` 等价，顺带钉住 `/` 前缀那条注册表。
func TestProfileCommandCreateAcceptsDoubleDashFrom(t *testing.T) {
	home := tuiProfileHome(t)
	seedProfileToml(t, home, "infra")

	m := chromeTestModel(t, 100, 40)
	profileTestLang(t, m, LangEnglish)

	if cmd := m.processCommand("/profile create work --from infra"); cmd != nil {
		t.Fatalf("`/profile create work --from infra` 返回了 cmd %v, want nil", cmd)
	}
	data, err := os.ReadFile(tuiProfileFilePath(t, "work"))
	if err != nil {
		t.Fatalf("work 档没有被创建（%v）", err)
	}
	if string(data) != "# profile infra\n" {
		t.Errorf("work 内容 = %q, want infra 的字节", data)
	}
	if !strings.Contains(m.infoMsg, `copied from "infra"`) {
		t.Errorf("infoMsg = %q, want it to say what was copied", m.infoMsg)
	}
}

// TestProfileCommandCreateRejectsExisting 已存在时明确说"不会覆盖"，且原文件不被改写。
func TestProfileCommandCreateRejectsExisting(t *testing.T) {
	for _, tc := range []struct {
		name string
		lang Language
		want string
	}{
		{name: "chinese", lang: LangChinese, want: "已存在"},
		{name: "english", lang: LangEnglish, want: "already exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := tuiProfileHome(t)
			workPath := seedProfileToml(t, home, "work")

			m := chromeTestModel(t, 100, 40)
			profileTestLang(t, m, tc.lang)
			before := yagentTreeSnapshot(t, home)
			permBefore := fileMode(t, workPath)

			m.profileCommand([]string{"create", "work"})

			if !strings.Contains(m.infoMsg, tc.want) {
				t.Errorf("infoMsg = %q, want it to contain %q", m.infoMsg, tc.want)
			}
			data, err := os.ReadFile(workPath)
			if err != nil {
				t.Fatalf("read work: %v", err)
			}
			if string(data) != "# profile work\n" {
				t.Errorf("已存在的档被改写了：%q", data)
			}
			if got := fileMode(t, workPath); got != permBefore {
				t.Errorf("已存在的档权限从 %o 变成 %o", permBefore, got)
			}
			if added := addedYagentPaths(before, yagentTreeSnapshot(t, home)); len(added) != 0 {
				t.Errorf("失败的 create 新增了 %v, want none", added)
			}
		})
	}
}

// TestProfileCommandCreateUsageErrors 参数写错要回**用法行**、不 panic、不建文件（`create work from` 缺源值时最易被静默忽略）。
func TestProfileCommandCreateUsageErrors(t *testing.T) {
	cases := [][]string{
		{"create"},
		{"create", "work", "from"},
		{"create", "work", "--from"},
		{"create", "work", "from", "base", "extra"},
		{"create", "work", "--from=base"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := tuiProfileHome(t)
			m := chromeTestModel(t, 100, 40)
			profileTestLang(t, m, LangChinese)
			before := yagentTreeSnapshot(t, home)

			m.profileCommand(args)

			if !strings.Contains(m.infoMsg, "用法：:profile create") {
				t.Errorf("infoMsg = %q, want the usage line", m.infoMsg)
			}
			if added := addedYagentPaths(before, yagentTreeSnapshot(t, home)); len(added) != 0 {
				t.Errorf("参数错误却建出了 %v", added)
			}
		})
	}
}

// TestProfileCommandCreateRejectsInvalidName 非法名在写盘之前就被拒，且 $HOME 下零新增。
func TestProfileCommandCreateRejectsInvalidName(t *testing.T) {
	for _, tc := range []struct {
		name string
		lang Language
		want string
	}{
		{name: "chinese", lang: LangChinese, want: "非法档名或参数"},
		{name: "english", lang: LangEnglish, want: "invalid profile name or arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := tuiProfileHome(t)
			m := chromeTestModel(t, 100, 40)
			profileTestLang(t, m, tc.lang)
			before := yagentTreeSnapshot(t, home)

			m.profileCommand([]string{"create", "../evil"})

			if !strings.Contains(m.infoMsg, tc.want) {
				t.Errorf("infoMsg = %q, want it to contain %q", m.infoMsg, tc.want)
			}
			if added := addedYagentPaths(before, yagentTreeSnapshot(t, home)); len(added) != 0 {
				t.Errorf("非法名却新建了 %v", added)
			}
			if _, err := os.Stat(filepath.Join(home, ".yagent", "evil.toml")); !os.IsNotExist(err) {
				t.Errorf("越界路径被写出来了（stat err = %v）", err)
			}
		})
	}
}

// TestProfileCommandCreateRejectsMissingSource 源档不存在与参数写错是两类失败，这里钉住源缺失的提示。
func TestProfileCommandCreateRejectsMissingSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		lang Language
		want string
	}{
		{name: "chinese", lang: LangChinese, want: "源配置档不存在"},
		{name: "english", lang: LangEnglish, want: "source profile does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := tuiProfileHome(t)
			m := chromeTestModel(t, 100, 40)
			profileTestLang(t, m, tc.lang)
			before := yagentTreeSnapshot(t, home)

			m.profileCommand([]string{"create", "work", "from", "ghost"})

			if !strings.Contains(m.infoMsg, tc.want) {
				t.Errorf("infoMsg = %q, want it to contain %q", m.infoMsg, tc.want)
			}
			if added := addedYagentPaths(before, yagentTreeSnapshot(t, home)); len(added) != 0 {
				t.Errorf("源缺失却新建了 %v", added)
			}
		})
	}
}
