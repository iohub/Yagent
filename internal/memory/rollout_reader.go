package memory

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

type CompactionMode int

const (
	CompactionFull CompactionMode = iota

	CompactionSummaryTail
)

type RolloutReadOptions struct {
	MaxMessages int

	Compaction CompactionMode

	AttachReasoningSummary bool

	MaxToolOutputRunes int

	SubAgent bool

	KeepSystemMessages bool
}

func DefaultRolloutReadOptions() RolloutReadOptions {
	return RolloutReadOptions{
		MaxMessages:        2000,
		Compaction:         CompactionFull,
		MaxToolOutputRunes: 20000,
	}
}

func (o RolloutReadOptions) normalizeOpts() RolloutReadOptions {
	if o.MaxMessages <= 0 {
		o.MaxMessages = 2000
	}
	if o.MaxToolOutputRunes == 0 {
		o.MaxToolOutputRunes = 20000
	}
	return o
}

type RolloutTokenTotals struct {
	Input       int64
	CachedInput int64
	Output      int64
	Total       int64

	LastContextTokens int64
}

// CompactionRecord 是一次上下文压缩的恢复用摘要。
// 与 Compaction 读取选项无关：任何模式都会收集，TUI 的 ⧉ 压缩段靠它重建。
type CompactionRecord struct {
	Kind         string // "rule" | "emergency" | "ultimate"
	Saved        int64
	TokensBefore int64
	TokensAfter  int64
}

type DanglingToolCall struct {
	ID   string
	Name string
}

type RolloutFinishState int

const (
	FinishUnknown RolloutFinishState = iota
	FinishComplete
	FinishInterrupted
)

func (s RolloutFinishState) String() string {
	switch s {
	case FinishComplete:
		return "complete"
	case FinishInterrupted:
		return "interrupted"
	default:
		return "unknown"
	}
}

type RolloutInfo struct {
	SessionID string
	CWD       string
	Model     string
	TaskID    string
	// BoardID 是这次会话用的便签板（session_meta.board_id）。board 是 session 级的，
	// 一块板横跨多个 task，/resume 只有拿到它才能续上便签；存量 rollout 里是空串。
	BoardID    string
	Originator string
	Source     string
	GitBranch  string
	GitSHA     string
	// GitOrigin 是 session_meta.git.origin_url。恢复时用它判断"这份 rollout 属于哪个仓库"：
	// projectID 含绝对路径哈希，换机器/换目录就对不上，而 origin 认的是仓库本身。
	GitOrigin string

	StartedAt time.Time

	Entries   int
	Messages  int
	ToolCalls int

	SkippedReasoning      int
	SkippedBadLines       int
	SkippedSystemMessages int
	SyntheticOutputs      int
	DroppedOrphanOutputs  int
	// SupersededOutputs 是同一 call_id 后到的输出覆盖前一条的次数。恢复路径会为一次委派
	// 写出两条 function_call_output（取消时那条 "Error:" 与重放完成后的真实结果），
	// 与 llm.repairToolCallPairs 的 map 语义一致：**后者胜出**。
	SupersededOutputs int

	Finished            bool
	Aborted             bool
	AbortReason         string
	Steps               int
	MaxSteps            int
	StopReason          string
	HasDelegated        bool
	AssistantTurns      int
	MaxStepObserved     int
	LastUserInput       string
	DanglingToolCalls   []DanglingToolCall
	EndsWithFinalAnswer bool
	// Checkpoint 是文件里最后一条 agent_checkpoint 坐标；没有则为 nil
	// （崩溃、存量文件，或这一层根本没走到终止路径）。
	Checkpoint *AgentCheckpoint

	Tokens RolloutTokenTotals

	// Compressions 是历次上下文压缩的恢复用摘要（§8.2），与 Compaction 读取选项无关。
	Compressions []CompactionRecord

	ThinklinkEntries []RolloutThinklinkEntry
}

type RolloutThinklinkEntry struct {
	Kind    string
	Content string
	Step    int
}

func (i RolloutInfo) BestStep() int {
	switch {
	case i.Steps > 0:
		return i.Steps
	case i.MaxStepObserved > 0:
		return i.MaxStepObserved
	default:
		return i.AssistantTurns
	}
}

