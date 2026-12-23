package memory

// rollout_to_thinklink_test.go — 切点读（ReadRolloutMemoryToThinklink）的行为闸门。
//
// 切点的语义只有一条：按物理行序解析到第 ordinal 个（0-based）thinklink_entry 行**为止**，
// 该行本身进 info.ThinklinkEntries，它后面的每一行都不解析。fixture 因此刻意造成
// 「消息 → thinklink_entry → 消息 → thinklink_entry → …」的交错形状（真实 rollout 的落盘序），
// 而不是把事件集中在一处 —— 集中放的话"切点后还有没有消息"根本测不出来。

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// thinklinkEventLine 拼一行 event_msg/thinklink_entry 信封（与 writer 的落盘形状一致）。
func thinklinkEventLine(t *testing.T, ts, kind, text string, step int) string {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"type":        "thinklink_entry",
		"kind":        kind,
		"text":        text,
		"step_number": step,
	})
	if err != nil {
		t.Fatalf("marshal thinklink_entry: %v", err)
	}
	return rrLine(ts, "event_msg", string(payload))
}

// thinklinkForkFixture 造一份 3 条 thinklink_entry + 6 条消息交错的 rollout：
//
//	msg(user "first ask") → tl#0(user_input) → msg(assistant "answer one") → tl#1(thought_plan)
//	→ msg(user "second ask") → msg(assistant "answer two") → tl#2(thought_plan)
//	→ msg(user "third ask") → msg(assistant "answer three")
func thinklinkForkFixture(t *testing.T) string {
	t.Helper()
	lines := []string{
		rrLine(rrTs1, "session_meta", rrMeta("sess-fork", "/repo", "main")),
		rrLine(rrTs1, "turn_context", rrTurnCtx("model-x", "/repo")),
		rrLine(rrTs2, "response_item", rrUserItem("u1", "first ask")),
		thinklinkEventLine(t, rrTs2, "user_input", "first ask", 0),
		rrLine(rrTs3, "response_item", rrAssistantItem("a1", "answer one")),
		thinklinkEventLine(t, rrTs3, "thought_plan", "## Thought & Plan\n* [ ] step one", 1),
		rrLine(rrTs4, "response_item", rrUserItem("u2", "second ask")),
		rrLine(rrTs4, "response_item", rrAssistantItem("a2", "answer two")),
		thinklinkEventLine(t, rrTs5, "thought_plan", "## Thought & Plan\n* [>] step two", 2),
		rrLine(rrTs6, "response_item", rrUserItem("u3", "third ask")),
		rrLine(rrTs7, "response_item", rrAssistantItem("a3", "answer three")),
	}
	return writeRolloutFixture(t, "rollout-to-thinklink.jsonl", lines)
}

