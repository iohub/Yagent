package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/messaging"
)

//

type guardAuthProbe struct {
	tool   string
	params map[string]interface{}
}

type guardResponder struct {
	confirm *UserConfirmManager
	answer  atomic.Pointer[string]
	asked   atomic.Int64
}

func (r *guardResponder) ID() string { return "guard-test-responder" }

func (r *guardResponder) Types() []messaging.EventType {
	return []messaging.EventType{messaging.EventType("user_help_needed")}
}

func (r *guardResponder) Consume(_ context.Context, ev *messaging.Event) error {
	content, ok := ev.Content.(map[string]interface{})
	if !ok {
		return nil
	}
	r.asked.Add(1)
	requestID, _ := content["request_id"].(string)
	if requestID == "" {
		return nil
	}
	if ans := r.answer.Load(); ans != nil {
		r.confirm.OnUserResponse(requestID, *ans)
	}
	return nil
}

// confirm.SetPublisher → NewWorkspaceGuard(workDir, confirm) → RegisterConsumer(confirm)
type guardAuthHarness struct {
	dispatcher *messaging.MessageDispatcher
	publisher  *messaging.MessagePublisher
	confirm    *UserConfirmManager
	responder  *guardResponder
}

func newGuardAuthHarness(t *testing.T) *guardAuthHarness {
	t.Helper()

	dispatcher := messaging.NewMessageDispatcher(256)
	publisher := messaging.NewMessagePublisher(dispatcher)
	confirm := NewUserConfirmManager()
	confirm.SetPublisher(publisher)

	h := &guardAuthHarness{
		dispatcher: dispatcher,
		publisher:  publisher,
		confirm:    confirm,
		responder:  &guardResponder{confirm: confirm},
	}
	dispatcher.RegisterConsumer(confirm)
	dispatcher.Subscribe(h.responder)

	t.Cleanup(dispatcher.Shutdown)
	return h
}

const (
	guardWaveSpinners = 16
	guardWaveIters    = 50
)

func runGuardWave(t *testing.T, g *WorkspaceGuard, probes []guardAuthProbe, wave int, answer string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)

	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < guardWaveSpinners; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start

			sawBypass := make(map[string]bool, len(probes))

			for it := 0; it < guardWaveIters; it++ {
				p := probes[(idx+it)%len(probes)]

				needs, reason := g.Check(p.tool, p.params)
				if needs && reason == "" {
					t.Errorf("wave %d: Check(%s) 要求授权却没给用户可读的理由", wave, p.tool)
					return
				}
				if needs && sawBypass[p.tool] {
					t.Errorf("wave %d(%s): Check(%s) 已放行后又要求授权 —— 读到拼出来的假状态",
						wave, answer, p.tool)
					return
				}
				if !needs {
					sawBypass[p.tool] = true
				}

				if it%2 == 0 {
					if err := g.RequestAuth(ctx, p.tool, "并发用例的授权请求"); err != nil {
						t.Errorf("wave %d(%s): RequestAuth(%s) = %v, want nil",
							wave, answer, p.tool, err)
						return
					}
				}
			}
		}(i)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < guardWaveSpinners*guardWaveIters/4; i++ {
			g.SetYoloMode(false)
		}
	}()

	close(start)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatalf("wave %d: 并发阶段没有结束 —— 疑似把等用户的 RequestConfirmation 包进了锁里", wave)
	}
}

func TestWorkspaceGuard_ConcurrentCheckAndRequestAuth(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	work := t.TempDir()
	outside := filepath.Join(filepath.Dir(work), "guard-concurrent-outside.txt")

	probes := []guardAuthProbe{
		{tool: "create_file", params: map[string]interface{}{"target_file": outside, "content": "x"}},
		{tool: "delete_file", params: map[string]interface{}{"file_paths": []interface{}{outside}}},
		{tool: "run_bash", params: map[string]interface{}{"command": "echo hi", "is_dangerous": true}},
		{tool: "browser_eval", params: map[string]interface{}{"js": "document.cookie"}},
	}

	h := newGuardAuthHarness(t)

	answers := []string{"allow_session", "allow_session", "allow_all_session", "allow_all_project"}
	for wave, ans := range answers {
		answer := ans
		h.responder.answer.Store(&answer)

		g := NewWorkspaceGuard(work, h.confirm)
		runGuardWave(t, g, probes, wave, answer)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		t.Cleanup(cancel)

		askedBefore := h.responder.asked.Load()
		for _, p := range probes {
			if err := g.RequestAuth(ctx, p.tool, "收尾再请求一次"); err != nil {
				t.Errorf("wave %d(%s): 收尾 RequestAuth(%s) = %v, want nil（已授权不该报错）",
					wave, answer, p.tool, err)
			}
			if needs, reason := g.Check(p.tool, p.params); needs || reason != "" {
				t.Errorf("wave %d(%s): 收尾 Check(%s) = (%v, %q), want (false, \"\")",
					wave, answer, p.tool, needs, reason)
			}
		}
		if extra := h.responder.asked.Load() - askedBefore; extra != 0 {
			t.Errorf("wave %d(%s): 已授权之后仍然弹了 %d 次授权框, want 0", wave, answer, extra)
		}
	}

	settingsPath := filepath.Join(os.Getenv("HOME"), ".yagent", "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("allow_all_project 之后 %s 应当存在: %v", settingsPath, err)
	}
	var settings struct {
		AuthorizedProjects map[string]bool `json:"authorized_projects"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("settings.json 必须是完整 JSON（半份文件会让下一次 loadProjectAuth 静默失败）: %v", err)
	}
	if !settings.AuthorizedProjects[filepath.Clean(work)] {
		t.Errorf("settings.json 缺少本次工作区的授权: %+v", settings.AuthorizedProjects)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(settingsPath), "*.tmp"))
	if len(leftovers) != 0 {
		t.Errorf("原子落盘留下中间态: %v", leftovers)
	}
}