func (i RolloutInfo) FinishState() RolloutFinishState {
	switch {
	case i.Finished:
		return FinishComplete
	case i.Aborted:
		return FinishInterrupted
	case len(i.DanglingToolCalls) > 0:
		return FinishInterrupted
	case i.EndsWithFinalAnswer:
		return FinishComplete
	default:
		return FinishUnknown
	}
}

// ErrThinklinkOrdinalOutOfRange 是 ReadRolloutMemoryToThinklink 的切点越界信号：
// ordinal 为负，或扫到文件末尾仍凑不出 ordinal+1 条 thinklink_entry。
var ErrThinklinkOrdinalOutOfRange = errors.New("thinklink ordinal out of range")

func ReadRolloutMemory(path string, opts RolloutReadOptions) (*ConversationMemory, RolloutInfo, error) {
	opts = opts.normalizeOpts()
	p := newRolloutParser(opts)
	if err := p.stream(path); err != nil {
		return nil, p.info, err
	}
	return p.finish(path)
}

// ReadRolloutMemoryToThinklink 读 rollout 的一个**前缀**：解析逻辑与 ReadRolloutMemory 逐行相同，
// 但在处理完第 ordinal 个（0-based）thinklink_entry 事件之后立即停止解析后续行 —— 该行本身照样
// 解析并计入 info.ThinklinkEntries，它后面的每一行都被忽略。然后照常走 finalize
// （含 normalizeToolPairing 与 Messages/AssistantTurns 记账）。
//
// 唯一用途：TUI 的 thinklink 全屏按 b 键 fork 新会话时，把"截至该节点"的历史喂给新会话。
// 不设切点时继续用 ReadRolloutMemory —— 它的签名与默认行为不因本函数改变。
//
// 越界（ordinal < 0，或整份文件不足 ordinal+1 条 thinklink_entry）返回裸哨兵
// ErrThinklinkOrdinalOutOfRange（errors.Is 与 == 都认）；此时第二个返回值仍是已解析到的
// 那部分 info，方便调用方报一句人话。
//
// 切点命中但**前缀里一条消息都没有**不是错误：返回一份空的 ConversationMemory（Size()==0）、
// info 与 nil error。真实 rollout 里 Director 先写 thinklink_entry(user_input)、再写 human 的
// response_item（agents/director/planner_run.go 的 AddUserInput → seedHumanInput），所以停在
// node #0 时前缀确实是空的 —— 那条用户输入自己就在切点行上。调用方（TUI 的 fork）拿切点节点的
// Content 把它补回会话，于是"fork 第一个节点"才不是必然失败。
func ReadRolloutMemoryToThinklink(path string, ordinal int, opts RolloutReadOptions) (*ConversationMemory, RolloutInfo, error) {
	if ordinal < 0 {
		return nil, RolloutInfo{}, ErrThinklinkOrdinalOutOfRange
	}
	opts = opts.normalizeOpts()
	p := newRolloutParser(opts)
	p.stopThinklinkOrdinal = ordinal
	if err := p.stream(path); err != nil {
		return nil, p.info, err
	}
	// 切点没落到的唯一情形就是文件里没有这么多条：判据是 stopped（读循环的跳出原因），
	// 不是 "len(ThinklinkEntries) == ordinal+1" —— 扫到文件末尾时那个数同样可能恰好相等。
	if !p.stopped {
		return nil, p.info, ErrThinklinkOrdinalOutOfRange
	}
	mem, info, err := p.finish(path)
	if err != nil {
		// 切点已命中却没有消息：合法结果，只报一份空记忆（见上面的说明）。
		// 用 errors.Is 判 —— errNoRolloutMessages 是被 fmt.Errorf("%w") 包着出来的。
		if errors.Is(err, errNoRolloutMessages) {
			return NewConversationMemory(0), info, nil
		}
		return nil, info, err
	}
	// fork 出来的会话还要继续追加，而 Replace 装载不裁剪、Append/Add* 立刻按 MaxSize 裁。
	// MaxSize 停在默认的 300 时，用户在 fork 会话里第一次提交就会把刚恢复的早期上下文按条数
	// 丢掉。抬到 len+余量（留一段追加空间）—— 只在这条新路径上做，/resume 的行为不动。
	// 此刻这份记忆还是本函数的局部对象（没有任何人持有它），所以改 MaxSize 不需要锁，
	// 与 memory.go 里 ConversationMemory.MaxSize 的说明一致。
	if mem.Size() > mem.MaxSize {
		mem.MaxSize = mem.Size() + forkMemoryAppendHeadroom
	}
	return mem, info, nil
}