// 切点语义：第 N 条 thinklink_entry 行是最后一行被解析的行，它后面的消息一条都不进来。
func TestReadRolloutMemoryToThinklinkCutsAfterNthEntry(t *testing.T) {
	path := thinklinkForkFixture(t)

	cases := []struct {
		ordinal    int
		wantMsgs   int
		wantLast   string
		wantTlLen  int
		wantTlKind string
		wantTlStep int
	}{
		{0, 1, "first ask", 1, "user_input", 0},
		{1, 2, "answer one", 2, "thought_plan", 1},
		{2, 4, "answer two", 3, "thought_plan", 2},
	}
	for _, c := range cases {
		mem, info, err := ReadRolloutMemoryToThinklink(path, c.ordinal, DefaultRolloutReadOptions())
		if err != nil {
			t.Fatalf("ordinal %d: ReadRolloutMemoryToThinklink: %v", c.ordinal, err)
		}
		msgs := mem.GetMessages()
		if len(msgs) != c.wantMsgs {
			t.Errorf("ordinal %d: messages = %d, want %d", c.ordinal, len(msgs), c.wantMsgs)
		}
		if info.Messages != c.wantMsgs {
			t.Errorf("ordinal %d: info.Messages = %d, want %d", c.ordinal, info.Messages, c.wantMsgs)
		}
		if got := msgs[len(msgs)-1].Content; got != c.wantLast {
			t.Errorf("ordinal %d: last message = %q, want %q (切点之后的消息不该被解析)", c.ordinal, got, c.wantLast)
		}
		if len(info.ThinklinkEntries) != c.wantTlLen {
			t.Fatalf("ordinal %d: ThinklinkEntries = %d, want %d", c.ordinal, len(info.ThinklinkEntries), c.wantTlLen)
		}
		cut := info.ThinklinkEntries[c.ordinal]
		if cut.Kind != c.wantTlKind || cut.Step != c.wantTlStep {
			t.Errorf("ordinal %d: cut entry = %+v, want kind=%q step=%d", c.ordinal, cut, c.wantTlKind, c.wantTlStep)
		}
		// 切点条目必须是整读结果里的同一条（序号与文件物理序一致，不是某种重排）。
		_, full, ferr := ReadRolloutMemory(path, DefaultRolloutReadOptions())
		if ferr != nil {
			t.Fatalf("ordinal %d: ReadRolloutMemory: %v", c.ordinal, ferr)
		}
		if full.ThinklinkEntries[c.ordinal] != cut {
			t.Errorf("ordinal %d: cut entry = %+v, full-read entry = %+v — 序号对不上",
				c.ordinal, cut, full.ThinklinkEntries[c.ordinal])
		}
	}
}

// 真实落盘序的 fixture：Director 先写 thinklink_entry(user_input)、**再**写 human 的
// response_item（internal/agents/director/planner_run.go 的 AddUserInput → seedHumanInput）。
// 上面那份 fixture 是反的（human 在前），测不出"切点行把用户输入自己切掉"这条路径。
//
//	tl#0(user_input "first ask") → msg(user "first ask") → msg(assistant "answer one")
//	→ tl#1(thought_plan) → msg(user "second ask") → msg(assistant "answer two")
func thinklinkForkFixtureRealOrder(t *testing.T) string {
	t.Helper()
	lines := []string{
		rrLine(rrTs1, "session_meta", rrMeta("sess-real", "/repo", "main")),
		rrLine(rrTs1, "turn_context", rrTurnCtx("model-x", "/repo")),
		thinklinkEventLine(t, rrTs2, "user_input", "first ask", 0),
		rrLine(rrTs2, "response_item", rrUserItem("u1", "first ask")),
		rrLine(rrTs3, "response_item", rrAssistantItem("a1", "answer one")),
		thinklinkEventLine(t, rrTs3, "thought_plan", "## Thought & Plan\n* [ ] step one", 1),
		rrLine(rrTs4, "response_item", rrUserItem("u2", "second ask")),
		rrLine(rrTs4, "response_item", rrAssistantItem("a2", "answer two")),
	}
	return writeRolloutFixture(t, "rollout-to-thinklink-real.jsonl", lines)
}

