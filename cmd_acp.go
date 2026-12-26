package main

import (
	"fmt"
	"log/slog"
	"os"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/spf13/cobra"

	"yagent/internal/acp"
	"yagent/internal/agents"
	"yagent/internal/app"
	"yagent/internal/llm"
	"yagent/internal/logging"
	"yagent/internal/shutdown"
	"yagent/internal/tools"
)

// `yagent acp`：把 yagent 当 ACP Agent 挂在 stdio 上（Zed 等 IDE 是 ACP Client）。
//
// 装配序列照抄 main.go 的 runHTTP / promptOnce，只有两点不同：
//   - 日志走 logging.ModeTUI（只写文件）：**stdout 是 JSON-RPC 通道**，任何一行多余的
//     输出都会让客户端解析失败。stderr 留给 slog 与信号提示。
//   - 不装 TUI / HTTP / DataManager：这一进程只有一条 stdio 连接，`<-conn.Done()` 就是
//     它的整个生命周期。
//
// 工作区根是**进程工作目录**（initApp 的 os.Getwd）：app.Yagent.Init 是一次性的
// （sync.Once），后续 NewSession 的 cwd 改不动它。所以 `yagent acp` 必须从项目根启动
// —— 与 TUI / HTTP 同一个约定（根 AGENTS.md §8.2）。

var acpCmd = &cobra.Command{
	Use:          "acp",
	Short:        "Run the Agent Client Protocol (ACP) adapter over stdio",
	SilenceUsage: true,
	Long: `Serve the Agent Client Protocol (ACP) on stdin/stdout so an IDE (Zed, …)
can drive yagent as its agent.

stdout carries JSON-RPC only; logs go to ~/.yagent/logs. Signal handling:
the first SIGINT/SIGTERM cancels the running turn, a second one exits.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runACP()
	},
}

func init() {
	rootCmd.AddCommand(acpCmd)
}

func runACP() error {
	if err := logging.Init(logging.ModeTUI); err != nil {
		slog.Error("Failed to initialize logging", "error", err)
	}
	defer logging.Close()

	repoPath, err := initApp()
	if err != nil {
		return err
	}

	// 非 tui 模式：配置不可用时 loadConfigForStartup 打到 stderr 并以 2 退出。
	cfg, configPath := loadConfigForStartup("acp")

	client, err := llm.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("failed to create llm client: %w", err)
	}
	client.ConfigPath = configPath

	yagent, err := app.NewYagent(client)
	if err != nil {
		return fmt.Errorf("failed to create coding assistant: %w", err)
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

	// 信号 → 取消任务：必须在派生任何任务 ctx 之前装好（NewTaskContext 的根是
	// shutdown.Root()，见 internal/http/AGENTS.md 硬约束 1）。
	_, stopSignals := shutdown.Install(shutdown.Config{
		OnSignal:   noticeSignal,
		OnHardExit: tools.KillLiveProcessGroups,
	})
	defer stopSignals()

	agent := acp.NewAgent(acp.NewAppRunner(yagent))

	// 参数顺序：stdout 在前（我们写），stdin 在后（我们读）。
	conn := acpsdk.NewAgentSideConnection(agent, os.Stdout, os.Stdin)
	conn.SetLogger(slog.Default())
	agent.SetConnection(conn)

	// 客户端断开即进程结束。阻塞期间 SDK 在读循环上处理全部请求。
	<-conn.Done()
	return nil
}