// forkMemoryAppendHeadroom 是 fork 记忆抬高 MaxSize 时给后续追加留的余量（条）。
const forkMemoryAppendHeadroom = 300

// finish 是两条读路径共用的收尾：finalize → 装 ConversationMemory → 回填 info.Messages。
// 切点读也走它，免得整读侧以后往 finalize 里加的东西（配对修复、SubAgent 标记）只有一半路径有。
func (p *rolloutParser) finish(path string) (*ConversationMemory, RolloutInfo, error) {
	msgs, err := p.finalize()
	info := p.info
	info.Messages = len(msgs)
	if err != nil {
		if errors.Is(err, errNoRolloutMessages) {
			return nil, info, fmt.Errorf("rollout reader %s: %w", path, err)
		}
		return nil, info, err
	}
	mem := NewConversationMemory(0)
	mem.Replace(msgs)
	return mem, info, nil
}

type rawEnvelope struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func parseRolloutTimestamp(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func rolloutFirstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

type rolloutParser struct {
	opts                    RolloutReadOptions
	info                    RolloutInfo
	messages                []ChatMessage
	lastTs                  time.Time
	metaSeen                bool
	pendingReasoningSummary string
	// stopThinklinkOrdinal 是"读到第 N 个 thinklink_entry 就停"的切点（0-based）；
	// -1 = 不设切点（ReadRolloutMemory 的默认行为，逐字不变）。
	stopThinklinkOrdinal int
	// stopped 是切点已命中的事实：两条扫行路径据此跳出，而不是靠 len(ThinklinkEntries)
	// 反推 —— 扫到文件末尾时那个数同样会等于 ordinal+1。
	stopped bool
}

func newRolloutParser(opts RolloutReadOptions) *rolloutParser {
	return &rolloutParser{opts: opts, stopThinklinkOrdinal: -1}
}

func (p *rolloutParser) reset() {
	p.info = RolloutInfo{}
	p.messages = nil
	p.lastTs = time.Time{}
	p.metaSeen = false
	p.pendingReasoningSummary = ""
	p.stopped = false
}

func (p *rolloutParser) stream(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("rollout reader: open %s: %w", path, err)
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for scanner.Scan() {
		p.handleLine(scanner.Text())
		if p.stopped {
			break // 切点命中：后面的行一概不解析（ReadRolloutMemory 恒不命中）
		}
	}
	scanErr := scanner.Err()
	f.Close()

	if errors.Is(scanErr, bufio.ErrTooLong) {
		p.reset()
		if rerr := p.streamWithReader(path); rerr != nil {
			return rerr
		}
		return nil
	}
	if scanErr != nil {
		return fmt.Errorf("rollout reader: read %s: %w", path, scanErr)
	}
	return nil
}

func (p *rolloutParser) streamWithReader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("rollout reader: open %s: %w", path, err)
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 1024*1024)
	for {
		line, readErr := reader.ReadString('\n')
		p.handleLine(line)
		if p.stopped {
			return nil // 与 scanner 那条路同一条判据：切点命中即停
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return fmt.Errorf("rollout reader: read %s: %w", path, readErr)
		}
	}
}

func (p *rolloutParser) handleLine(line string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	p.handleEnvelope([]byte(trimmed))
}

