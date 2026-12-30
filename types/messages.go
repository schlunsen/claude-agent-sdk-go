package types

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// SystemMessageSubtype constants for common system message subtypes
const (
	SystemSubtypeInit        = "init"
	SystemSubtypeWarning     = "warning"
	SystemSubtypeError       = "error"
	SystemSubtypeInfo        = "info"
	SystemSubtypeDebug       = "debug"
	SystemSubtypeSessionEnd  = "session_end"
	SystemSubtypeSessionInfo = "session_info"
)

// ContentBlock is an interface for all content block types.
// Content blocks can be text, thinking, tool use, or tool result blocks.
type ContentBlock interface {
	GetType() string
	isContentBlock()
}

// TextBlock represents a text content block from Claude.
type TextBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// GetType returns the type of the content block.
func (t *TextBlock) GetType() string {
	return t.Type
}

func (t *TextBlock) isContentBlock() {}

// ThinkingBlock represents a thinking content block from Claude.
// This contains Claude's internal reasoning and signature.
type ThinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

// GetType returns the type of the content block.
func (t *ThinkingBlock) GetType() string {
	return t.Type
}

func (t *ThinkingBlock) isContentBlock() {}

// ToolUseBlock represents a tool use request from Claude.
type ToolUseBlock struct {
	Type  string                 `json:"type"`
	ID    string                 `json:"id"`
	Name  string                 `json:"name"`
	Input map[string]interface{} `json:"input"`
}

// GetType returns the type of the content block.
func (t *ToolUseBlock) GetType() string {
	return t.Type
}

func (t *ToolUseBlock) isContentBlock() {}

// ToolResultBlock represents the result of a tool execution.
type ToolResultBlock struct {
	Type      string      `json:"type"`
	ToolUseID string      `json:"tool_use_id"`
	Content   interface{} `json:"content,omitempty"`  // Can be string or []map[string]interface{}
	IsError   *bool       `json:"is_error,omitempty"` // Pointer to distinguish between false and not set
}

// GetType returns the type of the content block.
func (t *ToolResultBlock) GetType() string {
	return t.Type
}

func (t *ToolResultBlock) isContentBlock() {}

// ServerToolName constants for known server-side tool names.
const (
	ServerToolNameAdvisor       = "advisor"
	ServerToolNameWebSearch     = "web_search"
	ServerToolNameWebFetch      = "web_fetch"
	ServerToolNameCodeExecution = "code_execution"
)

// ServerToolUseBlock represents a server-side tool use request.
// These are tools that execute on the server (e.g., web_search, web_fetch, advisor).
type ServerToolUseBlock struct {
	Type  string                 `json:"type"` // "server_tool_use"
	ID    string                 `json:"id"`
	Name  string                 `json:"name"` // e.g., "web_search", "web_fetch", "advisor"
	Input map[string]interface{} `json:"input"`
}

// GetType returns the type of the content block.
func (t *ServerToolUseBlock) GetType() string {
	return t.Type
}

func (t *ServerToolUseBlock) isContentBlock() {}

// ServerToolResultBlock represents the result of a server-side tool execution.
type ServerToolResultBlock struct {
	Type      string      `json:"type"` // "server_tool_result"
	ToolUseID string      `json:"tool_use_id"`
	Content   interface{} `json:"content,omitempty"` // Can be string or structured content
}

// GetType returns the type of the content block.
func (t *ServerToolResultBlock) GetType() string {
	return t.Type
}

func (t *ServerToolResultBlock) isContentBlock() {}

// DeferredToolUse represents a tool use that has been deferred by a PreToolUse hook.
// When a PreToolUse hook returns "defer", the tool invocation is paused and a
// DeferredToolUse is emitted so the caller can decide how to proceed.
type DeferredToolUse struct {
	ID    string                 `json:"id"`
	Name  string                 `json:"name"`
	Input map[string]interface{} `json:"input"`
}

// UnmarshalContentBlock unmarshals a JSON content block into the appropriate type.
func UnmarshalContentBlock(data []byte) (ContentBlock, error) {
	var typeCheck struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &typeCheck); err != nil {
		return nil, NewJSONDecodeErrorWithCause("failed to determine content block type", string(data), err)
	}

	switch typeCheck.Type {
	case "text":
		var block TextBlock
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal text block", string(data), err)
		}
		return &block, nil
	case "thinking":
		var block ThinkingBlock
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal thinking block", string(data), err)
		}
		return &block, nil
	case "tool_use":
		var block ToolUseBlock
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal tool_use block", string(data), err)
		}
		return &block, nil
	case "tool_result":
		var block ToolResultBlock
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal tool_result block", string(data), err)
		}
		return &block, nil
	case "server_tool_use":
		var block ServerToolUseBlock
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal server_tool_use block", string(data), err)
		}
		return &block, nil
	case "server_tool_result":
		var block ServerToolResultBlock
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal server_tool_result block", string(data), err)
		}
		return &block, nil
	case "":
		// No type at all is malformed input, not a block type from a newer CLI.
		return nil, NewMessageParseErrorWithType("content block missing type field", "")
	default:
		// Forward compatibility: an unrecognised block is preserved rather than
		// failing the whole message. New CLI versions introduce block types the
		// SDK has not seen yet — model fallback added "fallback", which used to
		// abort every assistant message that carried one, discarding the text
		// alongside it.
		return &UnknownBlock{Type: typeCheck.Type, Raw: append(json.RawMessage(nil), data...)}, nil
	}
}

