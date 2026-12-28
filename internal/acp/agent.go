// agent.go — ACP 的 Agent 实现（acpsdk.Agent 的 12 个方法）。
//
// 只广告 Initialize 里那几样能力：会话创建、prompt、取消、以及带 embeddedContext 的
// prompt 内容块。其余方法（session/load、list、delete、close、resume、set_mode、
// set_config_option、logout）一律 method-not-found —— 广告了却做不到比不广告更糟：
// 客户端会照着能力表去调，然后拿到一个它没法解释的失败。
package acp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/http"
	"yagent/internal/supervise"
)

// agentVersion 是 Initialize 报给客户端的版本串。仓库**没有**版本变量：
// globalctx 的 Version/BuildTime/GitCommit 只被 ldflags 注入、字段本身不存在
// （见 internal/AGENTS.md 的 globalctx 一节），所以这里用一个静态值。
const agentVersion = "0.1.0"

// unknownSessionCode 是"这个会话不存在"的错误码（-32002 是 JSON-RPC 服务器保留段里的
// "资源不存在"槽位）。data 里带 sessionId —— 客户端同时开多个会话时，光看消息分不清是哪个。
const unknownSessionCode = -32002

var _ acpsdk.Agent = (*Agent)(nil)

// Agent 实现 acpsdk.Agent。它同时是会话表（sessions）与三条并发闸门的所有者。
type Agent struct {
	runner Runner

	mu       sync.Mutex
	conn     *acpsdk.AgentSideConnection
	sessions map[acpsdk.SessionId]*Session

	// sendMu 串行化所有 session/update 出站写。SDK 的 Connection 自己也有一把写锁
	// （writeMu），这一层是我们自己"同一条会话的更新不交错"的顺序保证。
	//
	// RequestPermission **不**在这把锁里：它要阻塞到用户在 IDE 里点完按钮，
	// 拿它当锁会把整条会话的流式输出一起冻住。
	sendMu sync.Mutex

	// turnToken 是进程级 turn 互斥（容量 1，channel 而不是 sync.Mutex：等锁要能替 ctx 让路）。
	//
	// 为什么必须串行：yagent.IntegrateMessaging 换的是**全局单** dispatcher 的引用
	// （app.Yagent.dispatcher 与 globalCtx.Publisher 上的那一个），两个会话的 turn
	// 同时跑会把 A 会话的事件投到 B 会话的 dispatcher 上 —— 现场是"回答跑到了别人的
	// 对话里"，而且没有报错。
	turnToken chan struct{}

	// planCapable 是 Initialize 里 client 声明的 clientCapabilities.plan（非 nil
	// = 收得了 plan_update / plan_removed 这两个 UNSTABLE 变体）。
	//
	// 用 atomic 而不是 mu：写它的是 Initialize 所在的读循环，读它的是 dispatcher 消费
	// goroutine 上的 session/update 发送路径 —— 为这个布尔让发送路径去抢 Agent.mu 不划算。
	planCapable atomic.Bool
}

func NewAgent(runner Runner) *Agent {
	return &Agent{
		runner:    runner,
		sessions:  make(map[acpsdk.SessionId]*Session),
		turnToken: make(chan struct{}, 1),
	}
}

// SetConnection 把构造好的连接存回 Agent（SDK 没有导出的 AgentConnAware 类型，
// 只能等 NewAgentSideConnection 建完之后自己回填）。
func (a *Agent) SetConnection(conn *acpsdk.AgentSideConnection) {
	a.mu.Lock()
	a.conn = conn
	a.mu.Unlock()
}

func (a *Agent) connection() *acpsdk.AgentSideConnection {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conn
}

func (a *Agent) session(id acpsdk.SessionId) *Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

// clientPlanCapable 报"这个 client 收得了 plan_update / plan_removed 吗"。
// nil-safe：测试里裸构造的 Session 可能没有 Agent。
func (a *Agent) clientPlanCapable() bool {
	if a == nil {
		return false
	}
	return a.planCapable.Load()
}

// sessionUpdate 是全部 session/update 的唯一出口（sendMu 只包这一处）。
func (a *Agent) sessionUpdate(s *Session, update acpsdk.SessionUpdate) error {
	conn := a.connection()
	if conn == nil {
		return nil
	}
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	return conn.SessionUpdate(context.Background(), acpsdk.SessionNotification{
		SessionId: s.id,
		Update:    update,
	})
}

