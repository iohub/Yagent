// Package steering 提供「实时 steering」的进程内邮箱 —— 用户在 Agent 运行中提交的转向
// 指令。执行侧（Director Planner）只认 ctx 上的 *Mailbox：在 step 边界上把游标之后的
// 新消息当作一条 user 消息注入，据此纠偏。
//
// 为什么不是 cancel + 重开：转向指令不是失败，它只是新信息。正在跑的那一步的副作用已经
// 落了一半，重开等于把它们再做一遍。形状照 internal/pause 的闸门：挂在任务 ctx 上、
// 嵌套委派自动继承、From 对 nil ctx 与「压根没挂」都返回 nil（返回 nil 是常态：单元
// 测试、非交互 --prompt、子 Agent 自己的循环），所以调用点一行就够。
//
// 本包是叶子包：只 import 标准库，不得依赖仓库内任何其他包（避免循环依赖）。
package steering

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// MaxTextLen 是一条 steering 的字符数上限（rune 口径：中文按 1 个字符算）。
// 超限直接拒绝而不是截断 —— 半截的转向指令比没有更危险，它看起来像用户改过主意。
const MaxTextLen = 8000

var (
	// ErrNilMailbox 表示在 nil 接收者上 Post（ctx 上没有邮箱，或调用方没判 nil）。
	ErrNilMailbox = errors.New("steering: nil mailbox")
	// ErrEmptyText 表示 TrimSpace 之后没有任何内容（误触）。
	ErrEmptyText = errors.New("steering: empty text")
	// ErrTextTooLong 表示超过 MaxTextLen 字符。文本不截断，原样拒绝。
	ErrTextTooLong = errors.New("steering: text too long")
	// ErrInterrupt 由流式回调（llm.StreamHandler）返回，表示"用户在这段生成里插入了
	// 实时指令，放弃本次生成"。它是**政策**而不是故障：执行侧看到它不许重试、不许记
	// 熔断失败，而是回到循环顶部先把指令注入上下文再重调 LLM —— 生成的其余部分已经
	// 没有意义，让它跑完只是白烧 token。
	//
	// 两端都用 errors.Is 判（引擎会把它原样冒泡上来，中间可能被 fmt.Errorf("%w") 包一层）。
	ErrInterrupt = errors.New("steering: interrupt generation")
)

// Message 是邮箱里的一条转向指令。
type Message struct {
	// Seq 单调递增、从 1 开始。它同时是执行侧游标的口径（Since(cursor) 取 Seq > cursor）。
	Seq    int64
	Text   string
	Source string // "tui" / "http" 等
	At     time.Time
}

// Mailbox 是一个 per-task 的 steering 邮箱。Post 来自投递方（TUI/HTTP，可能并发），
// Since/Cursor/Pending 来自执行侧的 step 边界。
//
// 游标由**调用方**持有而不是邮箱自己消费：同一条消息可能有多个读者（Director 与它派出的
// 子 Agent 各自推进自己的游标），消费掉的话后来者就永远看不到那条转向指令了。
type Mailbox struct {
	mu   sync.Mutex
	seq  int64
	msgs []Message
}

// mailboxKey 是存入 context.Value 的非导出 key 类型（照 internal/pause 的 gateKey 约定：
// 非导出 struct 而非字符串或导出类型，避免与其他包的 key 冲突）。
type mailboxKey struct{}

// NewMailbox 创建一个空邮箱。
func NewMailbox() *Mailbox { return &Mailbox{} }

// WithMailbox 把邮箱挂到 ctx 上。任务入口（http.NewTaskContext）建 ctx 时调用一次，
// 之后整条委派链都能 From(ctx) 取到同一个邮箱。
func WithMailbox(ctx context.Context, mb *Mailbox) context.Context {
	return context.WithValue(ctx, mailboxKey{}, mb)
}

// From 取回 ctx 上的邮箱；ctx 为 nil 或没有挂则返回 nil。
func From(ctx context.Context) *Mailbox {
	if ctx == nil {
		return nil
	}
	mb, _ := ctx.Value(mailboxKey{}).(*Mailbox)
	return mb
}

// Post 追加一条转向指令，返回分配好 Seq 的那条消息。
//
// 文本先 TrimSpace（存进去的也是 trim 过的）：行首尾空白对模型没有信息量，只会让
// 「这算不算空消息」的判据在调用点各写一份。空文本与超过 MaxTextLen 字符都拒绝。
func (m *Mailbox) Post(text, source string) (Message, error) {
	if m == nil {
		return Message{}, ErrNilMailbox
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return Message{}, ErrEmptyText
	}
	if n := utf8.RuneCountInString(trimmed); n > MaxTextLen {
		return Message{}, fmt.Errorf("%w: %d chars, limit %d", ErrTextTooLong, n, MaxTextLen)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	msg := Message{Seq: m.seq, Text: trimmed, Source: source, At: time.Now()}
	m.msgs = append(m.msgs, msg)
	return msg, nil
}

// Since 返回 Seq > cursor 的消息副本（不消费，游标由调用方持有）。
// nil receiver 返回 nil；cursor 已是最新时也返回 nil。同一个 cursor 重复调用幂等。
func (m *Mailbox) Since(cursor int64) []Message {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cursor >= m.seq {
		return nil
	}
	out := make([]Message, 0, len(m.msgs))
	for _, msg := range m.msgs {
		if msg.Seq > cursor {
			out = append(out, msg)
		}
	}
	return out
}

// Cursor 返回当前最新 seq；nil receiver → 0。
func (m *Mailbox) Cursor() int64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seq
}

// Pending 返回 Seq > cursor 的条数；nil receiver → 0。
// 邮箱只追加不删除，所以它恒等于 len(msgs) 减去游标之前那一段。
func (m *Mailbox) Pending(cursor int64) int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.seq - cursor
	if n < 0 {
		n = 0
	}
	if n > int64(len(m.msgs)) {
		n = int64(len(m.msgs))
	}
	return int(n)
}

// Format 生成把 steering 插进 LLM 对话时使用的 user 消息内容（英文，与本项目其他注入
// 文案一致）。三层意思缺一不可：这是运行中的实时指令 / 与此前计划冲突时以它为准 /
// 继续手头工作不要从头重来。
func Format(msg Message) string {
	return "[USER STEERING — real-time instruction from the user, delivered while you are running]\n" +
		msg.Text +
		"\n\nThis instruction supersedes your earlier plan wherever they conflict. " +
		"Adapt your ongoing work to it immediately. " +
		"Do not restart from scratch: continue from where you are, applying the correction."
}
