package http

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"yagent/internal/app"
	"yagent/internal/datamanager"
	"yagent/internal/memory"
	"yagent/internal/steering"
	"yagent/internal/supervise"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/olahol/melody"
)

// Server HTTP服务器结构
type Server struct {
	taskManager *TaskManager
	yagent      *app.Yagent
	dataManager *datamanager.DataManager
	melody      *melody.Melody
	router      *gin.Engine
}

// NewServer 创建新的HTTP服务器
func NewServer(yagent *app.Yagent) *Server {
	// 创建 WebSocket 管理器
	m := melody.New()
	m.Config.MessageBufferSize = 256

	// 从配置中获取全局任务超时
	taskTimeout := time.Duration(0)
	if yagent.GetClient() != nil && yagent.GetClient().Config != nil {
		taskTimeout = yagent.GetClient().Config.TaskTimeout
	}

	// 创建全局任务管理器
	taskManager := NewTaskManager(m, taskTimeout)

	// 初始化数据管理器
	dataManager, err := datamanager.NewDataManager()
	if err != nil {
		slog.Error("Failed to initialize DataManager", "error", err)
	} else {
		dataManager.Start()
		defer dataManager.Stop()
	}

	// 设置 WebSocket 处理器
	HandleWebSocket(m, taskManager, yagent, dataManager)

	// 使用 gin 创建路由
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(gin.LoggerWithConfig(gin.LoggerConfig{
		SkipPaths: []string{"/api/task_status"},
	}))

	server := &Server{
		taskManager: taskManager,
		yagent:      yagent,
		dataManager: dataManager,
		melody:      m,
		router:      r,
	}

	server.setupRoutes()
	return server
}

// setupRoutes 设置所有路由
func (s *Server) setupRoutes() {
	// 添加 CORS 支持
	s.router.Use(func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization")
		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}
		c.Next()
	})

	// WebSocket 路由
	s.router.GET("/ws", func(c *gin.Context) {
		s.melody.HandleRequest(c.Writer, c.Request)
	})

	// 处理编程任务的API（兼容原有HTTP接口）
	s.router.POST("/api/start_task", s.handleStartTask)

	// 查询任务状态的API
	s.router.GET("/api/task_status", s.handleTaskStatus)

	// 获取对话记忆的API
	s.router.GET("/api/memory", s.handleGetMemory)

	// 清空对话记忆的API
	s.router.DELETE("/api/memory", s.handleClearMemory)

	// 取消任务的API
	s.router.POST("/api/cancel_task", s.handleCancelTask)
	s.router.POST("/api/pause_task", s.handlePauseTask)
	s.router.POST("/api/continue_task", s.handleContinueTask)

	// 运行中投递转向指令（实时 steering）
	s.router.POST("/api/steer_task", s.handleSteerTask)

	// 获取特定类型消息的API
	s.router.GET("/api/memory/:type", s.handleGetMemoryByType)

	// 获取历史任务列表
	s.router.GET("/api/history", s.handleListHistory)

	// 加载历史任务
	s.router.POST("/api/load_task", s.handleLoadTask)
}

func (s *Server) handleListHistory(c *gin.Context) {
	if s.dataManager == nil {
		c.JSON(500, gin.H{"error": "DataManager not initialized"})
		return
	}

	limit := 50 // Default limit
	history, err := s.dataManager.ListTaskHistory(limit)
	if err != nil {
		slog.Error("Failed to list task history", "error", err)
		c.JSON(500, gin.H{"error": "Failed to list task history"})
		return
	}

	c.JSON(200, history)
}

