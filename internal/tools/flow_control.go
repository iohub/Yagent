package tools

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"yagent/internal/protocol"
	"yagent/internal/toolspec"
	"yagent/internal/util"
)

// maxAgentExitReasonRunes 是 agent_exit 的 reason 在工具层的兜底上限（按 rune 计）。
//
// schema 里 reason 的 maxLength 是 500（给模型的引导），这里是唯一会真正拒绝的那道关：
// 500~2000 之间放行、超过 2000 拒收。存在理由是 reason 曾经承载过整份交付正文 ——
// 那段文本要原样进回执 / 便签 / rollout 各落一遍，是「收尾卡顿」的直接来源。正文本来
// 就有承载它的地方（最后一条 assistant 消息，framework 自动捕获为 deliverable）。
const maxAgentExitReasonRunes = 2000

// FlowControlTool 实现流程控制相关工具
type FlowControlTool struct {
	workingDir     string
	UserConfirmMgr *UserConfirmManager
}

func NewFlowControlTool(workingDir string) *FlowControlTool {
	return &FlowControlTool{
		workingDir: workingDir,
	}
}

// ExecuteAgentExit 实现agent_exit工具
//
// handoff 只做透传与回显，不在这里解析：结构化解读属于 Agent 侧（agents/result.go 的
// FinalizeResult），工具层负责把它写进返回值，于是它也自然出现在 rollout 与 TUI 里。
func (t *FlowControlTool) ExecuteAgentExit(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	// 两种故障分开报，压成一条会把排查方向带偏：真实发生的是"键根本不在"（上游
	// arguments 为空或非法，参数表整个丢了），旧消息 "reason parameter must be a
	// string" 却指向"模型写错了类型"。present 为真但值是 nil（"reason": null）同样
	// 属于"没给理由"，不是类型错误。
	raw, present := params["reason"]
	if !present || raw == nil {
		return nil, util.WrapError(ctx,
			fmt.Errorf(`required parameter "reason" is missing (tool arguments were empty or malformed)`),
			toolspec.ExitToolName)
	}
	reason, ok := raw.(string)
	if !ok {
		return nil, util.WrapError(ctx,
			fmt.Errorf(`parameter "reason" must be a string, got %T`, raw), toolspec.ExitToolName)
	}
	if n := utf8.RuneCountInString(reason); n > maxAgentExitReasonRunes {
		return nil, util.WrapError(ctx, fmt.Errorf(
			"reason is %d runes, over the %d-rune limit: reason is a short closing note (what you did / why you stopped). "+
				"Put the deliverable (report / long text / code) in the final assistant message body — it is captured automatically",
			n, maxAgentExitReasonRunes), toolspec.ExitToolName)
	}
	result := map[string]interface{}{
		"finished": true,
		"reason":   reason,
	}
	if handoff, present := params["handoff"]; present && handoff != nil {
		result["handoff"] = handoff
	}
	// blueprint[] 必须一起回显：Agent 侧的采集点（agents/result.go）读的是**返回值**，
	// 因为那份 JSON 同时进 rollout 与 TUI。少回显这一个键，提交就在离开循环的那一刻
	// 静默消失 —— 不报错、不丢日志，只是永远没有蓝图（与 handoff 当年同一个坑）。
	if bp, present := params["blueprint"]; present && bp != nil {
		result["blueprint"] = bp
	}
	return result, nil
}

// ExecuteAskUserForHelp implements the ask_user_for_help tool
// 支持三种交互模式：confirm（确认）、select（选择）、input（输入）
// 交互模式可通过 interaction_type 参数显式指定，或根据 suggested_options 自动推断
func (t *FlowControlTool) ExecuteAskUserForHelp(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	reason, _ := params["reason"].(string)
	if reason == "" {
		return nil, util.WrapError(ctx, fmt.Errorf("reason parameter is required"), "ask_user_for_help")
	}

	specificQuestion, _ := params["specific_question"].(string)
	if specificQuestion == "" {
		return nil, util.WrapError(ctx, fmt.Errorf("specific_question parameter is required"), "ask_user_for_help")
	}

	// 解析选项 —— 兼容 string 和 []interface{} 两种格式
	var options []string
	if opts, ok := params["suggested_options"].([]interface{}); ok {
		for _, opt := range opts {
			if s, ok := opt.(string); ok {
				options = append(options, s)
			}
		}
	} else if opts, ok := params["suggested_options"].(string); ok && opts != "" {
		// 旧格式：用 / 分隔的字符串
		for _, opt := range strings.Split(opts, "/") {
			opt = strings.TrimSpace(opt)
			if opt != "" {
				options = append(options, opt)
			}
		}
	}

	// 解析交互类型
	interactionType := protocol.InferInteractionType(options)
	if itStr, ok := params["interaction_type"].(string); ok && itStr != "" {
		switch protocol.InteractionType(itStr) {
		case protocol.InteractionConfirm, protocol.InteractionSelect, protocol.InteractionInput:
			interactionType = protocol.InteractionType(itStr)
		}
	}

	// 解析可选参数
	defaultValue, _ := params["default_value"].(string)
	placeholder, _ := params["placeholder"].(string)
	allowCustom := true // 默认允许
	if ac, ok := params["allow_custom"].(bool); ok {
		allowCustom = ac
	}

	// 如果 UserConfirmMgr 可用，进入交互模式
	if t.UserConfirmMgr != nil {
		helpData := &protocol.UserHelpNeededData{
			Question:        specificQuestion,
			Context:         reason,
			InteractionType: interactionType,
			Options:         options,
			DefaultValue:    defaultValue,
			Placeholder:     placeholder,
			AllowCustom:     allowCustom,
		}

		userResponse, err := t.UserConfirmMgr.RequestUserHelp(ctx, helpData)
		if err != nil {
			return nil, util.WrapError(ctx, fmt.Errorf("user help failed: %w", err), "ask_user_for_help")
		}

		result := map[string]interface{}{
			"user_help_requested": true,
			"reason":              reason,
			"specific_question":   specificQuestion,
			"user_response":       userResponse.Response,
		}

		// 如果取消，添加标记
		if userResponse.Cancelled {
			result["cancelled"] = true
		}

		return result, nil
	}

	// 降级模式：返回请求参数（无交互）
	result := map[string]interface{}{
		"user_help_requested": true,
		"reason":              reason,
		"specific_question":   specificQuestion,
	}

	if len(options) > 0 {
		result["suggested_options"] = options
	}

	return result, nil
}