func (p *rolloutParser) handleEnvelope(line []byte) {
	var env rawEnvelope
	if err := jsonUnmarshalRollout(line, &env); err != nil {
		p.info.SkippedBadLines++
		return
	}

	ts, ok := parseRolloutTimestamp(env.Timestamp)
	if !ok {
		ts = p.lastTs.Add(time.Millisecond)
	}
	p.lastTs = ts
	if p.info.StartedAt.IsZero() {
		p.info.StartedAt = ts
	}

	switch env.Type {
	case "session_meta":
		var meta SessionMeta
		if err := jsonUnmarshalRollout(env.Payload, &meta); err != nil {
			p.info.SkippedBadLines++
			return
		}
		p.info.Entries++
		if !p.metaSeen {
			p.metaSeen = true
			p.info.SessionID = rolloutFirstNonEmpty(meta.SessionID, meta.ID)
			p.info.TaskID = meta.TaskID
			p.info.BoardID = meta.BoardID
			p.info.CWD = meta.Cwd
			p.info.Originator = meta.Originator
			p.info.Source = meta.Source
			p.info.GitBranch = meta.Git.Branch
			p.info.GitSHA = meta.Git.SHA
			p.info.GitOrigin = meta.Git.OriginURL
		}

	case "turn_context":
		var tc TurnContext
		if err := jsonUnmarshalRollout(env.Payload, &tc); err != nil {
			p.info.SkippedBadLines++
			return
		}
		p.info.Entries++
		if tc.Model != "" {
			p.info.Model = tc.Model
		}
		if tc.Cwd != "" {
			p.info.CWD = tc.Cwd
		}

	case "response_item":
		var item ResponseItem
		if err := jsonUnmarshalRollout(env.Payload, &item); err != nil {
			p.info.SkippedBadLines++
			return
		}
		p.info.Entries++
		p.handleResponseItem(item, ts)

	case "event_msg":
		var em EventMsg
		if err := jsonUnmarshalRollout(env.Payload, &em); err != nil {
			p.info.SkippedBadLines++
			return
		}
		p.info.Entries++
		p.handleEventMsg(em)

	case "compacted":
		var cp CompactedPayload
		if err := jsonUnmarshalRollout(env.Payload, &cp); err != nil {
			p.info.SkippedBadLines++
			return
		}
		p.info.Entries++
		p.handleCompacted(cp, ts)

	case RecordAgentCheckpoint:
		var cp AgentCheckpoint
		if err := jsonUnmarshalRollout(env.Payload, &cp); err != nil {
			p.info.SkippedBadLines++
			return
		}
		p.info.Entries++
		// 最后一条为准：一次会话可以暂停-继续多轮，每轮各写一条停点坐标。
		// 整读侧也要看得见它，否则尾读（列表）与整读（恢复侧）会对同一个文件
		// 给出不同判据 —— 表现是"列表说可原样重放、弹框说不能"。
		kept := cp
		p.info.Checkpoint = &kept

	default:
		p.info.Entries++
	}
}

func (p *rolloutParser) handleEventMsg(em EventMsg) {
	switch em.Type {
	case "token_count":
		p.applyTokenCount(em.Info)

	case "task_complete":
		p.info.Finished = true
		p.applyRunState(em)

	case "turn_aborted":
		p.info.Aborted = true
		if em.Reason != "" {
			p.info.AbortReason = em.Reason
		}
		p.applyRunState(em)

	case "sub_agent_activity":

		if em.StepNumber > p.info.MaxStepObserved {
			p.info.MaxStepObserved = em.StepNumber
		}

	case "thinklink_entry":
		p.info.ThinklinkEntries = append(p.info.ThinklinkEntries, RolloutThinklinkEntry{
			Kind:    em.Kind,
			Content: em.Text,
			Step:    em.StepNumber,
		})
		// 切点读（ReadRolloutMemoryToThinklink）：第 ordinal 条落地即停，本条已经进了
		// info.ThinklinkEntries —— 用户选中的那个节点必须留在结果里。
		if p.stopThinklinkOrdinal >= 0 && len(p.info.ThinklinkEntries) > p.stopThinklinkOrdinal {
			p.stopped = true
		}
	}
}

func (p *rolloutParser) applyRunState(em EventMsg) {
	if em.StepNumber > 0 {
		p.info.Steps = em.StepNumber
	}
	if em.MaxSteps > 0 {
		p.info.MaxSteps = em.MaxSteps
	}
	if em.StopReason != "" {
		p.info.StopReason = em.StopReason
	}
	p.info.HasDelegated = em.HasDelegated
}

