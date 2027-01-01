package blackboard

import (
	"strings"
	"sync"
	"testing"
)

func TestGenerateNoteFilenameSurvivesConstantRandomness(t *testing.T) {
	old := noteRandom
	noteRandom = func(b []byte) (int, error) {
		for i := range b {
			b[i] = 0xAB
		}
		return len(b), nil
	}
	t.Cleanup(func() { noteRandom = old })

	const n = 500
	seen := make(map[string]bool, n)
	prefix := ""
	for i := 0; i < n; i++ {
		name, err := GenerateNoteFilename()
		if err != nil {
			t.Fatalf("GenerateNoteFilename %d: %v", i, err)
		}
		if i == 0 {
			prefix = name[:strings.Index(name, "-")]
		}
		if !strings.HasPrefix(name, prefix) {
			t.Fatalf("第 %d 条 %q 没带同一个时间戳+随机段 %q：本用例没有把随机性关掉，测的是运气", i, name, prefix)
		}
		if seen[name] {
			t.Fatalf("第 %d 次生成重名 %q：随机段之外没有唯一性来源，写盘时 rename 会吃掉前一张", i, name)
		}
		seen[name] = true
	}
	if len(seen) != n {
		t.Errorf("拿到 %d 个不同名字, want %d", len(seen), n)
	}
}

func TestConcurrentWriteNotesNeverCollide(t *testing.T) {
	t.Setenv("YAGENT_NOTES_ROOT", t.TempDir())
	board := "board-stem-uniqueness"

	const n = 200

	refs := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ref, err := WriteNote(NoteInput{
				BoardID: board,
				Agent:   "repo_agent",
				Tool:    "delegate_repo",
				Task:    "同一个任务被并发委派两次",
				Summary: "结论",
				Body:    "正文",
				Status:  "ok",
			})
			if err != nil {
				t.Errorf("WriteNote %d: %v", i, err)
				return
			}
			refs[i] = ref
		}(i)
	}
	wg.Wait()

	seen := map[string]bool{}
	for _, r := range refs {
		if r == "" {
			continue
		}
		if seen[r] {
			t.Errorf("两张便签共用 noteRef %q —— 后写的会把先写的正文吃掉，而没有任何错误", r)
		}
		seen[r] = true
	}
	if len(seen) != n {
		t.Errorf("拿到 %d 个不同 noteRef, want %d", len(seen), n)
	}
}
