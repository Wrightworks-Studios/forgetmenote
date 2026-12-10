// Package llmwire encodes requests for, and decodes responses from, the model
// provider protocols ForgetMeNote speaks: Anthropic Messages ("messages"),
// OpenAI Responses ("responses") and Chat Completions ("chat-completions").
//
// It holds no credentials, network transport, accounting or admission. A host
// posts the encoded body, adds its own credential under the header
// CredentialHeader names, enforces its own limits and passes the response
// body or event stream back here to decode.
package llmwire

import (
	"encoding/json"
	"errors"
)

// The supported provider protocols.
const (
	Messages        = "messages"
	Responses       = "responses"
	ChatCompletions = "chat-completions"
)

type Message struct {
	Images       []string        `json:"images,omitempty"`
	Role         string          `json:"role"`
	Content      string          `json:"content"`
	ToolCalls    []ToolCall      `json:"toolCalls,omitempty"`
	ToolCallID   string          `json:"toolCallID,omitempty"`
	Continuation json.RawMessage `json:"continuation,omitempty"`
}
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Request is one model call in protocol-neutral form.
type Request struct {
	ReasoningEffort string
	Model           string
	Messages        []Message
	System          string
	Tools           []Tool
	MaxOutputTokens int
	FinalAnswer     bool
	JSONOutput      bool
}

// Capabilities describe what a configured provider endpoint accepts and how
// requests to it are encoded.
type Capabilities struct {
	Images               bool   `json:"images,omitempty"`
	Tools                bool   `json:"tools"`
	Stream               bool   `json:"stream"`
	StrictTools          bool   `json:"strictTools"`
	StreamUsage          bool   `json:"streamUsage"`
	JSONOutput           bool   `json:"jsonOutput,omitempty"`
	StoreFalse           bool   `json:"storeFalse"`
	CacheControl         bool   `json:"cacheControl"`
	EncryptedReasoning   bool   `json:"encryptedReasoning"`
	ThinkingBudget       int    `json:"thinkingBudget,omitempty"`
	ReasoningContent     bool   `json:"reasoningContent"`
	Thinking             string `json:"thinking,omitempty"`
	ReasoningEffort      string `json:"reasoningEffort,omitempty"`
	OutputTokenParameter string `json:"outputTokenParameter,omitempty"`
}

// Usage holds token counts. Estimated marks counts a host estimated itself;
// decoders never set it.
type Usage struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CachedTokens     int64 `json:"cachedTokens"`
	ReasoningTokens  int64 `json:"reasoningTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	Estimated        bool  `json:"estimated"`
}
type Event struct {
	Type     string
	Text     string
	ToolCall *ToolCall
	Usage    *Usage
}
type Response struct {
	Message Message
	Usage   Usage
	Finish  string
	// Native totals are authoritative only when their documented final event was received.
	UsageFinal bool
	// Generated material counted while decoding, private reasoning included, so
	// a host can estimate usage when native totals are missing.
	ObservedOutputBytes    int
	ObservedReasoningBytes int
}

// ByteLimit is the encoded size allowed for a token budget. JSON escaping,
// tool envelopes and opaque reasoning need wire headroom beyond plain-text
// token estimates. Capacity follows the configured model, not a fixed byte
// cutoff. Native token/context checks remain authoritative.
func ByteLimit(tokens int) int { return tokens*24 + (1 << 20) }

// ErrContract marks a request or response that breaks the provider contract:
// native input validation and incomplete or invalid output, independently of
// display text.
var ErrContract = errors.New("provider contract failure")

type contractError struct{ message string }

func (e *contractError) Error() string { return e.message }
func (e *contractError) Unwrap() error { return ErrContract }

// ContractError returns an ErrContract failure with message as its text.
func ContractError(message string) error { return &contractError{message} }

var (
	ErrInvalidOutput = ContractError("provider returned invalid or incomplete output")
	ErrLimit         = ContractError("provider response exceeded configured limits")
)

// ParseJSON decodes provider JSON, refusing an empty or malformed body.
func ParseJSON(raw []byte, v any) error {
	if len(raw) == 0 || json.Unmarshal(raw, v) != nil {
		return ErrInvalidOutput
	}
	return nil
}
