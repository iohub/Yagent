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

// Server is the HTTP server struct
type Server struct {
	taskManager *TaskManager
	yagent      *app.Yagent
	dataManager *datamanager.DataManager
	melody      *melody.Melody
	router      *gin.Engine
}

// NewServer creates a new HTTP server
func NewServer(yagent *app.Yagent) *Server {
	// create the WebSocket manager
	m := melody.New()
	m.Config.MessageBufferSize = 256

	// take the global task timeout from the config
	taskTimeout := time.Duration(0)
	if yagent.GetClient() != nil && yagent.GetClient().Config != nil {
		taskTimeout = yagent.GetClient().Config.TaskTimeout
	}

	// create the global task manager
	taskManager := NewTaskManager(m, taskTimeout)

	// initialize the data manager
	dataManager, err := datamanager.NewDataManager()
	if err != nil {
		slog.Error("Failed to initialize DataManager", "error", err)
	} else {
		dataManager.Start()
		defer dataManager.Stop()
	}

	// register the WebSocket handler
	HandleWebSocket(m, taskManager, yagent, dataManager)

	// build the router with gin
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

// setupRoutes registers every route
func (s *Server) setupRoutes() {
	// add CORS support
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

	// WebSocket route
	s.router.GET("/ws", func(c *gin.Context) {
		s.melody.HandleRequest(c.Writer, c.Request)
	})

	// API to run a coding task (compatible with the original HTTP endpoint)
	s.router.POST("/api/start_task", s.handleStartTask)

	// API to query task status
	s.router.GET("/api/task_status", s.handleTaskStatus)

	// API to fetch the conversation memory
	s.router.GET("/api/memory", s.handleGetMemory)

	// API to clear the conversation memory
	s.router.DELETE("/api/memory", s.handleClearMemory)

	// API to cancel a task
	s.router.POST("/api/cancel_task", s.handleCancelTask)
	s.router.POST("/api/pause_task", s.handlePauseTask)
	s.router.POST("/api/continue_task", s.handleContinueTask)

	// deliver a steering instruction to a running task (real-time steering)
	s.router.POST("/api/steer_task", s.handleSteerTask)

	// API to fetch messages of a given type
	s.router.GET("/api/memory/:type", s.handleGetMemoryByType)

	// list of historical tasks
	s.router.GET("/api/history", s.handleListHistory)

	// load a historical task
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

	// check whether the task is already running
	if _, ok := s.taskManager.GetTask(req.TaskID); ok {
		// already running: return success directly
		c.JSON(200, gin.H{"task_id": req.TaskID, "message": "Task is already running"})
		return
	}

	// load the Memory
	mem, err := s.dataManager.LoadTaskMemory(req.TaskID)
	if err != nil {
		slog.Error("Failed to load task memory", "error", err, "task_id", req.TaskID)
		c.JSON(404, gin.H{"error": "Task memory not found"})
		return
	}

	// create a new task using the loaded Memory
	// Use the ProjectDir from the request; if empty, try to infer it from Memory (if possible), else leave it empty.
	// The assumption here is that an empty value means the user may only want to look.
	// But to support continuing a task we should try to have a ProjectDir.
	// If the frontend cannot supply a ProjectDir on Load (it may not be in the history), we may need the user to pick one.
	// For now, only use the ProjectDir from the request.

	// take the task timeout from the config
	taskTimeout := time.Duration(0)
	if s.yagent.GetClient() != nil && s.yagent.GetClient().Config != nil {
		taskTimeout = s.yagent.GetClient().Config.TaskTimeout
	}

	// create a cancellable context (with a pause gate), using WithTimeout when a timeout is configured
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

	// take the task timeout from the config
	taskTimeout := time.Duration(0)
	if s.yagent.GetClient() != nil && s.yagent.GetClient().Config != nil {
		taskTimeout = s.yagent.GetClient().Config.TaskTimeout
	}

	// create a cancellable context (with a pause gate), using WithTimeout when a timeout is configured
	ctx, cancel := NewTaskContext(taskTimeout)

	var task *Task

	if req.TaskID != "" {
		// try to find an existing task
		existingTask, ok := s.taskManager.GetTask(req.TaskID)
		if ok {
			// refuse the request if the task is running (or it could be queued by design)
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
			// The gate moves with the ctx: Task.Gate() reads it back from the ctx, so no second
			// place needs remembering to update it — the old gate belongs to the finished round and would stop the wrong task.
			// keep the Memory, do not recreate it
			slog.Info("Continuing existing task", "task_id", task.ID)
		} else {
			// if it is not in memory, try to load the Memory from the DataManager
			// this usually happens after a service restart while the WebUI kept the task_id
			mem, err := s.dataManager.LoadTaskMemory(req.TaskID)
			if err == nil {
				task = &Task{
					ID:         req.TaskID,
					Status:     TaskStatusRunning,
					ProjectDir: req.ProjectDir,
					CreatedAt:  time.Now(), // actually the recovery time
					UpdatedAt:  time.Now(),
					Memory:     mem,
					Context:    ctx,
					CancelFunc: cancel,
				}
				s.taskManager.AddTask(task)
				slog.Info("Restored task from memory", "task_id", req.TaskID)
			} else {
				// If the Memory cannot be loaded, fall back to creating a new task with the requested TaskID (or generating a new one, chosen here to avoid confusion)
				// For robustness, treat a missing previous Memory as a new task, though the user would better be told.
				// We choose here to create a new task using the requested ID, so the frontend does not need to change it.
				// Note that if the frontend thinks there is a Memory and there is none, that could look odd.
				// Since this is start_task, just start fresh when the previous one is not found.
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
		// create a new task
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

	// Run the task in the background. This goroutine hangs off the process root scope and is named by task ID: it is "the task itself" and
	// does not belong to the scope on the task ctx (that scope holds background work it starts and waits for it at wrap-up — counting
	// itself in it would mean waiting for itself).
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

// handlePauseTask engages the task's pause gate: execution stops at the next step boundary, the ctx is not cancelled.
// The difference from cancel_task is the cost of stopping — cancel is irreversible, pause is not (/continue_task).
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

// handleContinueTask releases the gate. A cancelled task cannot be rescued (layer A works only within the process),
// so this refuses explicitly rather than pretending to continue.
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

// handleSteerTask delivers a real-time steering instruction to a running task.
//
// The difference from /api/cancel_task is "no redo": after cancelling, that round's side effects have already half landed, and starting
// over repeats them; steering only appends a message to the task ctx's mailbox, and the execution side (Director's
// planner main loop, the sub-agent's RunAgentLoop) injects it as a user message at the next step boundary.
//
// A refusal must be a real refusal (same criteria as the pause group): no such task → 404; no mailbox on
// the ctx (a legacy path bypassing NewTaskContext) → 409; text rejected by Post (empty / over MaxTextLen) → 400.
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

// Run starts the HTTP server
func (s *Server) Run(port int) error {
	slog.Info("AI Coding Assistant HTTP server started", "port", port)
	slog.Info("WebSocket server available at", "ws_url", fmt.Sprintf("ws://localhost:%d/ws", port))
	return s.router.Run(fmt.Sprintf(":%d", port))
}
