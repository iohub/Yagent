package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"yagent/internal/agents"
	"yagent/internal/app"
	"yagent/internal/config"
	"yagent/internal/datamanager"
	"yagent/internal/http"
	"yagent/internal/llm"
	"yagent/internal/logging"
	messaging "yagent/internal/messaging"
	tuiMsg "yagent/internal/messaging/consumers"
	"yagent/internal/models"
	"yagent/internal/sandbox"
	"yagent/internal/shutdown"
	"yagent/internal/tools"
	"yagent/internal/tui"
	"yagent/internal/util"

	"github.com/spf13/cobra"
)

var (
	taskFile       string
	taskPrompt     string
	disableAgents  string
	httpPort       int
	yoloMode       bool
	fullYoloMode   bool
	forceQuit      bool
	configPathFlag string
	// --profile/-P 与 --config 同时给出时 --config 胜出；短名用大写 -P（-p 已是 --prompt）。
	profileFlag string
)

var rootCmd = &cobra.Command{
	Use:   "yagent",
	Short: "Yagent - AI-powered coding assistant",
	Long: `Yagent is an AI-powered coding assistant that can run in
terminal UI mode or HTTP server mode.`,
	Run: func(cmd *cobra.Command, args []string) {
		if taskPrompt != "" {
			runPrompt(taskPrompt, disableAgents)
		} else {
			runTUI(taskFile, disableAgents)
		}
	},
	SilenceUsage: true,
}

var tuiCmd = &cobra.Command{
	Use:   "tui",
	Short: "Start in terminal UI mode (default)",
	Run: func(cmd *cobra.Command, args []string) {
		runTUI(taskFile, disableAgents)
	},
}

var httpCmd = &cobra.Command{
	Use:   "http",
	Short: "Start in HTTP server mode",
	Run: func(cmd *cobra.Command, args []string) {
		runHTTP(taskFile, disableAgents, httpPort)
	},
}

// setupCmd 只写 config.toml，不装配 Agent/MCP：配置坏到加载不了时"先修好再启动"是唯一顺序。
var setupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Configure LLM providers and first-run settings",
	Run: func(cmd *cobra.Command, args []string) {
		runSetup()
	},
}

func runSetup() {
	if err := logging.Init(logging.ModeTUI); err != nil {
		slog.Error("Failed to initialize logging", "error", err)
	}
	defer logging.Close()

	if !terminalAvailable() {
		fmt.Fprintln(os.Stderr, "yagent setup needs a terminal (it opens an interactive wizard)")
		fmt.Fprintln(os.Stderr, "  to edit by hand instead: docs/config-guide.md")
		os.Exit(2)
	}

	path, _, err := getConfigPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "yagent: %v\n", err)
		os.Exit(2)
	}

	// 刻意不因 loadErr 停下：配置坏了也要能进向导，NeedsSetup 会把原始错误交给向导展示。
	cfg, loadErr := llm.LoadConfig(path)
	reason, detail := config.NeedsSetup(cfg, path, false, loadErr)
	// reason 可能是 SetupNotNeeded（手动跑就是要再走一遍，比如加第二个 provider），欢迎屏不展示原因。

	saved, runErr := tui.RunSetup(path, reason, detail)
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "yagent setup: %v\n", runErr)
		os.Exit(1)
	}
	if !saved {
		fmt.Fprintln(os.Stderr, "setup exited without writing: config.toml unchanged")
		return
	}
	if _, err := llm.LoadConfig(path); err != nil {
		fmt.Fprintf(os.Stderr, "setup wrote %s, but it still fails to load:\n  %v\n", path, err)
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "saved %s — run `yagent` to start\n", path)
}

func init() {
	// 在 main() 正式初始化前静音 slog：pre-main 的日志会打花 TUI。
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo})))

	tui.InitLangManager()

	rootCmd.PersistentFlags().StringVarP(&taskFile, "taskfile", "f", "", "Load task from file")
	rootCmd.PersistentFlags().StringVarP(&taskPrompt, "prompt", "p", "", "Execute a task prompt directly (non-interactive mode)")
	rootCmd.PersistentFlags().StringVarP(&disableAgents, "disable-agents", "d", "", "Disable specified agents (comma-separated)")
	rootCmd.PersistentFlags().StringVarP(&configPathFlag, "config", "c", "", "Path to config.toml file (overrides default config path)")
	rootCmd.PersistentFlags().StringVarP(&profileFlag, "profile", "P", "", "Config profile to load (default: \"default\"; each profile is a whole config.toml)")
	httpCmd.Flags().IntVar(&httpPort, "port", 0, "HTTP server port (0 = auto-detect from 9800)")
	rootCmd.PersistentFlags().BoolVarP(&yoloMode, "yolo", "y", false, "YOLO mode: auto-approve all dangerous operations without user confirmation")
	rootCmd.PersistentFlags().BoolVarP(&fullYoloMode, "full-yolo", "Y", false, "FULL-YOLO mode: autonomous mode (implies --yolo), removes ask_user_for_help from all agents, agents make decisions independently")
	rootCmd.PersistentFlags().BoolVarP(&forceQuit, "force-quit", "Q", false, "Force quit: exit immediately without waiting for codeseek process to shut down safely")
	rootCmd.AddCommand(tuiCmd)
	rootCmd.AddCommand(httpCmd)
	rootCmd.AddCommand(setupCmd)
}