func (s *Server) handleLoadTask(c *gin.Context) {
	var req struct {
		TaskID     string `json:"task_id"`
		ProjectDir string `json:"project_dir"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid request body"})
		return
	}
	if req.TaskID == "" {
		c.JSON(400, gin.H{"error": "task_id is required"})
		return
	}

	if s.dataManager == nil {
		c.JSON(500, gin.H{"error": "DataManager not initialized"})
		return
	}

	// 检查任务是否已经在运行
	if _, ok := s.taskManager.GetTask(req.TaskID); ok {
		// 已经在运行，直接返回成功
		c.JSON(200, gin.H{"task_id": req.TaskID, "message": "Task is already running"})
		return
	}

	// 加载Memory
	mem, err := s.dataManager.LoadTaskMemory(req.TaskID)
	if err != nil {
		slog.Error("Failed to load task memory", "error", err, "task_id", req.TaskID)
		c.JSON(404, gin.H{"error": "Task memory not found"})
		return
	}

	// 创建新任务，使用加载的Memory
	// 使用用户提供的ProjectDir，或者如果为空则尝试从Memory中推断（如果可能），或者设为空。
	// 这里我们假设如果为空，用户可能只是想查看。
	// 但为了支持继续任务，我们应该尽量有ProjectDir。
	// 如果前端在Load时无法提供ProjectDir（因为可能不在历史记录中），我们可能需要让用户选择。
	// 暂时只使用请求中的ProjectDir。

	// 从配置中获取任务超时
	taskTimeout := time.Duration(0)
	if s.yagent.GetClient() != nil && s.yagent.GetClient().Config != nil {
		taskTimeout = s.yagent.GetClient().Config.TaskTimeout
	}

	// 创建可取消的上下文（带暂停闸门），如果配置了超时则使用 WithTimeout
	ctx, cancel := NewTaskContext(taskTimeout)
	task := &Task{
		ID:         req.TaskID,
		Status:     TaskStatusRunning,
		ProjectDir: req.ProjectDir,
		CreatedAt:  time.Now(), // This is technically "restored at"
		UpdatedAt:  time.Now(),
		Memory:     mem,
		Context:    ctx,
		CancelFunc: cancel,
	}

	s.taskManager.AddTask(task)
	slog.Info("Task loaded/restored", "task_id", req.TaskID)

	c.JSON(200, gin.H{"task_id": req.TaskID, "message": "Task loaded successfully"})
}

func (s *Server) handleStartTask(c *gin.Context) {
	var req CodingTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid request body"})
		return
	}
	if req.ProjectDir == "" {
		c.JSON(400, gin.H{"error": "project_dir is required"})
		return
	}
	if req.TaskDesc == "" {
		c.JSON(400, gin.H{"error": "task_desc is required"})
		return
	}
	slog.Info("HTTP coding task submitted", "project_dir", req.ProjectDir, "task_desc", req.TaskDesc)

	// 从配置中获取任务超时
	taskTimeout := time.Duration(0)
	if s.yagent.GetClient() != nil && s.yagent.GetClient().Config != nil {
		taskTimeout = s.yagent.GetClient().Config.TaskTimeout
	}

	// 创建可取消的上下文（带暂停闸门），如果配置了超时则使用 WithTimeout
	ctx, cancel := NewTaskContext(taskTimeout)

	var task *Task

	if req.TaskID != "" {
		// 尝试查找现有任务
		existingTask, ok := s.taskManager.GetTask(req.TaskID)
		if ok {
			// 如果任务正在运行，拒绝请求（或者可以设计为排队）
			if existingTask.Status == TaskStatusRunning {
				cancel()
				c.JSON(409, gin.H{"error": "Task is already running"})
				return
			}
			task = existingTask
			task.Status = TaskStatusRunning
			task.UpdatedAt = time.Now()
			task.CancelFunc = cancel
			task.Context = ctx
			// 闸门跟着 ctx 一起换：Task.Gate() 是从 ctx 读回来的，所以这里没有第二个
			// 地方需要记得改 —— 旧闸门属于已经结束的那一轮，留着它只会停错对象。
			// 保留 Memory，不重新创建
			slog.Info("Continuing existing task", "task_id", task.ID)
		} else {
			// 如果内存中没有，尝试从 DataManager 加载 Memory
			// 这通常发生在服务重启后，但 WebUI 保留了 task_id
			mem, err := s.dataManager.LoadTaskMemory(req.TaskID)
			if err == nil {
				task = &Task{
					ID:         req.TaskID,
					Status:     TaskStatusRunning,
					ProjectDir: req.ProjectDir,
					CreatedAt:  time.Now(), // 实际上是恢复时间
					UpdatedAt:  time.Now(),
					Memory:     mem,
					Context:    ctx,
					CancelFunc: cancel,
				}
				s.taskManager.AddTask(task)
				slog.Info("Restored task from memory", "task_id", req.TaskID)
			} else {
				// 如果无法加载 Memory，回退到创建新任务，但使用请求的 TaskID (或者生成新的，这里选择生成新的以避免混淆，或者报错)
				// 为了稳健性，如果找不到以前的 Memory，我们把它当作新任务，但最好通知用户。
				// 这里我们选择创建一个新任务，但使用请求的 ID，这样前端不用改 ID。
				// 不过要注意，如果前端以为有 Memory 但实际没有，可能会很奇怪。
				// 既然是 start_task，如果找不到之前的，就当新的开始吧。
				task = &Task{
					ID:         req.TaskID,
					Status:     TaskStatusRunning,
					ProjectDir: req.ProjectDir,
					CreatedAt:  time.Now(),
					UpdatedAt:  time.Now(),
					Memory:     memory.NewConversationMemory(300),
					Context:    ctx,
					CancelFunc: cancel,
				}
				s.taskManager.AddTask(task)
				slog.Info("Task memory not found, starting fresh with provided ID", "task_id", req.TaskID)
			}
		}
	} else {
		// 创建新任务
		task = &Task{
			ID:         uuid.New().String(),
			Status:     TaskStatusRunning,
			ProjectDir: req.ProjectDir,
			CreatedAt:  time.Now(),
			UpdatedAt:  time.Now(),
			Memory:     memory.NewConversationMemory(300),
			Context:    ctx,
			CancelFunc: cancel,
		}
		s.taskManager.AddTask(task)
		slog.Info("Task created", "task_id", task.ID)
	}

	// 后台执行任务。这条 goroutine 挂在进程根域、按任务 ID 命名：它是"任务本身"，
	// 不属于任务 ctx 上那个域（那个域装它起的后台工作，收尾时会等 —— 把它自己算进去
	// 就是等自己）。
	supervise.Root().Go("http/task/"+task.ID, func(context.Context) {
		ExecuteTask(task.ID, req.ProjectDir, req.TaskDesc, s.taskManager, s.yagent, s.dataManager)
	})

	c.JSON(200, CodingTaskResponse{TaskID: task.ID})
}

func (s *Server) handleTaskStatus(c *gin.Context) {
	taskID := c.Query("task_id")
	if taskID == "" {
		c.JSON(400, gin.H{"error": "task_id is required"})
		return
	}
	task, ok := s.taskManager.GetTask(taskID)
	if !ok {
		c.JSON(404, gin.H{"error": "task not found"})
		return
	}
	c.JSON(200, gin.H{
		"task_id":    task.ID,
		"status":     task.Status,
		"result":     task.Result,
		"error":      task.Error,
		"progress":   task.Progress,
		"created_at": task.CreatedAt,
		"updated_at": task.UpdatedAt,
		"memory": gin.H{
			"messages": task.Memory.GetMessages(),
			"size":     task.Memory.Size(),
			"max_size": task.Memory.MaxSize,
		},
	})
}

func (s *Server) handleGetMemory(c *gin.Context) {
	taskID := c.Query("task_id")
	if taskID == "" {
		c.JSON(400, MemoryResponse{Error: "task_id is required"})
		return
	}

	task, ok := s.taskManager.GetTask(taskID)
	if !ok {
		c.JSON(404, MemoryResponse{Error: "task not found"})
		return
	}

	response := MemoryResponse{
		Messages: task.Memory.GetMessages(),
		Size:     task.Memory.Size(),
		MaxSize:  task.Memory.MaxSize,
	}
	c.IndentedJSON(200, response)
}

func (s *Server) handleClearMemory(c *gin.Context) {
	taskID := c.Query("task_id")
	if taskID == "" {
		c.JSON(400, ClearMemoryResponse{Error: "task_id is required"})
		return
	}

	task, ok := s.taskManager.GetTask(taskID)
	if !ok {
		c.JSON(404, ClearMemoryResponse{Error: "task not found"})
		return
	}

	task.Memory.Clear()
	response := ClearMemoryResponse{
		Success: true,
		Message: "Memory cleared successfully",
	}
	slog.Info("Memory cleared", "task_id", taskID)
	c.JSON(200, response)
}

func (s *Server) handleCancelTask(c *gin.Context) {
	var req struct {
		TaskID string `json:"task_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid request body"})
		return
	}
	if req.TaskID == "" {
		c.JSON(400, gin.H{"error": "task_id is required"})
		return
	}

	slog.Info("Cancel task", "task_id", req.TaskID)
	success := s.taskManager.CancelTask(req.TaskID)

	if success {
		c.JSON(200, gin.H{
			"task_id": req.TaskID,
			"message": "Task cancelled successfully",
		})
		slog.Info("Task cancelled successfully", "task_id", req.TaskID)
	} else {
		c.JSON(404, gin.H{"error": "Task not found or not running"})
		slog.Warn("Failed to cancel task", "task_id", req.TaskID)
	}
}

