package main

// `yagent profile` 子命令树：list / create / delete / path / use。
// 与 `yagent plasma` 同形：**不装配 Agent**（不起 MCP、不连 codeseek、不进 TUI），只碰磁盘上的 config.toml。
// 输出契约：结果一律 stdout、错误一律 stderr；退出码 0 成功，2 = 用法/名字问题，1 = 操作失败。

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"yagent/internal/config"

	"github.com/spf13/cobra"
)

// profileFromFlag 是 `profile create --from` 的落点。
var profileFromFlag string

var profileCmd = &cobra.Command{
	Use:   "profile",
	Short: "Inspect and manage config profiles (one whole config.toml each)",
	Long: `A profile is a complete config.toml file — switching profiles switches the whole file.

Layout (flat, no inheritance):

  default            -> ~/.yagent/config/config.toml   (the historical path)
  <name>             -> ~/.yagent/config/<name>.toml

Select one with --profile/-P <name> or YAGENT_PROFILE; --config still wins over both.
With neither, ~/.yagent/active_profile decides (written by "yagent profile use <name>")
and it sits above nothing but the built-in default. Nothing is hot-reloaded — the
selection takes effect on the next launch.
Profile operations never re-encode a TOML file: create copies bytes, nothing is rewritten.`,
}

var profileListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List profiles; the one this process would use is marked with *",
	Args:    usageArgs(cobra.NoArgs),
	Run: func(cmd *cobra.Command, args []string) {
		failProfile(runProfileList(os.Stdout))
	},
}

var profileCreateCmd = &cobra.Command{
	Use:   "create <name>",
	Short: "Create a profile (copied from default, or from --from, or from the built-in template)",
	Args:  usageArgs(cobra.ExactArgs(1)),
	Run: func(cmd *cobra.Command, args []string) {
		failProfile(runProfileCreate(os.Stdout, args[0], profileFromFlag))
	},
}

var profileDeleteCmd = &cobra.Command{
	Use:   "delete <name>",
	Short: "Delete a profile file (default is built in and cannot be deleted)",
	Args:  usageArgs(cobra.ExactArgs(1)),
	Run: func(cmd *cobra.Command, args []string) {
		failProfile(runProfileDelete(os.Stdout, args[0]))
	},
}

var profilePathCmd = &cobra.Command{
	Use:   "path [name]",
	Short: "Print the absolute path of a profile (no argument: the active one)",
	Args:  usageArgs(cobra.MaximumNArgs(1)),
	Run: func(cmd *cobra.Command, args []string) {
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		failProfile(runProfilePath(os.Stdout, name))
	},
}

var profileUseCmd = &cobra.Command{
	Use:   "use <name>",
	Short: "Select the profile the next launch uses (persisted in ~/.yagent/active_profile)",
	Long: `Write <name> into ~/.yagent/active_profile, which sits right below $YAGENT_PROFILE in
the resolution chain:

  --config/-c > --profile/-P > $YAGENT_PROFILE > ~/.yagent/active_profile > default

"use default" deletes the file instead of writing "default": a missing file already
means "no preference", so the two states never diverge. Nothing is hot-reloaded —
the selected profile takes effect on the next launch.`,
	Args: usageArgs(cobra.ExactArgs(1)),
	Run: func(cmd *cobra.Command, args []string) {
		failProfile(runProfileUse(os.Stdout, args[0]))
	},
}

// runProfileUse 把 name 写成持久化偏好（下次启动生效）。
// 命名档的文件必须已存在（否则下次启动会凭空生成一份模板）；default 是内置档，无需文件存在。
func runProfileUse(out io.Writer, name string) error {
	dir := profileConfigDir()

	// 与 create/delete 同一条：原样校验，空串是用法错误而不是 default。
	name = strings.TrimSpace(name)
	if err := config.ValidateProfileName(name); err != nil {
		return newUsageError("%v", err)
	}
	path, err := config.ProfileConfigPath(dir, name)
	if err != nil {
		return newUsageError("%v", err)
	}

	if name != config.DefaultProfileName {
		exists, err := profileFileExists(dir, name)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("profile %q does not exist: %s (run `yagent profile create %s` first)",
				name, path, name)
		}
	}

	if err := config.WriteActiveProfile(config.HomeDir(), name); err != nil {
		return err
	}

	if name == config.DefaultProfileName {
		// 成功语要说清"清掉了偏好"，否则 use default 与 use work 的输出长得一样。
		fmt.Fprintf(out, "active profile cleared (back to %q) — takes effect on the next launch\n", name)
		return nil
	}
	fmt.Fprintf(out, "active profile set to %q (%s) — takes effect on the next launch\n", name, path)
	return nil
}