// UnknownBlock is a content block whose type this SDK version does not know.
// The raw JSON is kept so callers can inspect or forward it, and so a new block
// type from a newer CLI degrades to "ignored" rather than "message dropped".
type UnknownBlock struct {
	Type string          `json:"type"`
	Raw  json.RawMessage `json:"-"`
}

// GetType returns the type of the content block.
func (u *UnknownBlock) GetType() string {
	return u.Type
}

// MarshalJSON returns the block exactly as it arrived.
func (u *UnknownBlock) MarshalJSON() ([]byte, error) {
	if len(u.Raw) == 0 {
		return json.Marshal(struct {
			Type string `json:"type"`
		}{Type: u.Type})
	}
	return u.Raw, nil
}

func (u *UnknownBlock) isContentBlock() {}

// Message is an interface for all message types from Claude.
type Message interface {
	GetMessageType() string
	ShouldDisplayToUser() bool
	isMessage()
}

// decodeLenient decodes data into v, skipping any field whose value has an
// unexpected JSON type instead of failing. encoding/json fills in every other
// field before it reports such a mismatch, so one field a newer CLI changed
// does not cost the caller the whole message. Invalid JSON is still an error.
func decodeLenient(data []byte, v interface{}) error {
	err := json.Unmarshal(data, v)
	var mismatch *json.UnmarshalTypeError
	if errors.As(err, &mismatch) {
		clearMismatched(reflect.ValueOf(v), data)
		return nil
	}
	return err
}