// handlePauseTask 按下任务的暂停闸门：执行在下一个 step 边界停住，ctx 不取消。
// 与 cancel_task 的区别就是这停住的代价 —— 取消不可复活，暂停可以（/continue_task）。
func (s *Server) handlePauseTask(c *gin.Context) {
	var req struct {
		TaskID string `json:"task_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid request body"})
		return
	}
	if req.TaskID == "" {
		c.JSON(400, gin.H{"error": "task_id is required"})
		return
	}

	if !s.taskManager.PauseTask(req.TaskID) {
		c.JSON(409, gin.H{"error": "Task not found, has no pause gate, or is not running"})
		return
	}
	c.JSON(200, gin.H{
		"task_id": req.TaskID,
		"status":  TaskStatusPaused,
		"message": "Task will stop at the next step boundary",
	})
}

// handleContinueTask 放开闸门。已取消的任务救不回来（A 层只在进程内有效），
// 所以这里会明确拒绝而不是假装继续。
func (s *Server) handleContinueTask(c *gin.Context) {
	var req struct {
		TaskID string `json:"task_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid request body"})
		return
	}
	if req.TaskID == "" {
		c.JSON(400, gin.H{"error": "task_id is required"})
		return
	}

	if !s.taskManager.ContinueTask(req.TaskID) {
		c.JSON(409, gin.H{"error": "Task not found or was not paused"})
		return
	}
	c.JSON(200, gin.H{
		"task_id": req.TaskID,
		"status":  TaskStatusRunning,
		"message": "Task resumed from the step boundary",
	})
}