func main() {
	// Linux 沙箱的 re-exec 接缝（internal/sandbox）：helper 只能有标准流输出，所以它必须
	// 排在 RecoverPanic 与下面的 models 目录加载之前 —— 任何一行日志都会污染 bash/PTC 的
	// stderr。用 os.Exit 而不是 return：defer 同样不该在这条路上跑。
	if len(os.Args) > 1 && os.Args[1] == sandbox.HelperArg {
		os.Exit(sandbox.RunHelper(os.Args[2:]))
	}

	defer util.RecoverPanic()

	// 模型目录决定上下文窗口上限：优先 ~/.yagent/models.json，缺失或解析失败回退内嵌副本。
	catalogPath := filepath.Join(config.HomeDir(), "models.json")
	localErr := models.LoadFile(catalogPath)
	if localErr != nil {
		if !errors.Is(localErr, fs.ErrNotExist) {
			slog.Warn("Failed to load local model catalog, falling back to embedded",
				"path", catalogPath, "error", localErr)
		}
		if err := models.Load(distDataFS); err != nil {
			slog.Warn("Failed to load embedded model catalog", "error", err)
		}
	}
	// 本地缺失或 mtime 超过一周 → 后台下载并热重载；本地文件加载失败时强制重下，
	// 否则坏文件会被 mtime 判成"新鲜"而永远修不好。
	models.StartAutoUpdate(catalogPath, models.DefaultAutoUpdateURL, localErr != nil)

	if err := rootCmd.Execute(); err != nil {
		// flag 解析这类用法错误（*usageError，由各命令树的 flagErrorFunc 包装）契约是退出码 2：
		// 改命令行就能修好，与"操作失败"（1）不是一回事。
		if isUsageError(err) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func initApp() (string, error) {
	repoPath, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current working directory: %w", err)
	}
	return repoPath, nil
}

func runTUI(taskFile, disableAgents string) {
	if err := logging.Init(logging.ModeTUI); err != nil {
		slog.Error("Failed to initialize logging", "error", err)
	}
	defer logging.Close()

	repoPath, err := initApp()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	ctx := context.Background()

	config, configPath := loadConfigForStartup("tui")

	client, err := llm.NewClient(config)
	if err != nil {
		slog.Error("Failed to create client", "error", util.WrapError(ctx, err, "main::NewClient"))
		os.Exit(1)
	}
	// ConfigPath 供 TUI 把 provider 选择写回 config.toml。
	client.ConfigPath = configPath

	yagent, err := app.NewYagent(client)
	if err != nil {
		slog.Error("Failed to create coding assistant", "error", util.WrapError(ctx, err, "main::NewYagent"))
		os.Exit(1)
	}
	yagent.SetEmbeddedBinaries(distBinFS)

	if err := agents.InitToolLogger(); err != nil {
		slog.Warn("Failed to initialize tool logger", "error", err)
	}

	yagent.DisabledAgents = disableAgents
	yagent.YoloMode = yoloMode
	yagent.FullYoloMode = fullYoloMode
	yagent.ForceQuit = forceQuit
	yagent.Init(client.Engine, repoPath)

	defer yagent.Close()

	taskManager := http.NewTaskManager(nil, config.TaskTimeout)

	dataManager, err := datamanager.NewDataManager()
	if err != nil {
		slog.Error("Failed to initialize DataManager", "error", err)
	} else {
		dataManager.Start()
	}

	// 信号 → 任务取消：必须在 StartTUI 派生任务 ctx 之前装好。不写 OnSignal ——
	// raw mode 下 stderr 与界面共用终端，打印会撕裂渲染。
	_, stopSignals := shutdown.Install(shutdown.Config{OnHardExit: tools.KillLiveProcessGroups})

	tui.StartTUI(taskFile, yagent, taskManager, dataManager, config)
	// 先收看门狗，否则下面 Close 的 Drain 会把 "shutdown/signals" 报成泄漏。
	stopSignals()
	dataManager.FlushAll()
	dataManager.Stop()
}

func runHTTP(taskFile, disableAgents string, httpPort int) {
	if err := logging.Init(logging.ModeHTTP); err != nil {
		slog.Error("Failed to initialize logging", "error", err)
	}
	defer logging.Close()

	repoPath, err := initApp()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	ctx := context.Background()

	logDir := "logs"
	if err := os.MkdirAll(logDir, 0755); err != nil {
		slog.Error("Failed to create logs directory", "error", util.WrapError(ctx, err, "main::MkdirAll"))
		os.Exit(1)
	}

	logFile, err := os.OpenFile(filepath.Join(logDir, "server.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if err != nil {
		slog.Error("Failed to open log file", "error", util.WrapError(ctx, err, "main::OpenFile"))
		os.Exit(1)
	}

	multiWriter := io.MultiWriter(os.Stderr, logFile)
	logger := slog.New(slog.NewTextHandler(multiWriter, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	config, configPath := loadConfigForStartup("http")
	slog.Info("Creating assistant.client")
	client, err := llm.NewClient(config)
	if err != nil {
		slog.Error("Failed to create assistant.client", "error", util.WrapError(ctx, err, "main::NewClient"))
		os.Exit(1)
	}
	client.ConfigPath = configPath

	yagent, err := app.NewYagent(client)
	if err != nil {
		slog.Error("Failed to create coding assistant", "error", util.WrapError(ctx, err, "main::NewYagent"))
		os.Exit(1)
	}
	yagent.SetEmbeddedBinaries(distBinFS)
	yagent.DisabledAgents = disableAgents
	yagent.YoloMode = yoloMode
	yagent.FullYoloMode = fullYoloMode
	yagent.ForceQuit = forceQuit
	yagent.Init(client.Engine, repoPath)

	defer yagent.Close()

	messageDispatcher := messaging.NewDefaultMessageDispatcher()
	yagent.IntegrateMessaging(messageDispatcher)

	server := http.NewServer(yagent)

	// 第一次信号只取消任务：server.Run 是 gin 的 router.Run，端口不会优雅关闭；
	// 再按一次才硬退出（先杀自己起的进程组，再按 128+signum 退）。
	_, stopSignals := shutdown.Install(shutdown.Config{
		OnSignal:   noticeSignal,
		OnHardExit: tools.KillLiveProcessGroups,
	})
	defer stopSignals()

	slog.Info("Starting HTTP server", "port", httpPort)

	if err := server.Run(httpPort); err != nil {
		slog.Error("Failed to start HTTP server", "error", util.WrapError(ctx, err, "main::ServerRun"))
		os.Exit(1)
	}
}

func runPrompt(taskPromptStr, disableAgentsStr string) {
	// 退出码在 promptOnce 返回后才落地：函数体里直接 os.Exit 会跳过 logging.Close、
	// yagent.Close（含根域 Drain）与 dispatcher.Shutdown。
	os.Exit(promptOnce(taskPromptStr, disableAgentsStr))
}

func promptOnce(taskPromptStr, disableAgentsStr string) int {
	if err := logging.Init(logging.ModeTUI); err != nil {
		slog.Error("Failed to initialize logging", "error", err)
	}
	defer logging.Close()

	repoPath, err := initApp()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}

	ctx := context.Background()

	config, configPath := loadConfigForStartup("prompt")

	client, err := llm.NewClient(config)
	if err != nil {
		slog.Error("Failed to create client", "error", util.WrapError(ctx, err, "main::NewClient"))
		return 1
	}
	client.ConfigPath = configPath

	yagent, err := app.NewYagent(client)
	if err != nil {
		slog.Error("Failed to create coding assistant", "error", util.WrapError(ctx, err, "main::NewYagent"))
		return 1
	}
	yagent.SetEmbeddedBinaries(distBinFS)

	if err := agents.InitToolLogger(); err != nil {
		slog.Warn("Failed to initialize tool logger", "error", err)
	}

	yagent.DisabledAgents = disableAgentsStr
	yagent.YoloMode = yoloMode
	yagent.FullYoloMode = fullYoloMode
	yagent.ForceQuit = forceQuit
	yagent.Init(client.Engine, repoPath)
	defer yagent.Close()

	dispatcher := messaging.NewDefaultMessageDispatcher()
	defer dispatcher.Shutdown()

	publisher := messaging.NewMessagePublisher(dispatcher)
	tuiConsumer := tuiMsg.NewTUIConsumer(os.Stdout, publisher)
	dispatcher.RegisterConsumer(tuiConsumer)

	yagent.IntegrateMessaging(dispatcher)

	// 必须在建任务 ctx 之前装；defer 排在 yagent.Close 之后注册，所以 Drain 之前先收掉看门狗。
	_, stopSignals := shutdown.Install(shutdown.Config{
		OnSignal:   noticeSignal,
		OnHardExit: tools.KillLiveProcessGroups,
	})
	defer stopSignals()

	taskID := fmt.Sprintf("prompt-%d", time.Now().UnixMilli())
	request := app.NewTaskRequest(shutdown.Root(), taskID).
		WithProjectDir(repoPath).
		WithTaskDesc(taskPromptStr).
		WithMessagePublisher(publisher)

	result, err := yagent.ProcessCodingTaskWithCallback(request)
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n❌ Task failed: %v\n", err)
		return 1
	}

	if result != "" {
		fmt.Printf("\n📋 Task result:\n%s\n", result)
	}
	return 0
}

// noticeSignal 是 --prompt / http 唯一的"信号到了"反馈通道（没有界面，stderr 就是全部输出）；
// TUI 刻意不传：raw mode 下写 stderr 会撕裂渲染。
func noticeSignal(sig os.Signal) {
	fmt.Fprintf(os.Stderr, "\nyagent: received %v — cancelling running tasks; "+
		"send the signal again to exit immediately\n", sig)
}

// getConfigPath 返回配置路径并报告"这次是不是刚生成的模板"：--config（永不自动创建）→
// --profile/$YAGENT_PROFILE → default 档。规则本体是 profile_resolve.go 的 resolveConfigPath。
func getConfigPath() (path string, created bool, err error) {
	return resolveConfigPath(true)
}

// loadConfigForStartup 是三入口（tui / http / prompt）共用的配置装配点：解析路径 → 加载 →
// 需要时把用户领进引导 → 返回可用配置。失败必须打到 stderr —— 模板自带的 api_key = "your-key"
// 能通过校验，否则全新机器"启动成功"直到第一次调 LLM 才炸。
func loadConfigForStartup(mode string) (*config.Config, string) {
	ctx := context.Background()

	path, created, err := getConfigPath()
	if err != nil {
		// 错误本身已点名文件或档名，这里不再补硬编码路径（profile 下那句模板文案会是错的）。
		fmt.Fprintf(os.Stderr, "yagent: %v\n", err)
		os.Exit(2)
	}

	slog.Info("Loading configuration", "config_path", path,
		"profile", config.ProfileNameFromPath(path), "created", created)
	cfg, loadErr := llm.LoadConfig(path)
	if loadErr != nil {
		slog.Error("Failed to load configuration", "error", util.WrapError(ctx, loadErr, "main::LoadConfig"))
	}

	reason, detail := config.NeedsSetup(cfg, path, created, loadErr)
	if reason == config.SetupNotNeeded {
		return cfg, path
	}

	// 引导页要接管键盘，所以只有 TUI 且 stdin/stdout 都还在终端上才跑得动。
	if mode == "tui" && terminalAvailable() {
		fmt.Fprintf(os.Stderr, "yagent: 需要配置 LLM 连接（%s）\n正在打开引导…\n", reason)
		if _, runErr := tui.RunSetup(path, reason, detail); runErr != nil {
			fmt.Fprintf(os.Stderr, "yagent: 引导未正常结束: %v\n", runErr)
		}
		reloaded, err := llm.LoadConfig(path)
		if err != nil {
			failWithConfigError(path, reason, detail, err)
		}
		return reloaded, path
	}

	failWithConfigError(path, reason, detail, loadErr)
	return nil, path // 不可达：failWithConfigError 直接退出
}

// failWithConfigError 把配置问题打成人话到 stderr：哪一项、哪个文件、下一步敲什么（非交互入口的全部失败 UX）。
func failWithConfigError(path string, reason config.SetupReason, detail string, loadErr error) {
	fmt.Fprintln(os.Stderr, "yagent: configuration is not usable")
	if detail != "" {
		fmt.Fprintf(os.Stderr, "  reason: %s\n", detail)
	} else if loadErr != nil {
		fmt.Fprintf(os.Stderr, "  reason: %v\n", loadErr)
	} else {
		fmt.Fprintf(os.Stderr, "  reason: %s\n", reason)
	}
	fmt.Fprintf(os.Stderr, "  file:   %s\n", path)
	fmt.Fprintf(os.Stderr, "  profile: %s\n", config.ProfileNameFromPath(path))
	fmt.Fprintln(os.Stderr, "  fix:    run `yagent setup` (or edit the file; see docs/config-guide.md)")
	fmt.Fprintf(os.Stderr, "  logs:   %s\n", filepath.Join(configHomeDir(), "logs"))
	os.Exit(2)
}

// configHomeDir 只是 config.HomeDir() 的别名：home 推导与"偏好文件放哪"必须同一份判据，
// 否则 active_profile 会被写到与 TUI/CLI 展示不同的位置。
func configHomeDir() string {
	return config.HomeDir()
}

// terminalAvailable 判断还能不能把终端交给 bubbletea：管道里跑 --prompt 时两者都不是字符设备。
func terminalAvailable() bool {
	in, err := os.Stdin.Stat()
	if err != nil || in.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	out, err := os.Stdout.Stat()
	if err != nil || out.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	return true
}