// failProfile：*usageError → 2，其余 → 1（不复用 failPlasma，那会把 "yagent plasma: " 前缀打过来）。
func failProfile(err error) {
	if err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "yagent profile: %v\n", err)
	if isUsageError(err) {
		os.Exit(2)
	}
	os.Exit(1)
}

// isUsageError 报告 err 是否属于"改命令行就能修好"的那一类（退出码 2）。
// 单独抽出来给 main 用：flag 解析错误发生在 Run 之前，到不了 failProfile。
func isUsageError(err error) bool {
	var ue *usageError
	return errors.As(err, &ue)
}

// usageArgs 把 cobra 的位置参数校验器包成用法错误（Args 校验与 FlagErrorFunc 两个机制各包一次）。
func usageArgs(validate cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := validate(cmd, args); err != nil {
			return newUsageError("%v", err)
		}
		return nil
	}
}

// activeProfileName 是本次进程真正会用哪个档：有 --config 时从它的路径反推，
// 否则复用启动同一条优先级链（--profile → $YAGENT_PROFILE → active_profile → default），
// `profile list` 的 `*` 因此自动跟随 `profile use`。
func activeProfileName() (string, error) {
	if configPathFlag != "" {
		return config.ProfileNameFromPath(configPathFlag), nil
	}
	return resolveProfileName()
}

// runProfileList 打印目录里所有可用的档。default 是**内置档**，config.toml 还没生成时也列出来；
// 命名档不做这个特判（文件不在就是不在，凭空列出会让人以为 --profile <name> 能用）。
func runProfileList(out io.Writer) error {
	dir := profileConfigDir()
	names, err := config.ProfileNamesInDir(dir)
	if err != nil {
		return err
	}

	active, err := activeProfileName()
	if err != nil {
		return err
	}

	defaultCreated, err := profileFileExists(dir, config.DefaultProfileName)
	if err != nil {
		return err
	}
	if !defaultCreated && !containsProfile(names, config.DefaultProfileName) {
		names = append([]string{config.DefaultProfileName}, names...)
	}

	for _, name := range names {
		path, err := config.ProfileConfigPath(dir, name)
		if err != nil {
			return err
		}
		marker := " "
		if name == active {
			marker = "*"
		}
		// 标注接在路径后面，%-16s 的列对齐不受影响。
		note := ""
		if name == config.DefaultProfileName && !defaultCreated {
			note = " (not created yet — run `yagent setup`)"
		}
		fmt.Fprintf(out, "%s %-16s %s%s\n", marker, name, path, note)
	}
	return nil
}