func (p *rolloutParser) applyTokenCount(info interface{}) {
	payload, ok := info.(map[string]interface{})
	if !ok {
		return
	}
	if total, ok := payload["total_token_usage"].(map[string]interface{}); ok {
		p.info.Tokens.Input = rolloutInt64(total, "input_tokens")
		p.info.Tokens.CachedInput = rolloutInt64(total, "cached_input_tokens")
		p.info.Tokens.Output = rolloutInt64(total, "output_tokens")
		p.info.Tokens.Total = rolloutInt64(total, "total_tokens")
	}
	if last, ok := payload["last_token_usage"].(map[string]interface{}); ok {
		p.info.Tokens.LastContextTokens = rolloutInt64(last, "input_tokens") +
			rolloutInt64(last, "cached_input_tokens")
	}
}

func rolloutInt64(m map[string]interface{}, key string) int64 {
	if v, ok := m[key].(float64); ok {
		return int64(v)
	}
	return 0
}

func jsonUnmarshalRollout(data []byte, v interface{}) error {
	return json.Unmarshal(data, v)
}

func (p *rolloutParser) handleResponseItem(item ResponseItem, ts time.Time) {
	switch item.Type {
	case "message":
		p.handleMessageItem(item, ts)
	case "function_call":
		p.attachToolCall(item, ts)
	case "function_call_output":
		p.addToolOutput(item, ts)
	case "reasoning":
		p.info.SkippedReasoning++
		if p.opts.AttachReasoningSummary {
			if summary := rolloutExtractText(item.Summary, "summary_text"); summary != "" {
				p.pendingReasoningSummary = summary
			}
		}
	default:
	}
}

func (p *rolloutParser) handleMessageItem(item ResponseItem, ts time.Time) {
	switch item.Role {
	case "user":
		content := rolloutExtractText(item.Content, "input_text")
		if content != "" {
			p.info.LastUserInput = content
		}
		p.messages = append(p.messages, ChatMessage{
			Type:      MessageTypeHuman,
			Content:   content,
			Timestamp: ts,
		})
	case "assistant":
		msg := ChatMessage{
			Type:      MessageTypeAssistant,
			Content:   rolloutExtractText(item.Content, "output_text"),
			Timestamp: ts,
		}
		if p.pendingReasoningSummary != "" {
			msg.Metadata = map[string]interface{}{"reasoning_summary": p.pendingReasoningSummary}
			p.pendingReasoningSummary = ""
		}
		p.messages = append(p.messages, msg)
	case "system":
		if !p.opts.KeepSystemMessages {
			p.info.SkippedSystemMessages++
			return
		}
		p.messages = append(p.messages, ChatMessage{
			Type:      MessageTypeSystem,
			Content:   rolloutExtractText(item.Content, "input_text"),
			Timestamp: ts,
		})
	default:
	}
}

func (p *rolloutParser) lastAssistant() *ChatMessage {
	if len(p.messages) == 0 {
		return nil
	}
	last := &p.messages[len(p.messages)-1]
	if last.Type != MessageTypeAssistant {
		return nil
	}
	return last
}

func withMetadata(msg *ChatMessage, key string, value interface{}) {
	if msg.Metadata == nil {
		msg.Metadata = make(map[string]interface{})
	}
	msg.Metadata[key] = value
}

func (p *rolloutParser) attachToolCall(item ResponseItem, ts time.Time) {
	host := p.lastAssistant()
	if host == nil {
		p.messages = append(p.messages, ChatMessage{
			Type:      MessageTypeAssistant,
			Content:   "",
			Timestamp: ts,
		})
		host = &p.messages[len(p.messages)-1]
	}
	host.ToolCalls = append(host.ToolCalls, ToolCallData{
		ID:   item.CallID,
		Type: "function",
		Function: ToolCallFunction{
			Name:      item.Name,
			Arguments: json.RawMessage(item.Arguments),
		},
	})
	if item.Namespace != "" {
		withMetadata(host, "tool_namespace", item.Namespace)
	}
	p.info.ToolCalls++
}

func (p *rolloutParser) addToolOutput(item ResponseItem, ts time.Time) {
	meta := map[string]interface{}{}
	content := decodeRolloutToolOutput(item.Output, meta)
	content = truncateRolloutText(content, p.opts.MaxToolOutputRunes)
	msg := ChatMessage{
		Type:       MessageTypeTool,
		Content:    content,
		ToolCallID: strPtr(item.CallID),
		Timestamp:  ts,
	}
	if len(meta) > 0 {
		msg.Metadata = meta
	}
	p.messages = append(p.messages, msg)
}