// 切点命中但前缀里一条消息都没有（node #0 且那条 user_input 的 thinklink_entry 就是最早的行）：
// 这是**合法结果**，返回 Size()==0 的记忆 + nil error —— 调用方拿切点节点的 Content 补回会话。
// 以前这里穿透成 errNoRolloutMessages，症状是"任何会话 fork 第一个节点必然失败"。
func TestReadRolloutMemoryToThinklinkEmptyPrefixIsLegal(t *testing.T) {
	path := thinklinkForkFixtureRealOrder(t)

	mem, info, err := ReadRolloutMemoryToThinklink(path, 0, DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("err = %v, want nil（切点命中 + 空前缀不是错误）", err)
	}
	if mem == nil {
		t.Fatal("mem = nil, want an empty ConversationMemory（调用方还要往里补 user_input）")
	}
	if mem.Size() != 0 {
		t.Errorf("Size() = %d, want 0", mem.Size())
	}
	if info.Messages != 0 {
		t.Errorf("info.Messages = %d, want 0", info.Messages)
	}
	if len(info.ThinklinkEntries) != 1 || info.ThinklinkEntries[0].Kind != "user_input" ||
		info.ThinklinkEntries[0].Content != "first ask" {
		t.Errorf("ThinklinkEntries = %+v, want the single user_input cut node", info.ThinklinkEntries)
	}
	if info.SessionID != "sess-real" {
		t.Errorf("SessionID = %q, want sess-real（空记忆不等于空 info）", info.SessionID)
	}

	// 越界（切点压根没命中）仍是哨兵：不许被"空记忆"这条规则吞掉。
	if _, _, err := ReadRolloutMemoryToThinklink(path, 9, DefaultRolloutReadOptions()); !errors.Is(err, ErrThinklinkOrdinalOutOfRange) {
		t.Errorf("ordinal 9: err = %v, want ErrThinklinkOrdinalOutOfRange", err)
	}

	// 同一份真实写序的文件，切到 thought_plan（ordinal 1）：前缀照常出消息，空记忆规则不介入。
	mem1, info1, err := ReadRolloutMemoryToThinklink(path, 1, DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ordinal 1: %v", err)
	}
	if mem1.Size() != 2 {
		t.Errorf("ordinal 1: Size() = %d, want 2 (human + assistant)", mem1.Size())
	}
	if info1.Messages != 2 {
		t.Errorf("ordinal 1: info.Messages = %d, want 2", info1.Messages)
	}
}

