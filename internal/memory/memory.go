package memory

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"yagent/internal/llm"
)

// MessageType defines the message type.
type MessageType string

const (
	MessageTypeSystem    MessageType = "system"
	MessageTypeHuman     MessageType = "human"
	MessageTypeAssistant MessageType = "assistant"
	MessageTypeTool      MessageType = "tool"
)

// ToolCallData represents a tool call.
type ToolCallData struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"` // "type" is usually "function"
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction represents the function info of a tool call.
type ToolCallFunction struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ChatMessage is one chat message, carrying the full conversation context.
type ChatMessage struct {
	Type       MessageType            `json:"type"`
	Content    string                 `json:"content"`
	ToolCalls  []ToolCallData         `json:"tool_calls,omitempty"`
	ToolCallID *string                `json:"tool_call_id,omitempty"` // used by tool messages
	Timestamp  time.Time              `json:"timestamp"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	IsAnchored bool                   `json:"is_anchored,omitempty"` // anchor flag: true means this message is never compacted

	// Sub-agent grouping metadata
	GroupID    string `json:"group_id,omitempty"`     // identifies one sub-agent call; messages of the same call share this ID
	ParentID   string `json:"parent_id,omitempty"`    // the Director tool_call_id that triggered this message
	IsSubAgent bool   `json:"is_sub_agent,omitempty"` // fast filter flag; true means this message belongs inside a sub-agent
}

// SubAgentMemory holds a child Agent's result and internal conversation history for Director memory injection.
// Memory reuses this package's ChatMessage directly (fields are a superset of the former director-package
// ChatMessage with identical zero-value semantics), replacing the duplicate definition in
// internal/agents/director/types.go (type sank and de-duplicated; dependency direction is memory <- agents/director <- app).
type SubAgentMemory struct {
	Text   string        // summary of the text result returned by the child Agent
	Memory []ChatMessage // the child Agent's internal conversation history
}

// ConversationMemory manages the full conversation context.
//
// messages is deliberately unexported: with concurrent access enabled multiple goroutines append to the same
// memory (Director injection runs on parallel delegation workers, the planner writes on the main thread). An
// exported field would promise "the lock guards everything", when it only guards the half that goes through
// methods — this type has 31 out-of-package direct reads/writes today (datamanager even appends). The JSON contract is kept verbatim by the Marshal/Unmarshal below.
type ConversationMemory struct {
	mu       sync.RWMutex
	messages []ChatMessage

	// MaxSize is the message-count cap. Essentially immutable after construction (http only reads it for echoing), so it is
	// outside the lock; the one exception is ReadRolloutMemoryToThinklink: it raises this value on demand before
	// handing the memory out (a forked session keeps appending, see forkMemoryAppendHeadroom in rollout_reader.go) —
	// at that moment there is no second holder and the write happens before the return, so no lock is needed.
	// Changing it requires updating this comment too.
	MaxSize int
}

// conversationMemoryJSON is the wire shape of this memory, byte-identical to the exported-field form
// {"messages":[...],"max_size":n} — the wrapper must not change the protocol.
type conversationMemoryJSON struct {
	Messages []ChatMessage `json:"messages"`
	MaxSize  int           `json:"max_size"`
}

func (cm *ConversationMemory) MarshalJSON() ([]byte, error) {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return json.Marshal(conversationMemoryJSON{Messages: cm.messages, MaxSize: cm.MaxSize})
}

func (cm *ConversationMemory) UnmarshalJSON(data []byte) error {
	var raw conversationMemoryJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.messages = raw.Messages
	if raw.MaxSize > 0 {
		cm.MaxSize = raw.MaxSize
	}
	return nil
}

// NewConversationMemory creates a new conversation memory manager.
func NewConversationMemory(maxSize int) *ConversationMemory {
	if maxSize <= 0 {
		maxSize = 300 // 300 is the default message cap
	}
	return &ConversationMemory{
		messages: make([]ChatMessage, 0),
		MaxSize:  maxSize,
	}
}

// AddSystemMessage appends a system message.
func (cm *ConversationMemory) AddSystemMessage(content string) {
	msg := ChatMessage{
		Type:      MessageTypeSystem,
		Content:   content,
		Timestamp: time.Now(),
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.addMessageLocked(msg)
}

// AddHumanMessage appends a user message.
func (cm *ConversationMemory) AddHumanMessage(content string) {
	msg := ChatMessage{
		Type:      MessageTypeHuman,
		Content:   content,
		Timestamp: time.Now(),
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.addMessageLocked(msg)
}

// AddAssistantMessage appends an assistant message.
func (cm *ConversationMemory) AddAssistantMessage(content string, toolCalls []ToolCallData) {
	msg := ChatMessage{
		Type:      MessageTypeAssistant,
		Content:   content,
		ToolCalls: toolCalls,
		Timestamp: time.Now(),
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.addMessageLocked(msg)
}

// AddToolMessage appends a tool result message.
func (cm *ConversationMemory) AddToolMessage(content string, toolCallID string) {
	msg := ChatMessage{
		Type:       MessageTypeTool,
		Content:    content,
		ToolCallID: &toolCallID,
		Timestamp:  time.Now(),
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.addMessageLocked(msg)
}

// addMessageLocked appends a message and enforces the size cap. Caller must hold the write lock.
func (cm *ConversationMemory) addMessageLocked(msg ChatMessage) {
	cm.messages = append(cm.messages, msg)

	// If the cap is exceeded, drop the oldest non-system messages
	if len(cm.messages) > cm.MaxSize {
		// keep system messages (usually the first one)
		systemMessages := make([]ChatMessage, 0)
		otherMessages := make([]ChatMessage, 0)

		for _, m := range cm.messages {
			if m.Type == MessageTypeSystem {
				systemMessages = append(systemMessages, m)
			} else {
				otherMessages = append(otherMessages, m)
			}
		}

		// keep the newest (maxSize - number of system messages) non-system messages
		maxOthers := cm.MaxSize - len(systemMessages)
		if maxOthers > 0 && len(otherMessages) > maxOthers {
			otherMessages = otherMessages[len(otherMessages)-maxOthers:]
		}

		// reassemble: system messages + newest other messages
		cm.messages = append(systemMessages, otherMessages...)

		// repair tool_call/tool_response pairing (so truncation does not break atomicity)
		cm.repairToolCallPairsAfterTruncationLocked()
	}
}

// Snapshot returns a copy of the message list.
//
// The caller gets a snapshot of this instant and will not see later appends — the only safe way to read
// "once at a step boundary". Never write into the returned slice after holding on to it: when capacity
// allows, append writes in place and both paths would stomp on each other's elements.
func (cm *ConversationMemory) Snapshot() []ChatMessage {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	out := make([]ChatMessage, len(cm.messages))
	copy(out, cm.messages)
	return out
}

// GetMessages is the old name of Snapshot (15 call sites).
// Its comment always claimed "thread-safe copy" while it actually returned the internal slice — now it does what it says.
func (cm *ConversationMemory) GetMessages() []ChatMessage {
	return cm.Snapshot()
}

// Replace swaps the whole message list. Used for one-shot loading such as rebuilding memory from disk/rollout;
// the caller must not retain the passed slice afterwards.
func (cm *ConversationMemory) Replace(msgs []ChatMessage) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.messages = msgs
}

// Append appends in bulk (used when restoring a task's memory from JSONL). Same overflow/pair-repair logic as Add*.
func (cm *ConversationMemory) Append(msgs ...ChatMessage) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	for _, m := range msgs {
		cm.addMessageLocked(m)
	}
}

// Clear removes all messages.
func (cm *ConversationMemory) Clear() error {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.messages = cm.messages[:0]
	return nil
}

// LastMessage returns a copy of the last message.
//
// The old GetLastMessage returned a *ChatMessage pointing into the slice — a leaky wrapper: whoever held the
// pointer read, and could write, the memory somebody else is appending to, bypassing the lock.
func (cm *ConversationMemory) LastMessage() (ChatMessage, bool) {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	if len(cm.messages) == 0 {
		return ChatMessage{}, false
	}
	return cm.messages[len(cm.messages)-1], true
}

// GetMessagesByType returns messages of one type.
func (cm *ConversationMemory) GetMessagesByType(msgType MessageType) []ChatMessage {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	var filtered []ChatMessage
	for _, msg := range cm.messages {
		if msg.Type == msgType {
			filtered = append(filtered, msg)
		}
	}
	return filtered
}

// Size returns the message count.
func (cm *ConversationMemory) Size() int {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return len(cm.messages)
}

// ToMessages converts conversation memory to LLM message format, skipping sub-agent internal messages.
func (cm *ConversationMemory) ToMessages() []llm.Message {
	var messages []llm.Message
	for _, m := range cm.Snapshot() {
		// skip sub-agent internal messages
		if m.IsSubAgent {
			continue
		}
		messages = append(messages, ConvertMemoryMessageToLLMSMessage(m))
	}
	return messages
}

// ConvertMemoryMessageToLLMSMessage converts a ChatMessage in memory to an LLM Message.
func ConvertMemoryMessageToLLMSMessage(msg ChatMessage) llm.Message {
	role := llm.RoleUser
	switch msg.Type {
	case MessageTypeSystem:
		role = llm.RoleSystem
	case MessageTypeHuman:
		role = llm.RoleUser
	case MessageTypeAssistant:
		role = llm.RoleAssistant
	case MessageTypeTool:
		role = llm.RoleTool
	}

	result := llm.Message{
		Role: role,
	}

	if msg.Content != "" && msg.Type != MessageTypeTool {
		result.Content = msg.Content
	}

	if len(msg.ToolCalls) > 0 {
		for _, tc := range msg.ToolCalls {
			result.ToolCalls = append(result.ToolCalls, llm.ToolCall{
				ID:   tc.ID,
				Type: tc.Type,
				Function: llm.FunctionCall{
					Name:      tc.Function.Name,
					Arguments: string(tc.Function.Arguments),
				},
			})
		}
	}

	if msg.Type == MessageTypeTool && msg.ToolCallID != nil {
		result.ToolCallID = *msg.ToolCallID
		result.Content = msg.Content
	}

	result.IsAnchored = msg.IsAnchored
	return result
}

// repairToolCallPairsAfterTruncationLocked repairs tool_call/tool_response pairing after truncation,
// ensuring no orphan messages remain. Caller must hold the write lock.
func (cm *ConversationMemory) repairToolCallPairsAfterTruncationLocked() {
	// build tool_call_id -> whether a matching assistant exists
	toolCallIDsWithAssistant := make(map[string]bool)
	// build tool_call_id -> whether a matching tool response exists
	toolCallIDsWithToolResponse := make(map[string]bool)

	// first pass: collect tool_calls from all assistant messages
	for _, m := range cm.messages {
		if m.Type == MessageTypeAssistant && len(m.ToolCalls) > 0 {
			for _, tc := range m.ToolCalls {
				toolCallIDsWithAssistant[tc.ID] = true
			}
		}
	}

	// second pass: collect tool_call_ids from all tool messages
	for _, m := range cm.messages {
		if m.Type == MessageTypeTool && m.ToolCallID != nil {
			toolCallIDsWithToolResponse[*m.ToolCallID] = true
		}
	}

	// find indices to delete (iterate from the back to avoid index shifts)
	removeIndices := make(map[int]bool)
	for i, m := range cm.messages {
		if m.Type == MessageTypeAssistant && len(m.ToolCalls) > 0 {
			for _, tc := range m.ToolCalls {
				if !toolCallIDsWithToolResponse[tc.ID] {
					// this assistant has tool_calls but no matching tool response
					// downgrade the message: drop ToolCalls
					cm.messages[i].ToolCalls = nil
					if cm.messages[i].Content == "" {
						cm.messages[i].Content = "[系统提示：工具调用结果因内存限制被截断]"
					}
					slog.Warn("Memory truncation: removed orphaned tool_calls from assistant message", "tool_call_id", tc.ID)
				}
			}
		}
		if m.Type == MessageTypeTool && m.ToolCallID != nil {
			if !toolCallIDsWithAssistant[*m.ToolCallID] {
				// orphaned tool response, must be deleted
				removeIndices[i] = true
				slog.Warn("Memory truncation: removing orphaned tool response", "tool_call_id", *m.ToolCallID)
			}
		}
	}

	// delete orphaned messages from the back
	if len(removeIndices) > 0 {
		filtered := make([]ChatMessage, 0, len(cm.messages)-len(removeIndices))
		for i, m := range cm.messages {
			if !removeIndices[i] {
				filtered = append(filtered, m)
			}
		}
		cm.messages = filtered
	}
}

// === Added below ===

// Memory is the base interface for all memory implementations.
type Memory interface {
	AddMessage(msg ChatMessage) error
	GetMessages() []ChatMessage
	GetContext() string
	Clear() error
	Size() int
}

// Ensure ConversationMemory satisfies Memory interface at compile time.
var _ Memory = (*ConversationMemory)(nil)

// GetContext returns a formatted context string.
func (cm *ConversationMemory) GetContext() string {
	var sb strings.Builder
	for _, msg := range cm.Snapshot() {
		sb.WriteString(fmt.Sprintf("[%s] %s\n", string(msg.Type), msg.Content))
	}
	return strings.TrimSpace(sb.String())
}

// AddMessage wrapper for ConversationMemory to match Memory interface.
func (cm *ConversationMemory) AddMessage(msg ChatMessage) error {
	switch msg.Type {
	case MessageTypeSystem:
		cm.AddSystemMessage(msg.Content)
	case MessageTypeHuman:
		cm.AddHumanMessage(msg.Content)
	case MessageTypeAssistant:
		cm.AddAssistantMessage(msg.Content, msg.ToolCalls)
	case MessageTypeTool:
		if msg.ToolCallID != nil {
			cm.AddToolMessage(msg.Content, *msg.ToolCallID)
		}
	}
	return nil
}
