package domain

import "time"

// AssistantSession represents a persisted multi-turn AI Analysis conversation in PrismBench.
type AssistantSession struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	ModelID       string    `json:"model_id,omitempty"`
	ContextJobIDs []string  `json:"context_job_ids,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// AssistantToolCall records a single LLM tool invocation inside an assistant turn.
type AssistantToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // raw JSON arguments string
}

// AssistantMessage represents one persisted message (user, assistant, or tool result) in a session.
type AssistantMessage struct {
	ID         string              `json:"id"`
	SessionID  string              `json:"session_id"`
	Seq        int                 `json:"seq"`
	Role       string              `json:"role"` // "user" | "assistant" | "tool"
	Content    string              `json:"content"`
	Reasoning  string              `json:"reasoning,omitempty"`
	ToolCalls  []AssistantToolCall `json:"tool_calls,omitempty"`
	ToolCallID string              `json:"tool_call_id,omitempty"`
	ToolName   string              `json:"tool_name,omitempty"`
	ToolOK     bool                `json:"tool_ok"`
	Meta       map[string]any      `json:"meta,omitempty"`
	CreatedAt  time.Time           `json:"created_at"`
}