// handleSteerTask 向运行中的任务投递一条实时转向指令（steering）。
//
// 与 /api/cancel_task 的差别是"不重来"：取消之后那一轮的副作用已经落了一半，重开等于
// 把它们再做一遍；steering 只是往任务 ctx 的邮箱里追加一条消息，执行侧（Director 的
// planner 主循环、子 Agent 的 RunAgentLoop）在下一个 step 边界把它注入成一条 user 消息。
//
// 拒绝必须是真的拒绝（同 pause 那一组的判据）：任务不存在 → 404；ctx 上没有邮箱
// （绕过 NewTaskContext 建的旧路径）→ 409；文本被 Post 拒绝（空 / 超过 MaxTextLen）→ 400。
func (s *Server) handleSteerTask(c *gin.Context) {
	var req struct {
		TaskID  string `json:"task_id"`
		Message string `json:"message"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid request body"})
		return
	}
	if req.TaskID == "" {
		c.JSON(400, gin.H{"error": "task_id is required"})
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		c.JSON(400, gin.H{"error": "message is required"})
		return
	}

	task, ok := s.taskManager.GetTask(req.TaskID)
	if !ok {
		c.JSON(404, gin.H{"error": "task not found"})
		return
	}
	mb := steering.From(task.Context)
	if mb == nil {
		c.JSON(409, gin.H{"error": "this task's ctx carries no steering mailbox"})
		return
	}
	if _, err := mb.Post(req.Message, "http"); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	slog.Info("Steering queued", "task_id", req.TaskID)
	c.JSON(200, gin.H{
		"task_id": req.TaskID,
		"message": "steering queued",
	})
}

func (s *Server) handleGetMemoryByType(c *gin.Context) {
	taskID := c.Query("task_id")
	if taskID == "" {
		c.JSON(400, MemoryResponse{Error: "task_id is required"})
		return
	}

	task, ok := s.taskManager.GetTask(taskID)
	if !ok {
		c.JSON(404, MemoryResponse{Error: "task not found"})
		return
	}

	messageType := c.Param("type")

	var msgType memory.MessageType
	switch messageType {
	case "system":
		msgType = memory.MessageTypeSystem
	case "human":
		msgType = memory.MessageTypeHuman
	case "assistant":
		msgType = memory.MessageTypeAssistant
	case "tool":
		msgType = memory.MessageTypeTool
	default:
		c.JSON(400, MemoryResponse{Error: "invalid message type. Valid types: system, human, assistant, tool"})
		return
	}

	messages := task.Memory.GetMessagesByType(msgType)
	response := MemoryResponse{
		Messages: messages,
		Size:     len(messages),
		MaxSize:  task.Memory.MaxSize,
	}
	c.JSON(200, response)
}

// Run 启动HTTP服务器
func (s *Server) Run(port int) error {
	slog.Info("AI Coding Assistant HTTP server started", "port", port)
	slog.Info("WebSocket server available at", "ws_url", fmt.Sprintf("ws://localhost:%d/ws", port))
	return s.router.Run(fmt.Sprintf(":%d", port))
}
