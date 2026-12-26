package steering

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// TestMailboxSeqSinceCursorPending 钉住游标语义：Seq 从 1 递增、Since 只返回 Seq > cursor
// 的副本且不消费（同一个 cursor 重复调用幂等）、Pending 计的是差集条数。
func TestMailboxSeqSinceCursorPending(t *testing.T) {
	mb := NewMailbox()
	if got := mb.Cursor(); got != 0 {
		t.Fatalf("空邮箱 Cursor() = %d, want 0", got)
	}
	if got := mb.Since(0); got != nil {
		t.Errorf("空邮箱 Since(0) = %v, want nil", got)
	}
	if got := mb.Pending(0); got != 0 {
		t.Errorf("空邮箱 Pending(0) = %d, want 0", got)
	}

	for i, text := range []string{"first", "second", "third"} {
		msg, err := mb.Post(text, "tui")
		if err != nil {
			t.Fatalf("Post(%q) error = %v", text, err)
		}
		if msg.Seq != int64(i+1) {
			t.Errorf("Post(%q).Seq = %d, want %d", text, msg.Seq, i+1)
		}
		if msg.Text != text || msg.Source != "tui" || msg.At.IsZero() {
			t.Errorf("Post(%q) = %+v, want Text/Source/At 都填好", text, msg)
		}
	}

	if got := mb.Cursor(); got != 3 {
		t.Errorf("Cursor() = %d, want 3", got)
	}
	for _, tc := range []struct {
		cursor int64
		want   int
	}{{0, 3}, {1, 2}, {2, 1}, {3, 0}, {99, 0}, {-5, 3}} {
		if got := mb.Pending(tc.cursor); got != tc.want {
			t.Errorf("Pending(%d) = %d, want %d", tc.cursor, got, tc.want)
		}
	}

	all := mb.Since(0)
	if len(all) != 3 || all[0].Seq != 1 || all[2].Seq != 3 || all[0].Text != "first" {
		t.Fatalf("Since(0) = %+v, want Seq 1..3 的副本", all)
	}

	// 不消费：同一个 cursor 重复调用必须给出同样的结果。
	first := mb.Since(1)
	second := mb.Since(1)
	if len(first) != 2 || len(second) != 2 || first[0].Seq != 2 || second[0].Seq != 2 {
		t.Errorf("Since(1) 两次 = %+v / %+v, want 幂等且从 Seq 2 开始", first, second)
	}
	if got := mb.Since(3); got != nil {
		t.Errorf("Since(3) = %v, want nil（游标已是最新）", got)
	}

	// 返回的是副本：改返回值不许改到邮箱里的那条。
	all[0].Text = "MUTATED"
	if got := mb.Since(0)[0].Text; got != "first" {
		t.Errorf("改 Since 返回值后邮箱里成了 %q, want \"first\"（必须是副本）", got)
	}
}

// TestMailboxPostTrimsAndRejects 钉住拒绝面：空/纯空白拒绝、超 MaxTextLen 字符拒绝（不截断），
// 上限按 rune 口径算（中文一个字算一字符），被拒绝的投递不许占用 Seq。
func TestMailboxPostTrimsAndRejects(t *testing.T) {
	mb := NewMailbox()
	for _, text := range []string{"", "   \n\t  "} {
		if _, err := mb.Post(text, "tui"); !errors.Is(err, ErrEmptyText) {
			t.Errorf("Post(%q) error = %v, want ErrEmptyText", text, err)
		}
	}

	tooLong := strings.Repeat("长", MaxTextLen+1)
	if _, err := mb.Post(tooLong, "tui"); !errors.Is(err, ErrTextTooLong) {
		t.Errorf("Post(超长 rune) error = %v, want ErrTextTooLong", err)
	}

	// 恰好 MaxTextLen 个字符必须通过 —— 上限是字符（rune）而不是字节。
	msg, err := mb.Post(strings.Repeat("长", MaxTextLen), "http")
	if err != nil {
		t.Fatalf("Post(恰好 MaxTextLen 字符) error = %v, want nil", err)
	}
	if got := utf8.RuneCountInString(msg.Text); got != MaxTextLen {
		t.Errorf("贴边文本 rune 数 = %d, want %d", got, MaxTextLen)
	}

	// 首尾空白被 trim 掉（存进去的也是 trim 过的）。
	padded, err := mb.Post("  switch to postgres  \n", "tui")
	if err != nil {
		t.Fatalf("Post(padded) error = %v", err)
	}
	if padded.Text != "switch to postgres" {
		t.Errorf("Post(padded).Text = %q, want %q", padded.Text, "switch to postgres")
	}

	// 被拒绝的投递不占 Seq：上面只有 2 次成功（贴边文本 + padded） → Cursor 恰好 2。
	if got := mb.Cursor(); got != 2 {
		t.Errorf("Cursor() = %d, want 2（被拒绝的投递不许推进 Seq）", got)
	}
}