// Initialize 只协商协议 v1：客户端要 1 就回 1；要别的版本也回 1（"我支持的最新版本"），
// 由客户端按协议自己决定要不要断开。
//
// 唯一读的客户端能力是 clientCapabilities.plan：非 nil 表示 client 收得了 plan_update /
// plan_removed（两个都还是 UNSTABLE 变体），省略或 null 就只能用稳定的 plan 变体。
// 结果既记在 Agent 上（之后新建的会话从它取初值），也立刻传播给**已有**会话 —— 协议
// 没规定 Initialize 一定早于 session/new。
func (a *Agent) Initialize(_ context.Context, params acpsdk.InitializeRequest) (acpsdk.InitializeResponse, error) {
	planCapable := params.ClientCapabilities.Plan != nil
	a.planCapable.Store(planCapable)
	// 先在 a.mu 里拷一份会话列表、放锁之后再逐个 setPlanCapable：反过来的嵌套
	// （a.mu → s.mu）会让别的路径上的锁序有歧义，这里把两把锁岔开最省事。
	a.mu.Lock()
	sessions := make([]*Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.mu.Unlock()
	for _, s := range sessions {
		s.setPlanCapable(planCapable)
	}
	return acpsdk.InitializeResponse{
		ProtocolVersion: acpsdk.ProtocolVersion(acpsdk.ProtocolVersionNumber),
		AgentInfo: &acpsdk.Implementation{
			Name:    "yagent",
			Title:   acpsdk.Ptr("Yagent"),
			Version: agentVersion,
		},
		AgentCapabilities: acpsdk.AgentCapabilities{
			// 没有 /resume、/load 那套会话重放：历史在 yagent 的 memory/rollout 里，
			// 不在 ACP 的 session/load 语义下。
			LoadSession: false,
			// 只广告 embeddedContext（resource 块）。image / audio 不广告：
			// 内部没有多模态通道，广告了就会收到 base64 然后丢进纯文本消息里。
			PromptCapabilities: acpsdk.PromptCapabilities{EmbeddedContext: true},
		},
		AuthMethods: []acpsdk.AuthMethod{},
	}, nil
}

// Authenticate 是 no-op：AuthMethods 是空表，没有可选的认证方式。
func (a *Agent) Authenticate(_ context.Context, _ acpsdk.AuthenticateRequest) (acpsdk.AuthenticateResponse, error) {
	return acpsdk.AuthenticateResponse{}, nil
}

// NewSession 建会话。cwd 必须是绝对路径（协议要求，且它会被当成这个会话的项目目录）。
func (a *Agent) NewSession(_ context.Context, params acpsdk.NewSessionRequest) (acpsdk.NewSessionResponse, error) {
	if params.Cwd == "" || !filepath.IsAbs(params.Cwd) {
		return acpsdk.NewSessionResponse{}, acpsdk.NewInvalidParams(map[string]interface{}{
			"cwd":   params.Cwd,
			"error": "cwd must be an absolute path",
		})
	}
	id, err := newSessionID()
	if err != nil {
		return acpsdk.NewSessionResponse{}, err
	}
	s := newSession(id, params.Cwd, a)
	a.mu.Lock()
	a.sessions[id] = s
	a.mu.Unlock()
	// 不广告 modes / configOptions：没有会话模式，也没有可调的配置项。
	return acpsdk.NewSessionResponse{SessionId: id}, nil
}

// newSessionID 造 sess_<32 hex>。随机而不是自增：客户端可能跨进程复用同一份会话记录。
func newSessionID() (acpsdk.SessionId, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("acp: 生成会话 id 失败: %w", err)
	}
	return acpsdk.SessionId("sess_" + hex.EncodeToString(buf)), nil
}

