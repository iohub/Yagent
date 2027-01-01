package memory

//

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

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

// msg(user "first ask") → tl#0(user_input) → msg(assistant "answer one") → tl#1(thought_plan)
// → msg(user "second ask") → msg(assistant "answer two") → tl#2(thought_plan)
// → msg(user "third ask") → msg(assistant "answer three")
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

// tl#0(user_input "first ask") → msg(user "first ask") → msg(assistant "answer one")
// → tl#1(thought_plan) → msg(user "second ask") → msg(assistant "answer two")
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

	if _, _, err := ReadRolloutMemoryToThinklink(path, 9, DefaultRolloutReadOptions()); !errors.Is(err, ErrThinklinkOrdinalOutOfRange) {
		t.Errorf("ordinal 9: err = %v, want ErrThinklinkOrdinalOutOfRange", err)
	}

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

func TestReadRolloutMemoryToThinklinkRaisesMaxSizeForAppend(t *testing.T) {
	const pairs = 160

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

	full, _, err := ReadRolloutMemory(path, DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if full.MaxSize != 300 {
		t.Errorf("整读 MaxSize = %d, want 300（只修 fork 这条新路径）", full.MaxSize)
	}
}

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
	if info.SessionID != "sess-fork" || info.CWD != "/repo" {
		t.Errorf("info = {SessionID:%q CWD:%q}, want {sess-fork /repo}", info.SessionID, info.CWD)
	}
}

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
