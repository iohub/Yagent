// Package tui provides tool call and tool result rendering for the Bubble Tea TUI.
package tui

import "time"

// ToolStatus represents the lifecycle state of a tool call.
type ToolStatus int

const (
	ToolStatusPending  ToolStatus = iota // waiting to start
	ToolStatusRunning                    // currently executing
	ToolStatusSuccess                    // completed successfully
	ToolStatusError                      // completed with error
	ToolStatusCanceled                   // user-canceled
)

// ToolCallInfo holds parsed information about a tool call.
type ToolCallInfo struct {
	ID        string
	Name      string
	Arguments string // raw JSON arguments string
	Summary   string // extracted human-readable summary (file path, command, etc.)
}

// ToolResultInfo holds parsed information about a tool result.
type ToolResultInfo struct {
	ToolCallID string
	Name       string
	Content    string // raw result text
	IsError    bool
}

// ToolEntry tracks the complete lifecycle of a single tool call for rendering.
type ToolEntry struct {
	Call      ToolCallInfo
	Result    *ToolResultInfo
	Status    ToolStatus
	Timestamp time.Time
}

// NewToolEntry creates a new ToolEntry in Running state.
func NewToolEntry(call ToolCallInfo) *ToolEntry {
	return &ToolEntry{
		Call:      call,
		Status:    ToolStatusRunning,
		Timestamp: time.Now(),
	}
}

// SetResult updates the entry with a result and sets the appropriate status.
func (e *ToolEntry) SetResult(result ToolResultInfo) {
	e.Result = &result
	if result.IsError {
		e.Status = ToolStatusError
	} else {
		e.Status = ToolStatusSuccess
	}
}

// SetCanceled marks the tool as canceled.
func (e *ToolEntry) SetCanceled() {
	e.Status = ToolStatusCanceled
}

// TimelineKind represents the purpose category of a timeline entry.
type TimelineKind int

const (
	TimelineKindTool         TimelineKind = iota // tool call
	TimelineKindLLMCall                          // LLM call
	TimelineKindThinking                         // agent thinking
	TimelineKindContextEvent                     // context event (compression, commit load, etc.)
)

// TimelineEntry represents a single execution entry in the timeline panel.
type TimelineEntry struct {
	ID         string           // tool call ID or synthetic ID
	Kind       TimelineKind     // entry kind
	Timestamp  time.Time        // event timestamp
	Status     ToolStatus       // tool status
	Name       string           // name, e.g. "read_file", "llm_call"
	Detail     string           // detail message (file path, command summary, etc.)
	Duration   time.Duration    // execution duration (set on completion)
	IsError    bool             // whether errored
	SubEntries []*TimelineEntry // sub-entries for consecutive same-type tool calls
	// Agent is the Agent that produced this entry (event From). Empty = entry from legacy path that does not report identity.
	Agent string
	// DelegationID is the tool_call_id of the delegation round this entry belongs to (delegate_* own ID).
	// Director's own calls and the delegation entry itself are empty; every sub-agent entry is non-empty,
	// so "what happened in this round" can only be grouped by this — sub-agent body does not enter Director's memory.
	DelegationID string
	// ProgressBytes is the cumulative byte count of "model generating long tool arguments"
	// (status_update + phase=tool_args). Non-zero only on running LLMCall entries;
	// rendering appends "generating args 128KB · 12.3s" — duration also taken at render time, not stored.
	ProgressBytes int
	// ProgressPhase is the progress phase received by this running entry
	// (llm.ToolArgsProgressPhase / llm.DelegateQueueProgressPhase /
	// llm.DelegateRunningProgressPhase). Rendering uses formatTimelineProgress to pick copy:
	// delegation queue shows "waiting for delegation slot <duration>", delegation running shows "delegation running agent=… elapsed …";
	// duration always taken at render time (100ms tick free refresh), not stored — delegation execution side uses
	// ProgressSince as start point (moment slot acquired), heartbeat's running_ms corrects it to real value.
	ProgressPhase string
	// ProgressAgent is the target Agent name in delegation progress (delegate_running / delegate_started):
	// timeline tool row's Agent is always director; to show "delegation running agent=devops"
	// can only rely on this payload field.
	ProgressAgent string
	// ProgressSince is the start time of "delegation running" (moment slot acquired). Zero = no start point,
	// then rendering does not show "elapsed …" (instead of computing a fake 50,000-minute duration from zero time).
	ProgressSince time.Time
}

// IsMergeableTool determines whether the tool can be merged into the previous same-type entry.
// Currently only merges read_file, list_dir, search_by_regex — three categories of file operation tools.
func IsMergeableTool(name string) bool {
	switch name {
	case "read_file", "list_dir", "search_by_regex", "semantic_search":
		return true
	}
	return false
}

// MergedCount returns the total entry count of the merge group (self + all sub-entries).
// If no sub-entries, returns 1.
func (e *TimelineEntry) MergedCount() int {
	return 1 + len(e.SubEntries)
}

// EffectiveStatus returns the effective status of the merge group.
// If no sub-entries, returns own status.
// If there are sub-entries: any sub-entry Running means overall Running;
// any Error means overall Error; all Success means overall Success.
func (e *TimelineEntry) EffectiveStatus() ToolStatus {
	if len(e.SubEntries) == 0 {
		return e.Status
	}
	hasRunning := false
	hasError := false
	allDone := true
	for i := range e.SubEntries {
		sub := e.SubEntries[i]
		if sub.Status == ToolStatusRunning {
			hasRunning = true
		}
		if sub.IsError || sub.Status == ToolStatusError {
			hasError = true
		}
		if sub.Status != ToolStatusSuccess && sub.Status != ToolStatusError {
			allDone = false
		}
	}
	if hasError {
		return ToolStatusError
	}
	if hasRunning {
		return ToolStatusRunning
	}
	if allDone {
		return ToolStatusSuccess
	}
	return e.Status
}

// ThinklinkEntry represents an entry in the thinklink full-screen view
// (user raw input / each Agent's Thought & Plan blocks).
type ThinklinkEntry struct {
	ID        string    // unique entry ID (generated by backend thinklink.Store)
	Kind      string    // "user_input" or "thought_plan"
	Agent     string    // Agent that produced this entry ("Director" / "Coding-Agent" / "Browser-Agent"…); empty for legacy rollout restore
	Content   string    // user raw input or Thought & Plan block raw text
	Timestamp time.Time // record timestamp
	Step      int       // step count of that Agent when recorded (0 if none)
	// RolloutOrdinal is the index of this entry in its source rollout file (0-based) —
	// fork (fullscreen press b) uses it to locate the cut line, memory.ReadRolloutMemoryToThinklink stops at same line.
	// Only /resume entries converted from RolloutInfo.ThinklinkEntries carry valid values (= this entry's index);
	// real-time events and entries rebuilt from message blocks are all -1.
	RolloutOrdinal int
	// MemCut is the "cut by memory snapshot" fork cut point: first MemCut messages of source memory snapshot are the context before that node
	// (>0 only valid; 0 = no memory cut point, e.g. real-time events and /resume rollout entries).
	// Only entries rebuilt from message blocks by applyRestoredMemory carry values (:hist loaded sessions have no rollout file,
	// can only cut at message boundaries):
	//   - user_input: that human message index + 1 (including this user input itself);
	//   - thought_plan: that assistant message index (excluding this assistant message, consistent with actual persisted sequence
	//     thinklink_entry precedes assistant response_item of same step).
	MemCut int
}
