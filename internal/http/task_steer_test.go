package http

// task_steer_test.go — /api/steer_task 的对外契约。
//
// 与 task_pause_test.go 同一个判据：每个拒绝都必须是真的拒绝。把"任务不存在"
// "ctx 上没有邮箱"回成 200，客户端就会以为转向已经排上队，而实际上那句话没人读。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"yagent/internal/steering"

	"github.com/gin-gonic/gin"
)

// steerTestRouter 只挂这一条路由：整套 setupRoutes 会连带 /ws（要 melody 实例），
// 而这条用例要钉的只是 handler 自己的分支。
func steerTestRouter(tm *TaskManager) *gin.Engine {
	gin.SetMode(gin.TestMode)
	s := &Server{taskManager: tm}
	r := gin.New()
	r.POST("/api/steer_task", s.handleSteerTask)
	return r
}

func postSteerBody(t *testing.T, r *gin.Engine, body map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/steer_task", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// steerTestTask 造一条走 NewTaskContext 的运行中任务（ctx 上有闸门与邮箱）。
func steerTestTask(t *testing.T, tm *TaskManager, id string, withMailbox bool) *Task {
	t.Helper()
	ctx, cancel := NewTaskContext(0)
	t.Cleanup(cancel)
	if !withMailbox {
		// 绕过 NewTaskContext 的旧路径：ctx 上什么都没挂。
		ctx = t.Context()
	}
	task := &Task{
		ID:        id,
		Status:    TaskStatusRunning,
		Context:   ctx,
		UpdatedAt: time.Now(),
	}
	tm.AddTask(task)
	return task
}

func TestSteerTaskQueuesSteering(t *testing.T) {
	tm := NewTaskManager(nil, 0)
	task := steerTestTask(t, tm, "t-steer", true)
	r := steerTestRouter(tm)

	w := postSteerBody(t, r, map[string]interface{}{
		"task_id": "t-steer",
		"message": "  别改代码，只做只读分析  ",
	})
	if w.Code != 200 {
		t.Fatalf("status = %d, 要 200（body=%s）", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "steering queued") {
		t.Errorf("响应体 = %s, 要说清 steering 已排队", w.Body.String())
	}

	mb := steering.From(task.Context)
	if mb == nil {
		t.Fatal("夹具失效：任务 ctx 上没有邮箱")
	}
	msgs := mb.Since(0)
	if len(msgs) != 1 {
		t.Fatalf("邮箱里的条数 = %d, 要 1", len(msgs))
	}
	if msgs[0].Text != "别改代码，只做只读分析" {
		t.Errorf("邮箱文本 = %q, 要被 TrimSpace 之后的原文", msgs[0].Text)
	}
	if msgs[0].Source != "http" {
		t.Errorf("Source = %q, 要 %q", msgs[0].Source, "http")
	}
}

func TestSteerTaskRejectsWhatItCannotDo(t *testing.T) {
	tm := NewTaskManager(nil, 0)
	steerTestTask(t, tm, "with-mailbox", true)
	steerTestTask(t, tm, "no-mailbox", false)
	r := steerTestRouter(tm)

	cases := []struct {
		name string
		body map[string]interface{}
		want int
	}{
		{name: "缺 task_id", body: map[string]interface{}{"message": "改向"}, want: 400},
		{name: "缺 message", body: map[string]interface{}{"task_id": "with-mailbox"}, want: 400},
		{name: "空白 message", body: map[string]interface{}{"task_id": "with-mailbox", "message": "   "}, want: 400},
		{name: "任务不存在", body: map[string]interface{}{"task_id": "ghost", "message": "改向"}, want: 404},
		{name: "ctx 上没有邮箱", body: map[string]interface{}{"task_id": "no-mailbox", "message": "改向"}, want: 409},
		{name: "超长文本", body: map[string]interface{}{
			"task_id": "with-mailbox",
			"message": strings.Repeat("长", steering.MaxTextLen+1),
		}, want: 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := postSteerBody(t, r, tc.body)
			if w.Code != tc.want {
				t.Fatalf("status = %d, 要 %d（body=%s）", w.Code, tc.want, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "error") {
				t.Errorf("拒绝必须带 error 文案，实得 %s", w.Body.String())
			}
		})
	}

	// 被拒绝的那些请求一条都不许进邮箱。
	task, ok := tm.GetTask("with-mailbox")
	if !ok {
		t.Fatal("夹具里的任务不见了")
	}
	mb := steering.From(task.Context)
	if mb == nil {
		t.Fatal("夹具失效：任务 ctx 上没有邮箱")
	}
	if got := len(mb.Since(0)); got != 0 {
		t.Errorf("被拒绝的请求往邮箱里塞了 %d 条", got)
	}
}