// clearMismatched sets back to nil the pointer fields of v whose value in data
// has the wrong type. encoding/json allocates a pointer before it notices the
// mismatch, which would leave a zero value that looks like one the CLI sent.
func clearMismatched(v reflect.Value, data []byte) {
	for v.Kind() == reflect.Pointer && !v.IsNil() {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil {
		return
	}
	for i := 0; i < v.NumField(); i++ {
		field, info := v.Field(i), v.Type().Field(i)
		key, _, _ := strings.Cut(info.Tag.Get("json"), ",")
		if info.Anonymous && key == "" {
			clearMismatched(field, data)
			continue
		}
		raw, ok := object[key]
		if !ok || !field.CanSet() {
			continue
		}
		if field.Kind() == reflect.Pointer && !field.IsNil() {
			var mismatch *json.UnmarshalTypeError
			probe := reflect.New(field.Type().Elem())
			if errors.As(json.Unmarshal(raw, probe.Interface()), &mismatch) &&
				(probe.Elem().Kind() != reflect.Struct || raw[0] != '{') {
				field.SetZero()
				continue
			}
		}
		clearMismatched(field, raw)
	}
}

// isJSONValue reports whether raw holds a value other than null.
func isJSONValue(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// UserMessage represents a message from the user.
type UserMessage struct {
	Type            string      `json:"type"`
	Content         interface{} `json:"content"` // Can be string or []ContentBlock
	ParentToolUseID *string     `json:"parent_tool_use_id,omitempty"`
	UUID            *string     `json:"uuid,omitempty"`
	// ToolUseResult holds the structured form of tool_use_result. The CLI also
	// sends this field as a bare string (a Bash failure, a <tool_use_error>);
	// that arrives in ToolUseResultText instead. At most one is ever set.
	ToolUseResult     map[string]interface{} `json:"tool_use_result,omitempty"`
	ToolUseResultText *string                `json:"-"`
}

// GetMessageType returns the type of the message.
func (m *UserMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns true for user messages (always display).
func (m *UserMessage) ShouldDisplayToUser() bool {
	return true
}

func (m *UserMessage) isMessage() {}

// UnmarshalJSON implements custom unmarshaling for UserMessage to handle content union type.
func (m *UserMessage) UnmarshalJSON(data []byte) error {
	type Alias UserMessage
	aux := &struct {
		Content       json.RawMessage            `json:"content"`
		Message       map[string]json.RawMessage `json:"message"` // Handle nested message format from CLI
		ToolUseResult json.RawMessage            `json:"tool_use_result"`
		*Alias
	}{
		Alias: (*Alias)(m),
	}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	// tool_use_result is a string as often as it is an object, so it is decoded
	// here rather than by the Alias, which would fail the whole message.
	if len(aux.ToolUseResult) > 0 && string(aux.ToolUseResult) != "null" {
		var asMap map[string]interface{}
		if err := json.Unmarshal(aux.ToolUseResult, &asMap); err == nil {
			m.ToolUseResult = asMap
		} else {
			var asText string
			if err := json.Unmarshal(aux.ToolUseResult, &asText); err == nil {
				m.ToolUseResultText = &asText
			}
			// Any other shape (array, number) is ignored rather than fatal.
		}
	}

	var contentRaw json.RawMessage

	// Check if content is in nested message.content (Claude CLI format)
	if aux.Message != nil {
		if content, ok := aux.Message["content"]; ok {
			contentRaw = content
		}
		// Also extract parent_tool_use_id from nested message if present
		if parentToolUseID, ok := aux.Message["parent_tool_use_id"]; ok {
			var id string
			if err := json.Unmarshal(parentToolUseID, &id); err == nil {
				m.ParentToolUseID = &id
			}
		}
	}

	// Fall back to top-level content if nested not found
	if contentRaw == nil && aux.Content != nil {
		contentRaw = aux.Content
	}

	// If we still don't have content, that's an error
	if contentRaw == nil {
		return fmt.Errorf("missing content field")
	}

	// Try to unmarshal as string first
	var contentStr string
	if err := json.Unmarshal(contentRaw, &contentStr); err == nil {
		m.Content = contentStr
		return nil
	}

	// Try to unmarshal as array of content blocks
	var contentArr []json.RawMessage
	if err := json.Unmarshal(contentRaw, &contentArr); err == nil {
		blocks := make([]ContentBlock, len(contentArr))
		for i, rawBlock := range contentArr {
			block, err := UnmarshalContentBlock(rawBlock)
			if err != nil {
				return err
			}
			blocks[i] = block
		}
		m.Content = blocks
		return nil
	}

	return fmt.Errorf("content must be string or array of content blocks")
}

// AssistantMessageError represents an error within an assistant message.
type AssistantMessageError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// UnmarshalJSON accepts both the documented {"type","message"} object and the
// bare string the CLI sends on synthetic assistant messages. Without this, a
// string here failed the entire assistant message.
func (e *AssistantMessageError) UnmarshalJSON(data []byte) error {
	var asText string
	if err := json.Unmarshal(data, &asText); err == nil {
		e.Type = SystemSubtypeError
		e.Message = asText
		return nil
	}

	type Alias AssistantMessageError
	aux := (*Alias)(e)
	return json.Unmarshal(data, aux)
}

// AssistantMessage represents a message from Claude assistant.
type AssistantMessage struct {
	Type            string                 `json:"type"`
	Content         []ContentBlock         `json:"content"`
	Model           string                 `json:"model"`
	ParentToolUseID *string                `json:"parent_tool_use_id,omitempty"`
	Error           *AssistantMessageError `json:"error,omitempty"`
	Usage           map[string]interface{} `json:"usage,omitempty"`
	MessageID       *string                `json:"message_id,omitempty"`
	StopReason      *string                `json:"stop_reason,omitempty"`
	SessionID       *string                `json:"session_id,omitempty"`
	UUID            *string                `json:"uuid,omitempty"`
}

// GetMessageType returns the type of the message.
func (m *AssistantMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns true for assistant messages (always display).
func (m *AssistantMessage) ShouldDisplayToUser() bool {
	return true
}

func (m *AssistantMessage) isMessage() {}

// UnmarshalJSON implements custom unmarshaling for AssistantMessage. The CLI
// nests the API message under "message": content, model, usage, id and
// stop_reason come from there, falling back to the flat form that MarshalJSON
// writes.
func (m *AssistantMessage) UnmarshalJSON(data []byte) error {
	type Alias AssistantMessage
	aux := &struct {
		Content json.RawMessage `json:"content"`
		Message json.RawMessage `json:"message"`
		*Alias
	}{
		Alias: (*Alias)(m),
	}

	if err := decodeLenient(data, aux); err != nil {
		return err
	}

	var contentBlocks []json.RawMessage
	if isJSONValue(aux.Message) {
		// Unlike a field inside it, a message that is not an object is fatal.
		var object map[string]json.RawMessage
		if err := json.Unmarshal(aux.Message, &object); err != nil {
			return err
		}
		var nested struct {
			Content    json.RawMessage        `json:"content"`
			Model      *string                `json:"model"`
			ID         *string                `json:"id"`
			StopReason *string                `json:"stop_reason"`
			Usage      map[string]interface{} `json:"usage"`
		}
		if err := decodeLenient(aux.Message, &nested); err != nil {
			return err
		}
		// Content of the wrong type is fatal too: it is the message.
		if isJSONValue(nested.Content) {
			if err := json.Unmarshal(nested.Content, &contentBlocks); err != nil {
				return err
			}
		}
		if nested.Model != nil {
			m.Model = *nested.Model
		}
		if nested.ID != nil {
			m.MessageID = nested.ID
		}
		if nested.StopReason != nil {
			m.StopReason = nested.StopReason
		}
		if nested.Usage != nil {
			m.Usage = nested.Usage
		}
	}

	// Fall back to top-level content if nested not found
	if contentBlocks == nil && isJSONValue(aux.Content) {
		if err := json.Unmarshal(aux.Content, &contentBlocks); err != nil {
			return err
		}
	}

	// Unmarshal content blocks
	m.Content = make([]ContentBlock, len(contentBlocks))
	for i, rawBlock := range contentBlocks {
		block, err := UnmarshalContentBlock(rawBlock)
		if err != nil {
			return err
		}
		m.Content[i] = block
	}

	return nil
}

// MarshalJSON implements custom marshaling for AssistantMessage to handle content blocks.
func (m *AssistantMessage) MarshalJSON() ([]byte, error) {
	type Alias AssistantMessage
	return json.Marshal(&struct {
		*Alias
	}{
		Alias: (*Alias)(m),
	})
}

// SystemMessage represents a system message with metadata.
type SystemMessage struct {
	Type      string                 `json:"type"`
	Subtype   string                 `json:"subtype,omitempty"`
	Data      map[string]interface{} `json:"data,omitempty"`
	Response  map[string]interface{} `json:"response,omitempty"`   // For control_response messages
	Request   map[string]interface{} `json:"request,omitempty"`    // For control_request messages
	RequestID string                 `json:"request_id,omitempty"` // For control_request/control_response messages (top-level field)
}

// UnmarshalJSON keeps the fields a system message carries outside the known
// ones. The CLI puts a subtype's payload at the top level rather than inside
// "data" — an api_retry reports attempt, max_retries, error_status and error
// that way — and those were silently dropped, so a consumer could see that a
// retry happened but not why. Unknown keys are merged into Data, without
// overwriting anything an explicit "data" object provides.
func (m *SystemMessage) UnmarshalJSON(data []byte) error {
	type Alias SystemMessage
	aux := (*Alias)(m)
	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	known := map[string]bool{"type": true, "subtype": true, "data": true, "response": true, "request": true, "request_id": true}
	for key, value := range raw {
		if known[key] {
			continue
		}
		var decoded interface{}
		if err := json.Unmarshal(value, &decoded); err != nil {
			continue // a field this SDK cannot decode is skipped, never fatal
		}
		if m.Data == nil {
			m.Data = map[string]interface{}{}
		}
		if _, exists := m.Data[key]; !exists {
			m.Data[key] = decoded
		}
	}
	return nil
}

// GetMessageType returns the type of the message.
func (m *SystemMessage) GetMessageType() string {
	return m.Type
}

func (m *SystemMessage) isMessage() {}

// IsInit returns true if this is a system init message.
func (m *SystemMessage) IsInit() bool {
	return m.Subtype == SystemSubtypeInit
}

// IsWarning returns true if this is a system warning message.
func (m *SystemMessage) IsWarning() bool {
	return m.Subtype == SystemSubtypeWarning
}

// IsError returns true if this is a system error message.
func (m *SystemMessage) IsError() bool {
	return m.Subtype == SystemSubtypeError
}

// IsInfo returns true if this is a system info message.
func (m *SystemMessage) IsInfo() bool {
	return m.Subtype == SystemSubtypeInfo
}

// IsDebug returns true if this is a system debug message.
func (m *SystemMessage) IsDebug() bool {
	return m.Subtype == SystemSubtypeDebug
}

// ShouldDisplayToUser returns true if this system message should be shown to the user.
// By default, init and debug messages are not shown to users.
func (m *SystemMessage) ShouldDisplayToUser() bool {
	return m.Subtype != SystemSubtypeInit && m.Subtype != SystemSubtypeDebug
}

// TaskNotificationStatus constants for task notification statuses.
const (
	TaskNotificationStatusCompleted = "completed"
	TaskNotificationStatusFailed    = "failed"
	TaskNotificationStatusStopped   = "stopped"
)

// TaskUpdatedStatus constants for statuses reported inside a task_updated patch.
// "pending"/"running"/"paused" are non-terminal; "completed"/"failed"/"killed"
// are terminal. Note task_updated reports the raw "killed"; the CLI maps that
// to "stopped" only when it emits a task_notification.
const (
	TaskUpdatedStatusPending   = "pending"
	TaskUpdatedStatusRunning   = "running"
	TaskUpdatedStatusPaused    = "paused"
	TaskUpdatedStatusCompleted = "completed"
	TaskUpdatedStatusFailed    = "failed"
	TaskUpdatedStatusKilled    = "killed"
)

// IsTerminalTaskStatus reports whether a task status means the task has
// finished and should be cleared from any "active task" tracking. It spans
// both lifecycle vocabularies: TaskNotificationMessage reports "stopped" (the
// CLI's mapped form of a killed task) while TaskUpdatedMessage reports the raw
// "killed". Consumers should treat the status of a TaskNotificationMessage and
// a TaskUpdatedMessage the same way.
func IsTerminalTaskStatus(status string) bool {
	switch status {
	case TaskNotificationStatusCompleted, TaskNotificationStatusFailed,
		TaskNotificationStatusStopped, TaskUpdatedStatusKilled:
		return true
	default:
		return false
	}
}

// TaskUsage represents usage statistics for a task.
type TaskUsage struct {
	TotalTokens int `json:"total_tokens"`
	ToolUses    int `json:"tool_uses"`
	DurationMs  int `json:"duration_ms"`
}

// TaskBudget represents the API-side task budget in tokens.
type TaskBudget struct {
	MaxTokens int `json:"max_tokens"`
	// Deprecated: task budgets are in tokens only, so this is ignored. Use
	// ClaudeAgentOptions.MaxBudgetUSD for a cost limit.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty"`
}

// TaskStartedMessage is emitted when a task starts execution.
type TaskStartedMessage struct {
	Type        string  `json:"type"` // "system"
	Subtype     string  `json:"subtype,omitempty"`
	TaskID      string  `json:"task_id"`
	TaskType    string  `json:"task_type,omitempty"` // e.g. "local_agent", "local_workflow", "local_bash"
	Description string  `json:"description,omitempty"`
	ToolUseID   *string `json:"tool_use_id,omitempty"` // The tool call that started the task
	SessionID   string  `json:"session_id,omitempty"`
	UUID        string  `json:"uuid,omitempty"`
}

// GetMessageType returns the type of the message.
func (m *TaskStartedMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns false for task started messages (internal).
func (m *TaskStartedMessage) ShouldDisplayToUser() bool {
	return false
}

func (m *TaskStartedMessage) isMessage() {}

// TaskProgressMessage is emitted while a task is in progress.
type TaskProgressMessage struct {
	Type         string     `json:"type"` // "system"
	Subtype      string     `json:"subtype,omitempty"`
	TaskID       string     `json:"task_id"`
	Description  string     `json:"description,omitempty"`
	Usage        *TaskUsage `json:"usage,omitempty"`
	ToolUseID    *string    `json:"tool_use_id,omitempty"` // The tool call that started the task
	LastToolName *string    `json:"last_tool_name,omitempty"`
	SessionID    string     `json:"session_id,omitempty"`
	UUID         string     `json:"uuid,omitempty"`
	// Data is the full message as the CLI sent it.
	Data map[string]interface{} `json:"data,omitempty"`
}

// UnmarshalJSON sets Data to the full message unless it carries a "data" object
// of its own.
func (m *TaskProgressMessage) UnmarshalJSON(data []byte) error {
	type Alias TaskProgressMessage
	if err := decodeLenient(data, (*Alias)(m)); err != nil {
		return err
	}
	if m.Data == nil {
		return json.Unmarshal(data, &m.Data)
	}
	return nil
}

// GetMessageType returns the type of the message.
func (m *TaskProgressMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns false for task progress messages (internal).
func (m *TaskProgressMessage) ShouldDisplayToUser() bool {
	return false
}

func (m *TaskProgressMessage) isMessage() {}

// TaskNotificationMessage is emitted when a task completes, fails, or is stopped.
type TaskNotificationMessage struct {
	Type       string     `json:"type"` // "system"
	Subtype    string     `json:"subtype,omitempty"`
	TaskID     string     `json:"task_id"`
	Status     string     `json:"status"`                // "completed", "failed", "stopped"
	OutputFile string     `json:"output_file,omitempty"` // File holding the task's full output
	Summary    string     `json:"summary,omitempty"`
	ToolUseID  *string    `json:"tool_use_id,omitempty"` // The tool call that started the task
	SessionID  string     `json:"session_id,omitempty"`
	UUID       string     `json:"uuid,omitempty"`
	Usage      *TaskUsage `json:"usage,omitempty"`
	Error      *string    `json:"error,omitempty"`
	// Data is the full message as the CLI sent it.
	Data map[string]interface{} `json:"data,omitempty"`
}

// UnmarshalJSON sets Data to the full message unless it carries a "data" object
// of its own.
func (m *TaskNotificationMessage) UnmarshalJSON(data []byte) error {
	type Alias TaskNotificationMessage
	if err := decodeLenient(data, (*Alias)(m)); err != nil {
		return err
	}
	if m.Data == nil {
		return json.Unmarshal(data, &m.Data)
	}
	return nil
}

// GetMessageType returns the type of the message.
func (m *TaskNotificationMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns true for task notification messages.
func (m *TaskNotificationMessage) ShouldDisplayToUser() bool {
	return true
}

func (m *TaskNotificationMessage) isMessage() {}

// TaskUpdatedMessage is emitted when a background task's state changes.
//
// The CLI emits system/task_updated events as a task moves through its
// lifecycle. Patch carries the changed fields (e.g. "status", "end_time");
// when the patched status is terminal (see IsTerminalTaskStatus) the task has
// finished.
//
// Lifecycle note: a background task's terminal state can arrive *only* as a
// TaskUpdatedMessage with no accompanying TaskNotificationMessage — for
// example a task stopped via StopTask reports status "killed" here, and the
// matching notification is sometimes suppressed. Consumers that track active
// task IDs should therefore clear them on a terminal status (see
// IsTerminalTaskStatus) from *either* a TaskNotificationMessage or a
// TaskUpdatedMessage.
type TaskUpdatedMessage struct {
	Type      string                 `json:"type"` // "system"
	Subtype   string                 `json:"subtype"`
	TaskID    string                 `json:"task_id"`
	Patch     map[string]interface{} `json:"patch,omitempty"`
	Status    string                 `json:"-"` // Derived from Patch["status"]; empty when the patch carries no status
	SessionID string                 `json:"session_id,omitempty"`
	UUID      string                 `json:"uuid,omitempty"`
}

// GetMessageType returns the type of the message.
func (m *TaskUpdatedMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns false for task updated messages (internal).
func (m *TaskUpdatedMessage) ShouldDisplayToUser() bool {
	return false
}

func (m *TaskUpdatedMessage) isMessage() {}

// IsTerminal reports whether this update marks the task as finished.
func (m *TaskUpdatedMessage) IsTerminal() bool {
	return IsTerminalTaskStatus(m.Status)
}

// UnmarshalJSON implements custom unmarshaling for TaskUpdatedMessage,
// deriving Status from the patch. Parsed defensively: the patch may omit
// status/uuid/session_id and parsing must never fail on a lifecycle event.
func (m *TaskUpdatedMessage) UnmarshalJSON(data []byte) error {
	type Alias TaskUpdatedMessage
	aux := (*Alias)(m)
	if err := decodeLenient(data, aux); err != nil {
		return err
	}
	// Terminal-ness is derived from patch.status; the CLI is assumed to set it
	// on terminal transitions. A patch that carries only end_time/result/error
	// (no status) is left non-terminal (Status == "") — the full patch is
	// still preserved on Patch for callers that need more.
	if m.Patch != nil {
		if status, ok := m.Patch["status"].(string); ok {
			m.Status = status
		}
	}
	return nil
}

// HookEventMessage reports a hook starting or responding. The CLI sends these
// as system messages with subtype "hook_started" or "hook_response" when
// IncludeHookEvents is set, and for SessionStart and Setup hooks regardless.
type HookEventMessage struct {
	Type     string `json:"type"`              // "system"
	Subtype  string `json:"subtype,omitempty"` // "hook_started" or "hook_response"
	Event    string `json:"event"`             // Hook event name, e.g. "PreToolUse"
	HookName string `json:"hook_name,omitempty"`
	// Data is the full message as the CLI sent it.
	Data      map[string]interface{} `json:"data,omitempty"`
	SessionID string                 `json:"session_id,omitempty"`
	UUID      string                 `json:"uuid,omitempty"`
}

// newHookEventMessage builds a HookEventMessage from a system message with
// subtype hook_started or hook_response.
func newHookEventMessage(data []byte) (*HookEventMessage, error) {
	var payload map[string]interface{}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	text := func(key string) string {
		value, _ := payload[key].(string)
		return value
	}
	msg := &HookEventMessage{
		Type:      text("type"),
		Subtype:   text("subtype"),
		HookName:  text("hook_name"),
		Data:      payload,
		SessionID: text("session_id"),
		UUID:      text("uuid"),
	}
	// "event" and "data" are the keys HookEventMessage marshals to.
	if own, ok := payload["data"].(map[string]interface{}); ok {
		msg.Data = own
	}
	for _, key := range []string{"hook_event", "event", "hook_name", "hook_event_name"} {
		if msg.Event = text(key); msg.Event != "" {
			break
		}
	}
	return msg, nil
}

// GetMessageType returns the type of the message.
func (m *HookEventMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns false for hook event messages (diagnostic).
func (m *HookEventMessage) ShouldDisplayToUser() bool {
	return false
}

func (m *HookEventMessage) isMessage() {}

// MirrorErrorMessage is emitted when a SessionStore.Append() call fails.
// This allows the caller to detect transcript mirroring failures.
type MirrorErrorMessage struct {
	Type    string      `json:"type"` // "mirror_error"
	Key     interface{} `json:"key,omitempty"`
	Error   string      `json:"error"`
	Message string      `json:"message,omitempty"`
}

// GetMessageType returns the type of the message.
func (m *MirrorErrorMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns true for mirror error messages (indicates data loss).
func (m *MirrorErrorMessage) ShouldDisplayToUser() bool {
	return true
}

func (m *MirrorErrorMessage) isMessage() {}

// ResultMessage represents a result message with cost and usage information.
type ResultMessage struct {
	Type              string                 `json:"type"`
	Subtype           string                 `json:"subtype"`
	DurationMs        int                    `json:"duration_ms"`
	DurationAPIMs     int                    `json:"duration_api_ms"`
	IsError           bool                   `json:"is_error"`
	NumTurns          int                    `json:"num_turns"`
	SessionID         string                 `json:"session_id"`
	TotalCostUSD      *float64               `json:"total_cost_usd,omitempty"`
	Usage             map[string]interface{} `json:"usage,omitempty"`
	Result            *string                `json:"result,omitempty"`
	StopReason        *string                `json:"stop_reason,omitempty"`
	StructuredOutput  interface{}            `json:"structured_output,omitempty"`
	ModelUsage        map[string]interface{} `json:"model_usage,omitempty"` // Usage per model name
	PermissionDenials []interface{}          `json:"permission_denials,omitempty"`
	UUID              *string                `json:"uuid,omitempty"`

	// Errors lists what went wrong when IsError is set. It may be empty.
	Errors ResultErrors `json:"errors,omitempty"`
	// TerminalReason says why the run ended, e.g. "completed", "max_turns",
	// "api_error" or, after an interrupt, "aborted_streaming".
	TerminalReason *string `json:"terminal_reason,omitempty"`
	// APIErrorStatus is the HTTP status of the failing API call, if any.
	APIErrorStatus *int `json:"api_error_status,omitempty"`
}

// ResultErrors is the list of error texts on a ResultMessage.
type ResultErrors []string

// UnmarshalJSON accepts a list or a bare string and skips entries that are
// blank or not text, so an odd value never loses the whole result.
func (e *ResultErrors) UnmarshalJSON(data []byte) error {
	*e = nil
	var raw interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	items, ok := raw.([]interface{})
	if !ok {
		items = []interface{}{raw}
	}
	for _, item := range items {
		if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
			*e = append(*e, strings.TrimSpace(text))
		}
	}
	return nil
}

// UnmarshalJSON reads ModelUsage from "modelUsage", the key the CLI sends,
// and from "model_usage", the key this type marshals to.
func (m *ResultMessage) UnmarshalJSON(data []byte) error {
	type Alias ResultMessage
	aux := &struct {
		WireModelUsage map[string]interface{} `json:"modelUsage"`
		*Alias
	}{
		Alias: (*Alias)(m),
	}
	if err := decodeLenient(data, aux); err != nil {
		return err
	}
	if aux.WireModelUsage != nil {
		m.ModelUsage = aux.WireModelUsage
	}
	return nil
}

// ErrorMessage is the last message on a Query channel when the CLI failed. The
// CLI never sends it. Err is a *ResultError when the CLI reported why the run
// failed, and usually a *ProcessError otherwise. Client reports the same error
// from Client.Err instead.
type ErrorMessage struct {
	Type string `json:"type"` // "error"
	Err  error  `json:"-"`
}

// GetMessageType returns the type of the message.
func (m *ErrorMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns true: the run failed.
func (m *ErrorMessage) ShouldDisplayToUser() bool {
	return true
}

// MarshalJSON writes the error as text, which encoding/json cannot do itself.
func (m *ErrorMessage) MarshalJSON() ([]byte, error) {
	text := ""
	if m.Err != nil {
		text = m.Err.Error()
	}
	return json.Marshal(map[string]string{"type": m.Type, "error": text})
}

func (m *ErrorMessage) isMessage() {}

// GetMessageType returns the type of the message.
func (m *ResultMessage) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns false for result messages (metadata only).
func (m *ResultMessage) ShouldDisplayToUser() bool {
	return false
}

func (m *ResultMessage) isMessage() {}

// StreamEvent represents a stream event for partial message updates during streaming.
type StreamEvent struct {
	Type            string                 `json:"type"`
	UUID            string                 `json:"uuid"`
	SessionID       string                 `json:"session_id"`
	Event           map[string]interface{} `json:"event"` // The raw Anthropic API stream event
	ParentToolUseID *string                `json:"parent_tool_use_id,omitempty"`
}

// GetMessageType returns the type of the message.
func (m *StreamEvent) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns false for stream events (internal only).
func (m *StreamEvent) ShouldDisplayToUser() bool {
	return false
}

func (m *StreamEvent) isMessage() {}

// RateLimitStatus represents the rate limit state.
type RateLimitStatus string

const (
	RateLimitStatusAllowed        RateLimitStatus = "allowed"
	RateLimitStatusAllowedWarning RateLimitStatus = "allowed_warning"
	RateLimitStatusRejected       RateLimitStatus = "rejected"
)

// RateLimitType represents the type of rate limit.
type RateLimitType string

const (
	RateLimitTypeFiveHour       RateLimitType = "five_hour"
	RateLimitTypeSevenDay       RateLimitType = "seven_day"
	RateLimitTypeSevenDayOpus   RateLimitType = "seven_day_opus"
	RateLimitTypeSevenDaySonnet RateLimitType = "seven_day_sonnet"
	RateLimitTypeOverage        RateLimitType = "overage"
)

// RateLimitInfo contains rate limit state information.
type RateLimitInfo struct {
	Status                RateLimitStatus `json:"status"`
	ResetsAt              *int64          `json:"resets_at,omitempty"` // Unix timestamp in seconds
	RateLimitType         RateLimitType   `json:"rate_limit_type"`
	Utilization           *float64        `json:"utilization,omitempty"`
	OverageStatus         *string         `json:"overage_status,omitempty"`
	OverageResetsAt       *int64          `json:"overage_resets_at,omitempty"` // Unix timestamp in seconds
	OverageDisabledReason *string         `json:"overage_disabled_reason,omitempty"`
	// Raw is the object as the CLI sent it, including fields not modeled here.
	Raw map[string]interface{} `json:"raw,omitempty"`
}

// UnmarshalJSON reads the camelCase keys the CLI sends as well as the
// snake_case keys this type marshals to. A field of an unexpected type is left
// unset; Raw still has it.
func (r *RateLimitInfo) UnmarshalJSON(data []byte) error {
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw == nil {
		return nil // JSON null
	}

	text := func(keys ...string) *string {
		for _, key := range keys {
			if value, ok := raw[key].(string); ok {
				return &value
			}
		}
		return nil
	}
	timestamp := func(keys ...string) *int64 {
		for _, key := range keys {
			if value, ok := raw[key].(float64); ok {
				seconds := int64(value)
				return &seconds
			}
		}
		return nil
	}

	*r = RateLimitInfo{
		ResetsAt:              timestamp("resetsAt", "resets_at"),
		OverageStatus:         text("overageStatus", "overage_status"),
		OverageResetsAt:       timestamp("overageResetsAt", "overage_resets_at"),
		OverageDisabledReason: text("overageDisabledReason", "overage_disabled_reason"),
		Raw:                   raw,
	}
	if status := text("status"); status != nil {
		r.Status = RateLimitStatus(*status)
	}
	if limitType := text("rateLimitType", "rate_limit_type"); limitType != nil {
		r.RateLimitType = RateLimitType(*limitType)
	}
	if utilization, ok := raw["utilization"].(float64); ok {
		r.Utilization = &utilization
	}
	// Reading back a marshaled RateLimitInfo: keep the original object.
	if original, ok := raw["raw"].(map[string]interface{}); ok {
		r.Raw = original
	}
	return nil
}

// RateLimitEvent is emitted when rate limit state changes.
type RateLimitEvent struct {
	Type          string         `json:"type"` // "rate_limit_event"
	RateLimitInfo *RateLimitInfo `json:"rate_limit_info"`
	UUID          *string        `json:"uuid,omitempty"`
	SessionID     *string        `json:"session_id,omitempty"`
}

// GetMessageType returns the type of the message.
func (m *RateLimitEvent) GetMessageType() string {
	return m.Type
}

// ShouldDisplayToUser returns false for rate limit events (metadata only).
func (m *RateLimitEvent) ShouldDisplayToUser() bool {
	return false
}

func (m *RateLimitEvent) isMessage() {}

// UnmarshalMessage unmarshals a JSON message into the appropriate message type.
func UnmarshalMessage(data []byte) (Message, error) {
	var typeCheck struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
	}
	if err := json.Unmarshal(data, &typeCheck); err != nil {
		return nil, NewJSONDecodeErrorWithCause("failed to determine message type", string(data), err)
	}

	switch typeCheck.Type {
	case "user":
		var msg UserMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal user message", string(data), err)
		}
		return &msg, nil
	case "assistant":
		var msg AssistantMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal assistant message", string(data), err)
		}
		return &msg, nil
	case "system", "control_request", "control_response":
		// Task lifecycle events arrive from the CLI as system messages with
		// dedicated subtypes; route them to their typed messages so consumers
		// can track task state without inspecting raw system data.
		if typeCheck.Type == "system" {
			switch typeCheck.Subtype {
			case "task_started":
				var msg TaskStartedMessage
				if err := decodeLenient(data, &msg); err != nil {
					return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task started message", string(data), err)
				}
				return &msg, nil
			case "task_progress":
				var msg TaskProgressMessage
				if err := decodeLenient(data, &msg); err != nil {
					return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task progress message", string(data), err)
				}
				return &msg, nil
			case "task_notification":
				var msg TaskNotificationMessage
				if err := decodeLenient(data, &msg); err != nil {
					return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task notification message", string(data), err)
				}
				return &msg, nil
			case "task_updated":
				var msg TaskUpdatedMessage
				if err := json.Unmarshal(data, &msg); err != nil {
					return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task updated message", string(data), err)
				}
				return &msg, nil
			case "hook_started", "hook_response":
				msg, err := newHookEventMessage(data)
				if err != nil {
					return nil, NewJSONDecodeErrorWithCause("failed to unmarshal hook event message", string(data), err)
				}
				return msg, nil
			}
		}
		// system, control_request, and control_response are all SystemMessage types
		var msg SystemMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal system message", string(data), err)
		}
		return &msg, nil
	case "result":
		var msg ResultMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal result message", string(data), err)
		}
		return &msg, nil
	case "stream_event":
		var msg StreamEvent
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal stream event", string(data), err)
		}
		return &msg, nil
	case "rate_limit_event", "rate_limit":
		var msg RateLimitEvent
		if err := decodeLenient(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal rate limit event", string(data), err)
		}
		if msg.RateLimitInfo == nil {
			msg.RateLimitInfo = &RateLimitInfo{}
		}
		return &msg, nil
	case "task_started":
		var msg TaskStartedMessage
		if err := decodeLenient(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task started message", string(data), err)
		}
		return &msg, nil
	case "task_progress":
		var msg TaskProgressMessage
		if err := decodeLenient(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task progress message", string(data), err)
		}
		return &msg, nil
	case "task_notification":
		var msg TaskNotificationMessage
		if err := decodeLenient(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task notification message", string(data), err)
		}
		return &msg, nil
	case "task_updated":
		var msg TaskUpdatedMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal task updated message", string(data), err)
		}
		return &msg, nil
	case "hook_event":
		var msg HookEventMessage
		if err := decodeLenient(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal hook event message", string(data), err)
		}
		return &msg, nil
	case "mirror_error":
		var msg MirrorErrorMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal mirror error message", string(data), err)
		}
		return &msg, nil
	default:
		// Forward compatibility: skip unknown message types from future CLI versions
		// rather than returning an error. Return a SystemMessage with the raw type.
		var msg SystemMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, NewJSONDecodeErrorWithCause("failed to unmarshal unknown message type", string(data), err)
		}
		return &msg, nil
	}
}