func (p *rolloutParser) handleCompacted(cp CompactedPayload, ts time.Time) {
	// 压缩摘要必须先于 Compaction 选项收集：fixed/rebuild 模式同样要能重建 ⧉ 段，
	// 把它放在下面那个 return 之后就等于把它删了。
	if rec, ok := compactionRecordFrom(cp); ok {
		p.info.Compressions = append(p.info.Compressions, rec)
	}

	if p.opts.Compaction != CompactionSummaryTail {
		return
	}
	var kept []ChatMessage
	if cp.Summary != "" {
		kept = append(kept, ChatMessage{
			Type:       MessageTypeSystem,
			Content:    cp.Summary,
			Timestamp:  ts,
			IsAnchored: true,
		})
	}
	p.messages = kept
	p.pendingReasoningSummary = ""
}

// compactionRecordFrom 把一条 compacted 记录归一成 CompactionRecord。
//
// 老 rollout 没有 kind/saved_tokens：kind 从 Summary 前缀判定，认不出来就整条跳过
// （宁可少一档统计，也不把它猜成 rule）；saved 用 before-after 回落 —— 对 T1 会偏大
// （T1 的 saved_tokens 只算被截断的工具结果之和），但 T1 是"省了多少"最不重要的一档。
func compactionRecordFrom(cp CompactedPayload) (CompactionRecord, bool) {
	kind := cp.Kind
	if !isCompactionKind(kind) {
		// 没有 kind，或 kind 是将来某个新版本写来的陌生值：退回前缀判定。
		switch {
		case strings.HasPrefix(cp.Summary, "tool-result truncation"):
			kind = CompactionKindRule
		case strings.HasPrefix(cp.Summary, "emergency compression"):
			kind = CompactionKindEmergency
		case strings.HasPrefix(cp.Summary, "ultimate compression"):
			kind = CompactionKindUltimate
		default:
			return CompactionRecord{}, false
		}
	}
	saved := int64(cp.SavedTokens)
	if saved <= 0 {
		if diff := int64(cp.TokensBefore) - int64(cp.TokensAfter); diff > 0 {
			saved = diff
		}
	}
	return CompactionRecord{
		Kind:         kind,
		Saved:        saved,
		TokensBefore: int64(cp.TokensBefore),
		TokensAfter:  int64(cp.TokensAfter),
	}, true
}

func isCompactionKind(kind string) bool {
	switch kind {
	case CompactionKindRule, CompactionKindEmergency, CompactionKindUltimate:
		return true
	}
	return false
}

func rolloutExtractText(content []MessageContentItem, preferred string) string {
	var matched, all []string
	for _, c := range content {
		if c.Text == "" {
			continue
		}
		if preferred != "" && c.Type == preferred {
			matched = append(matched, c.Text)
		}
		all = append(all, c.Text)
	}
	if len(matched) > 0 {
		return strings.Join(matched, "\n")
	}
	return strings.Join(all, "\n")
}

func decodeRolloutToolOutput(output string, msgMeta map[string]interface{}) string {
	if output == "" {
		return ""
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(output), &top); err != nil || top == nil {
		return output
	}
	outRaw, ok := top["output"]
	if !ok {
		return output
	}
	var outVal interface{}
	if err := json.Unmarshal(outRaw, &outVal); err != nil {
		return output
	}
	var content string
	switch v := outVal.(type) {
	case nil:
		content = ""
	case string:
		content = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return output
		}
		content = string(b)
	}
	if mdRaw, ok := top["metadata"]; ok {
		var md map[string]interface{}
		if json.Unmarshal(mdRaw, &md) == nil {
			for _, key := range []string{"exit_code", "duration_seconds"} {
				if v, ok := md[key]; ok {
					msgMeta[key] = v
				}
			}
		}
	}
	return content
}

func truncateRolloutText(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) +
		fmt.Sprintf("\n\n[...工具输出超长已截断：原始 %d 字符，保留前 %d 字符...]", len(runes), maxRunes)
}