// TestMailboxConcurrentPost 钉住并发投递：总条数正确、Seq 严格递增且无重复。
// 需要 `go test -race` 才有牙齿（数据竞争会让这条红）。
func TestMailboxConcurrentPost(t *testing.T) {
	const workers, perWorker = 8, 25
	mb := NewMailbox()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				if _, err := mb.Post(fmt.Sprintf("worker-%d-msg-%d", w, i), "tui"); err != nil {
					t.Errorf("并发 Post error = %v", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	total := workers * perWorker
	if got := mb.Cursor(); got != int64(total) {
		t.Errorf("Cursor() = %d, want %d", got, total)
	}
	msgs := mb.Since(0)
	if len(msgs) != total {
		t.Fatalf("Since(0) 条数 = %d, want %d", len(msgs), total)
	}
	if got := mb.Pending(0); got != total {
		t.Errorf("Pending(0) = %d, want %d", got, total)
	}
	seen := make(map[int64]bool, total)
	prev := int64(0)
	for _, m := range msgs {
		if seen[m.Seq] {
			t.Fatalf("Seq %d 重复（并发下 Seq 必须唯一）", m.Seq)
		}
		seen[m.Seq] = true
		if m.Seq != prev+1 {
			t.Fatalf("Seq 不连续：%d 之后是 %d", prev, m.Seq)
		}
		prev = m.Seq
	}
}

// TestMailboxNilSafety 钉住 nil-safe：ctx 上没挂邮箱是常态，调用点靠 From 返回 nil +
// 各方法对 nil receiver 安全这两条，才能一行接进去而不在每个调用点写守卫。
func TestMailboxNilSafety(t *testing.T) {
	if got := From(context.Background()); got != nil {
		t.Errorf("From(Background) = %v, want nil", got)
	}
	if got := From(nil); got != nil {
		t.Errorf("From(nil ctx) = %v, want nil", got)
	}
	mb := NewMailbox()
	if got := From(WithMailbox(context.Background(), mb)); got != mb {
		t.Errorf("From(WithMailbox(ctx)) = %p, want %p", got, mb)
	}
	if got := From(WithMailbox(context.Background(), nil)); got != nil {
		t.Errorf("挂了个 nil 邮箱时 From = %v, want nil", got)
	}

	var nilMB *Mailbox
	if _, err := nilMB.Post("x", "tui"); !errors.Is(err, ErrNilMailbox) {
		t.Errorf("nil Mailbox.Post error = %v, want ErrNilMailbox", err)
	}
	if got := nilMB.Cursor(); got != 0 {
		t.Errorf("nil Mailbox.Cursor() = %d, want 0", got)
	}
	if got := nilMB.Since(0); got != nil {
		t.Errorf("nil Mailbox.Since(0) = %v, want nil", got)
	}
	if got := nilMB.Pending(0); got != 0 {
		t.Errorf("nil Mailbox.Pending(0) = %d, want 0", got)
	}
}

// TestFormatCarriesThreeLayers 钉住注入文案的三层意思：这是运行中的实时指令 /
// 与此前计划冲突时以它为准 / 继续手头工作不要从头重来。
func TestFormatCarriesThreeLayers(t *testing.T) {
	got := Format(Message{Seq: 7, Text: "switch to postgres", Source: "tui"})
	for _, want := range []string{
		"USER STEERING",
		"switch to postgres",
		"supersedes your earlier plan wherever they conflict",
		"Do not restart from scratch",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Format() 缺少 %q：\n%s", want, got)
		}
	}
}
