package tools

import (
	"context"
	"fmt"

	"yagent/internal/llm"
)

// MicroAgentTool enables agents to make raw LLM inference calls as a tool.
// ChatAgent and CodingAgent use this when they need a sub-LLM reasoning step
// with a custom system prompt, independent of the current conversation context.
type MicroAgentTool struct {
	LLM llm.Engine

	StreamHandler llm.StreamHandler // 可选的流式处理器，如果设置则使用流式推理
}

// NewMicroAgentTool creates a new MicroAgentTool with the given LLM client.
func NewMicroAgentTool(llm llm.Engine) *MicroAgentTool {
	return &MicroAgentTool{LLM: llm}
}

// Execute makes a raw LLM call with the provided system prompt and task.
// It returns the model's raw text output.
func (t *MicroAgentTool) Execute(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	systemPrompt, ok := params["system_prompt"].(string)
	if !ok || systemPrompt == "" {
		return nil, fmt.Errorf("system_prompt parameter is required and must be a non-empty string")
	}

	task, ok := params["task"].(string)
	if !ok || task == "" {
		return nil, fmt.Errorf("task parameter is required and must be a non-empty string")
	}

	messages := []llm.Message{
		{
			Role:    llm.RoleSystem,
			Content: systemPrompt,
		},
		{
			Role:    llm.RoleUser,
			Content: task,
		},
	}

	// 如果设置了 StreamHandler，则使用流式推理（引擎按 opts.StreamHandler != nil 分流，
	// 与 design / deepthinking 同一条链路）；未设置时 CallOptions 不携带 StreamHandler，
	// 行为与非流式调用完全一致。
	opts := &llm.CallOptions{}
	if t.StreamHandler != nil {
		opts.StreamHandler = t.StreamHandler
	}

	resp, err := t.LLM.GenerateContent(ctx, messages, nil, opts)
	if err != nil {
		return nil, fmt.Errorf("micro_agent LLM call failed: %w", err)
	}

	choice, err := resp.FirstChoice()
	if err != nil {
		return nil, fmt.Errorf("micro_agent: %w", err)
	}
	return choice.ContentWithNotice(), nil
}