// 前缀消息数超过默认 MaxSize(300) 时必须抬高它：Replace 装载不裁剪，但 fork 之后用户第一次
// 追加就会按 MaxSize 裁 —— 刚恢复的早期上下文会整段丢。
func TestReadRolloutMemoryToThinklinkRaisesMaxSizeForAppend(t *testing.T) {
	const pairs = 160 // 320 条消息
	lines := []string{
		rrLine(rrTs1, "session_meta", rrMeta("sess-long", "/repo", "main")),
		rrLine(rrTs1, "turn_context", rrTurnCtx("model-x", "/repo")),
	}
	for i := 0; i < pairs; i++ {
		lines = append(lines,
			rrLine(rrTs2, "response_item", rrUserItem(fmt.Sprintf("u%d", i), fmt.Sprintf("ask %d", i))),
			rrLine(rrTs2, "response_item", rrAssistantItem(fmt.Sprintf("a%d", i), fmt.Sprintf("answer %d", i))),
		)
	}
	lines = append(lines, thinklinkEventLine(t, rrTs5, "thought_plan", "## Thought & Plan\n* [x] done", 1))
	path := writeRolloutFixture(t, "rollout-to-thinklink-long.jsonl", lines)

	mem, _, err := ReadRolloutMemoryToThinklink(path, 0, DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemoryToThinklink: %v", err)
	}
	if mem.Size() != 2*pairs {
		t.Fatalf("Size() = %d, want %d", mem.Size(), 2*pairs)
	}
	if want := mem.Size() + forkMemoryAppendHeadroom; mem.MaxSize != want {
		t.Fatalf("MaxSize = %d, want %d (Size() + forkMemoryAppendHeadroom)", mem.MaxSize, want)
	}
	first := mem.Snapshot()[0].Content
	mem.AddHumanMessage("next ask")
	after := mem.Snapshot()
	if len(after) != 2*pairs+1 {
		t.Fatalf("messages after append = %d, want %d（追加触发了裁剪）", len(after), 2*pairs+1)
	}
	if after[0].Content != first {
		t.Errorf("oldest message = %q, want %q（早期上下文被裁掉了）", after[0].Content, first)
	}

	// 整读路径（/resume 用它）不动：MaxSize 仍是默认的 300。
	full, _, err := ReadRolloutMemory(path, DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if full.MaxSize != 300 {
		t.Errorf("整读 MaxSize = %d, want 300（只修 fork 这条新路径）", full.MaxSize)
	}
}

// 越界的三张脸：负数、超出已有条数、文件里一条 thinklink_entry 都没有。
func TestReadRolloutMemoryToThinklinkOutOfRange(t *testing.T) {
	path := thinklinkForkFixture(t)

	for _, ordinal := range []int{-1, 3, 999} {
		mem, _, err := ReadRolloutMemoryToThinklink(path, ordinal, DefaultRolloutReadOptions())
		if !errors.Is(err, ErrThinklinkOrdinalOutOfRange) {
			t.Errorf("ordinal %d: err = %v, want ErrThinklinkOrdinalOutOfRange", ordinal, err)
		}
		if err != ErrThinklinkOrdinalOutOfRange {
			t.Errorf("ordinal %d: err 不是裸哨兵（调用方用 == 判会漏）: %v", ordinal, err)
		}
		if mem != nil {
			t.Errorf("ordinal %d: mem = %v, want nil", ordinal, mem)
		}
	}

	noTl := writeRolloutFixture(t, "no-thinklink.jsonl", []string{
		rrLine(rrTs1, "session_meta", rrMeta("sess-no-tl", "/repo", "main")),
		rrLine(rrTs2, "response_item", rrUserItem("u1", "hello")),
		rrLine(rrTs3, "response_item", rrAssistantItem("a1", "hi")),
	})
	if _, _, err := ReadRolloutMemoryToThinklink(noTl, 0, RolloutReadOptions{}); !errors.Is(err, ErrThinklinkOrdinalOutOfRange) {
		t.Errorf("no-thinklink file: err = %v, want ErrThinklinkOrdinalOutOfRange", err)
	}
}

// 回归：同一份文件整读仍是全量 —— 加切点不许把默认路径一起改了。
func TestReadRolloutMemoryDefaultReadIsUnaffected(t *testing.T) {
	path := thinklinkForkFixture(t)

	mem, info, err := ReadRolloutMemory(path, DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	msgs := mem.GetMessages()
	if len(msgs) != 6 {
		t.Fatalf("messages = %d, want 6 (整读不许被切点削弱)", len(msgs))
	}
	if got := msgs[len(msgs)-1].Content; got != "answer three" {
		t.Errorf("last message = %q, want %q", got, "answer three")
	}
	if len(info.ThinklinkEntries) != 3 {
		t.Errorf("ThinklinkEntries = %d, want 3", len(info.ThinklinkEntries))
	}
	if info.Messages != 6 {
		t.Errorf("info.Messages = %d, want 6", info.Messages)
	}
	// 切点读与整读的 info 头字段同源（session_meta 解析结果不能因为早停而丢）。
	if info.SessionID != "sess-fork" || info.CWD != "/repo" {
		t.Errorf("info = {SessionID:%q CWD:%q}, want {sess-fork /repo}", info.SessionID, info.CWD)
	}
}

// 第二条扫行路径（bufio.Reader，ErrTooLong 回退）必须遵守同一个切点判据：
// 只改 stream() 的循环、忘了 streamWithReader()，症状是"超长行的 rollout 切点读成了整读"。
func TestReadRolloutMemoryToThinklinkReaderPathHonoursCut(t *testing.T) {
	path := thinklinkForkFixture(t)

	p := newRolloutParser(DefaultRolloutReadOptions())
	p.stopThinklinkOrdinal = 1
	if err := p.streamWithReader(path); err != nil {
		t.Fatalf("streamWithReader: %v", err)
	}
	if !p.stopped {
		t.Fatal("stopped = false, want true（切点已命中）")
	}
	if len(p.info.ThinklinkEntries) != 2 {
		t.Errorf("ThinklinkEntries = %d, want 2", len(p.info.ThinklinkEntries))
	}
	// 第二条 thinklink_entry 之后的那条 user 消息（"second ask"）不该被解析：
	// LastUserInput 停在切点之前那条，是"行确实没被读"的判据。
	if p.info.LastUserInput != "first ask" {
		t.Errorf("LastUserInput = %q, want %q — 切点后的行仍被解析了", p.info.LastUserInput, "first ask")
	}
	msgs, err := p.finalize()
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if len(msgs) != 2 {
		t.Errorf("messages = %d, want 2", len(msgs))
	}
}