// Prompt 跑一轮。顺序固定，每一步的理由都在下面那段注释里。
func (a *Agent) Prompt(ctx context.Context, params acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
	// 1. 会话：先查存在性再取 turn 锁。连接 ctx 已取消时（例如 stdin 立即 EOF），
	//    turnToken 分支与 ctx.Done() 分支同时就绪，Go 的 select 随机选 —— 未知会话
	//    会概率性返回 stopReason=cancelled 而不是 -32002。把 session/内容校验放在
	//    取 turn 锁之前，保证未知会话在连接已取消时也确定性返回 -32002。
	s := a.session(params.SessionId)
	if s == nil {
		return acpsdk.PromptResponse{}, acpsdk.NewRequestError(unknownSessionCode,
			"session not found", map[string]interface{}{"sessionId": string(params.SessionId)})
	}

	// 2. 内容块 → 一条用户消息
	text := blocksToText(params.Prompt)
	if strings.TrimSpace(text) == "" {
		return acpsdk.PromptResponse{}, acpsdk.NewInvalidParams(map[string]interface{}{
			"error": "prompt has no usable content block (text / resource / resource_link)",
		})
	}

	// 3. 进程级 turn 互斥（见 turnToken）。等锁期间被取消 → 照样是 cancelled，不是错误。
	select {
	case a.turnToken <- struct{}{}:
		defer func() { <-a.turnToken }()
	case <-ctx.Done():
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonCancelled}, nil
	}

	// 4. 任务 ctx：唯一装配点 http.NewTaskContext（TUI/HTTP 同款）。暂停闸门、steering 邮箱、
	//    supervise 域与 shutdown 根都在这里挂上；自己拼 context.WithCancel 会缺一整套。
	//    根是 shutdown.Root()：一次 SIGINT/SIGTERM 取消全部在飞的轮次。
	taskCtx, cancel := http.NewTaskContext(0)
	defer cancel()

	// 5. cancel 存给 Agent.Cancel，并把 SDK 的 Prompt ctx 取消联动到它 ——
	//    session/cancel 到达时 SDK 会取消它交给 Prompt 的这个 ctx（agent_gen.go 的
	//    registerPrompt），那是唯一能打断正在跑的 yagent 轮次的信号。
	//
	//    watcher 挂在 **SDK ctx 的域**（就是 Root）而不是任务域：它的生命周期等于整轮，
	//    而 runner 收尾会 Drain 任务域 —— 挂任务域的话每一轮 Drain 都要等自己等满 5 秒。
	s.setCancel(cancel)
	defer s.setCancel(nil)
	supervise.From(ctx).Go("acp/turn-watch", func(context.Context) {
		select {
		case <-ctx.Done():
			cancel()
		case <-taskCtx.Done():
		}
	})

	// 6. 本轮状态重置 + 跑
	s.resetTurn()
	result, err := a.runner.Run(taskCtx, s, text)

	// 7. 取消不是错误：协议里它是 stopReason=cancelled 的正常响应。
	//    取消路径刻意不 flush：残留属于被打断的轮次，不该再往 IDE 里补。
	if taskCtx.Err() != nil || ctx.Err() != nil {
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonCancelled}, nil
	}
	if err != nil {
		return acpsdk.PromptResponse{}, err
	}
	// 8. 冲刷流式过滤器：模型漏写 </thought> 时块内正文全在 filter 缓冲里，不冲出来
	//    就整段丢了；发出去的残留段同样算"本轮流过正文"（决定第 9 步补不补全文）。
	s.FlushThoughts()

	// 9. 非流式引擎（没有 ai_chunk 的那种）也要把正文交出去。正文同样要过
	//    FormatThoughtsInText：全文里的 <thought> 块不能以裸标签进 IDE。
	if result != "" && !s.streamedThisTurn() {
		if formatted := FormatThoughtsInText(result); formatted != "" {
			if sendErr := a.sessionUpdate(s, acpsdk.UpdateAgentMessageText(formatted)); sendErr != nil {
				slog.Warn("acp: 收尾 session/update 失败", "session", string(s.id), "error", sendErr)
			} else {
				s.markStreamed()
			}
		}
	}
	return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
}

// Cancel 是 session/cancel 通知。SDK 在调它之前已经取消过那一轮的 Prompt ctx
// （handler 里的 cancelPrompt），这里再调一次会话存的 cancel 是幂等的兜底：
// 两处任一成立都能停住，且 Cancel 自己绝不阻塞（它在读循环的串行队列上跑）。
func (a *Agent) Cancel(_ context.Context, params acpsdk.CancelNotification) error {
	if s := a.session(params.SessionId); s != nil {
		s.cancelTurn()
	}
	return nil
}

// —— 未广告的可选方法：一律 method-not-found ——

func (a *Agent) Logout(_ context.Context, _ acpsdk.LogoutRequest) (acpsdk.LogoutResponse, error) {
	return acpsdk.LogoutResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodLogout)
}

func (a *Agent) CloseSession(_ context.Context, _ acpsdk.CloseSessionRequest) (acpsdk.CloseSessionResponse, error) {
	return acpsdk.CloseSessionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionClose)
}

func (a *Agent) DeleteSession(_ context.Context, _ acpsdk.DeleteSessionRequest) (acpsdk.DeleteSessionResponse, error) {
	return acpsdk.DeleteSessionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionDelete)
}

func (a *Agent) ListSessions(_ context.Context, _ acpsdk.ListSessionsRequest) (acpsdk.ListSessionsResponse, error) {
	return acpsdk.ListSessionsResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionList)
}

func (a *Agent) ResumeSession(_ context.Context, _ acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	return acpsdk.ResumeSessionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionResume)
}

func (a *Agent) SetSessionConfigOption(_ context.Context, _ acpsdk.SetSessionConfigOptionRequest) (acpsdk.SetSessionConfigOptionResponse, error) {
	return acpsdk.SetSessionConfigOptionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionSetConfigOption)
}

func (a *Agent) SetSessionMode(_ context.Context, _ acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
	return acpsdk.SetSessionModeResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionSetMode)
}