func (p *rolloutParser) finalize() ([]ChatMessage, error) {
	if p.opts.MaxMessages > 0 && len(p.messages) > p.opts.MaxMessages {
		p.messages = append([]ChatMessage(nil), p.messages[len(p.messages)-p.opts.MaxMessages:]...)
	}
	p.messages = normalizeToolPairing(p.messages, &p.info)

	if p.opts.SubAgent {
		for i := range p.messages {
			p.messages[i].IsSubAgent = true
		}
	}

	for i := range p.messages {
		if p.messages[i].Type == MessageTypeAssistant {
			p.info.AssistantTurns++
		}
	}
	if n := len(p.messages); n > 0 {
		last := p.messages[n-1]
		p.info.EndsWithFinalAnswer = last.Type == MessageTypeAssistant &&
			last.Content != "" && len(last.ToolCalls) == 0
	}

	if len(p.messages) == 0 {
		return nil, fmt.Errorf("未恢复出任何有效消息 (entries=%d, bad_lines=%d, skipped_reasoning=%d): %w",
			p.info.Entries, p.info.SkippedBadLines, p.info.SkippedReasoning, errNoRolloutMessages)
	}
	return p.messages, nil
}

var errNoRolloutMessages = errors.New("no messages recovered from rollout")

func normalizeToolPairing(messages []ChatMessage, info *RolloutInfo) []ChatMessage {
	type openCall struct {
		id      string
		name    string
		hostIdx int
	}
	var openCalls []openCall
	openSet := make(map[string]int)
	// emittedAt: call_id → 该 call 的输出在 out 中的下标。后到的同 id 输出**原位覆盖**，
	// 与 llm.repairToolCallPairs / validateAndRepairToolCallPairs 的 map 语义一致
	// （两处都是后写胜出）。以前这里是 first-wins + 丢弃其余，于是同一份 rollout 在
	// "进程内直接喂模型"和"/resume 后喂模型"两条路径下会得到不同对话 —— 而委派被暂停后
	// 恢复正会写出第二条同 id 输出（取消时一条 "Error:"，重放完成后一条真实结果）。
	emittedAt := make(map[string]int)

	flushOpen := func(out []ChatMessage) []ChatMessage {
		for _, oc := range openCalls {
			if openSet[oc.id] == -1 {
				continue
			}
			ts := time.Time{}
			if oc.hostIdx >= 0 && oc.hostIdx < len(messages) {
				ts = messages[oc.hostIdx].Timestamp
			}
			out = append(out, ChatMessage{
				Type:       MessageTypeTool,
				Content:    "会话中断前未返回结果",
				ToolCallID: strPtr(oc.id),
				Timestamp:  ts,
				Metadata: map[string]interface{}{
					"synthetic":        true,
					"synthetic_reason": "missing_tool_output",
				},
			})
			info.DanglingToolCalls = append(info.DanglingToolCalls, DanglingToolCall{
				ID:   oc.id,
				Name: oc.name,
			})
			info.SyntheticOutputs++
		}
		openCalls = nil
		openSet = make(map[string]int)
		// 闭组后不再有"可覆盖的目标"：此后同 id 的输出属于已闭合的组，按孤儿处理。
		emittedAt = make(map[string]int)
		return out
	}

	out := make([]ChatMessage, 0, len(messages))
	for i, m := range messages {
		if m.Type == MessageTypeAssistant {
			out = flushOpen(out)
			out = append(out, m)
			for _, tc := range m.ToolCalls {
				openCalls = append(openCalls, openCall{
					id:      tc.ID,
					name:    tc.Function.Name,
					hostIdx: i,
				})
				openSet[tc.ID] = len(openCalls) - 1
			}
			continue
		}
		if m.Type == MessageTypeTool && m.ToolCallID != nil {
			id := *m.ToolCallID
			if pos, seen := emittedAt[id]; seen {
				out[pos] = m
				info.SupersededOutputs++
				continue
			}
			if idx, ok := openSet[id]; ok && idx >= 0 {
				openSet[id] = -1
				emittedAt[id] = len(out)
				out = append(out, m)
				continue
			}
			info.DroppedOrphanOutputs++
			continue
		}
		out = append(out, m)
	}
	out = flushOpen(out)
	return out
}