// containsProfile 判断档名是否已在列表里：`default.toml` 会被 ProfileNamesInDir 归成 default，不能再补一行。
func containsProfile(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

// profileFileExists 报告某个档的文件是否已落盘：目录不存在算不存在，
// 其它 IO 错误照样上报 —— 当成"不存在"会让我们去覆盖一份读不到的文件。
func profileFileExists(dir, name string) (bool, error) {
	path, err := config.ProfileConfigPath(dir, name)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(path); err == nil {
		return true, nil
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("stat %s: %w", path, err)
	}
	return false, nil
}

// runProfileCreate 建一份新档；全部判定都在 config.CreateProfile，CLI 与 TUI 因此共用同一份实现。
// 这里只剩 CLI 专属的两件事：退出码 2 的映射，以及成功才往 stdout 写一行（这行会被脚本读）。
func runProfileCreate(out io.Writer, name, from string) error {
	name = strings.TrimSpace(name)
	path, source, err := config.CreateProfile(profileConfigDir(), name, from)
	if err != nil {
		return profileCreateError(err)
	}
	fmt.Fprintf(out, "created profile %q (%s): %s\n", name, profileCreateNote(source, from), path)
	return nil
}

// profileCreateNote 说明这份新档的内容从哪来。三条来源各有一句固定措辞，
// 其中 --from default 在全新机器上必须点名 default（否则用户以为抄到的是一份空配置）。
func profileCreateNote(source, from string) string {
	if source != "" {
		return fmt.Sprintf("copied from %q", source)
	}
	if strings.TrimSpace(from) == config.DefaultProfileName {
		return "default has not been created yet; used the built-in template"
	}
	return "from the built-in template"
}

// profileCreateError 按错误类型（*config.ProfileUsageError）而不是匹配错误文本分类退出码：
// 文本随时会改，退出码会被脚本依赖。
func profileCreateError(err error) error {
	var usage *config.ProfileUsageError
	if errors.As(err, &usage) {
		return newUsageError("%v", err)
	}
	return err
}

// runProfileDelete 删一份档：default 拒删、不存在报错、删当前档只警告。
// "删当前档仍然执行"是刻意的：下次启动会自动生成新的 default，警告说清后果比拦住更诚实。
func runProfileDelete(out io.Writer, name string) error {
	dir := profileConfigDir()

	// 与 create 同一条：原样校验，空串是用法错误而不是 default。
	name = strings.TrimSpace(name)
	if err := config.ValidateProfileName(name); err != nil {
		return newUsageError("%v", err)
	}
	if name == config.DefaultProfileName {
		return newUsageError("refusing to delete %q: it is the built-in profile that owns config.toml", name)
	}
	target, err := config.ProfileConfigPath(dir, name)
	if err != nil {
		return newUsageError("%v", err)
	}

	if _, statErr := os.Stat(target); statErr != nil {
		if os.IsNotExist(statErr) {
			return fmt.Errorf("profile %q does not exist: %s", name, target)
		}
		return fmt.Errorf("stat %s: %w", target, statErr)
	}

	if active, err := activeProfileName(); err == nil && active == name {
		fmt.Fprintf(os.Stderr,
			"yagent profile: warning: %q is the active profile — the next launch falls back to %q\n",
			name, config.DefaultProfileName)
	}

	if err := os.Remove(target); err != nil {
		return fmt.Errorf("delete %s: %w", target, err)
	}
	fmt.Fprintf(out, "deleted profile %q (%s)\n", name, target)
	return nil
}

// runProfilePath 打印绝对路径（无参数 = 本次进程会加载的那份）；不检查文件是否存在 ——
// 它的用途是脚本化，存在性是 create/delete 的事。
func runProfilePath(out io.Writer, name string) error {
	var path string
	if name == "" {
		resolved, _, err := resolveConfigPath(false)
		if err != nil {
			return err
		}
		path = resolved
	} else {
		name = strings.TrimSpace(name)
		if err := config.ValidateProfileName(name); err != nil {
			return newUsageError("%v", err)
		}
		resolved, err := config.ProfileConfigPath(profileConfigDir(), name)
		if err != nil {
			return newUsageError("%v", err)
		}
		path = resolved
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve absolute path for %s: %w", path, err)
	}
	fmt.Fprintln(out, abs)
	return nil
}

func init() {
	profileCreateCmd.Flags().StringVar(&profileFromFlag, "from", "",
		"copy an existing profile instead of the built-in template")

	// flag 解析错误（`profile create -x`）在 cobra 解析阶段抛出，绕过名字校验而落成退出码 1；
	// 包成 *usageError 交给 main 翻成 2。只设在 profileCmd 上（FlagErrorFunc 沿父链查找），
	// 设到 rootCmd 会顺手改掉 plasma 等既有子命令的退出码行为。
	profileCmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return newUsageError("%v", err)
	})

	profileCmd.AddCommand(profileListCmd, profileCreateCmd, profileDeleteCmd, profilePathCmd, profileUseCmd)
	rootCmd.AddCommand(profileCmd)
}
