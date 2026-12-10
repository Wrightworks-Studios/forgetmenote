package llmwire

import (
	"encoding/json"
	"slices"
)

var errUnsupportedFormat = ContractError("unsupported configured provider format")

// Prepare applies the rules that change what a request sends: a Chat
// Completions final answer carries no tools, and strict mode sends strict tool
// schemas (StrictToolDefinitions). A host that fits or checks requests does so
// on the prepared request.
func Prepare(format string, req Request, caps Capabilities) (Request, error) {
	// Compatible endpoints need only tool omission; optional tool-choice controls are not assumed.
	if req.FinalAnswer && format == ChatCompletions {
		req.Tools = nil
	}
	if caps.StrictTools {
		tools, err := StrictToolDefinitions(req.Tools)
		if err != nil {
			return Request{}, err
		}
		req.Tools = tools
	}
	return req, nil
}

// Body returns the native JSON body of a prepared request and the path,
// relative to the provider's base URL, to post it to.
func Body(format string, req Request, caps Capabilities) (map[string]any, string, error) {
	if format != Responses && format != Messages && format != ChatCompletions {
		return nil, "", errUnsupportedFormat
	}
	if req.ReasoningEffort != "" {
		if !slices.Contains([]string{"none", "low", "medium", "high", "xhigh", "max"}, req.ReasoningEffort) || format != Responses && format != ChatCompletions {
			return nil, "", ContractError("unsupported workload reasoning effort")
		}
		caps.ReasoningEffort = req.ReasoningEffort
	}
	body := map[string]any{"model": req.Model}
	if caps.Stream {
		body["stream"] = true
	}
	outputParam := caps.OutputTokenParameter
	if outputParam == "" {
		outputParam = "max_tokens"
		if format == Responses {
			outputParam = "max_output_tokens"
		}
	}
	body[outputParam] = req.MaxOutputTokens
	for _, message := range req.Messages {
		if err := ValidateContinuation(message.Continuation, format); err != nil {
			return nil, "", err
		}
	}
	switch format {
	case Responses:
		return encodeResponses(req, caps, body)
	case Messages:
		return encodeMessages(req, caps, body)
	default:
		return encodeCompletion(req, caps, body)
	}
}

// Encoded is a native request ready to send: POST Body to the provider's base
// URL followed by Path, with Header and the host's credential (CredentialHeader).
type Encoded struct {
	Request Request // as prepared (Prepare)
	Path    string
	Header  map[string]string
	Body    []byte
}

// Encode prepares and encodes a request. Images are sent only by Responses and
// Chat Completions; check them first with ValidateImages.
func Encode(format string, req Request, caps Capabilities) (Encoded, error) {
	req, err := Prepare(format, req, caps)
	if err != nil {
		return Encoded{}, err
	}
	body, path, err := Body(format, req, caps)
	if err != nil {
		return Encoded{}, err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return Encoded{}, ContractError("cannot encode configured provider request")
	}
	header := map[string]string{"Content-Type": "application/json", "Accept": "application/json"}
	if caps.Stream {
		header["Accept"] = "text/event-stream"
	}
	for name, value := range Header(format) {
		header[name] = value
	}
	return Encoded{Request: req, Path: path, Header: header, Body: raw}, nil
}

// Header returns the non-secret headers a format needs besides Content-Type and Accept.
func Header(format string) map[string]string {
	if format == Messages {
		return map[string]string{"anthropic-version": "2023-06-01"}
	}
	return nil
}

// CredentialHeader names the header that carries the host's provider
// credential and the text that precedes the credential in its value.
func CredentialHeader(format string) (name, prefix string) {
	if format == Messages {
		return "x-api-key", ""
	}
	return "Authorization", "Bearer "
}

// ValidateContinuation checks a saved continuation against the format that is
// about to replay it. Existing transcripts persist opaque continuations
// alongside semantic text and tool calls. Their native block kinds identify
// the protocol without rewriting private history or introducing another
// persisted schema. Never reinterpret one protocol's encrypted reasoning or
// signed thinking as another's input. Another format accepts no blocks.
func ValidateContinuation(raw json.RawMessage, format string) error {
	if len(raw) == 0 {
		return nil
	}
	if format == ChatCompletions {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return ErrInvalidOutput
		}
		var reasoning string
		if value, ok := fields["reasoning_content"]; !ok || json.Unmarshal(value, &reasoning) != nil {
			return ErrInvalidOutput
		}
		return nil
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &blocks) != nil || blocks == nil {
		return ErrInvalidOutput
	}
	for _, block := range blocks {
		supported := false
		if format == Responses {
			supported = block.Type == "reasoning" || block.Type == "message" || block.Type == "function_call"
		} else if format == Messages {
			supported = block.Type == "text" || block.Type == "thinking" || block.Type == "redacted_thinking" || block.Type == "tool_use"
		}
		if !supported {
			return ContractError("saved continuation belongs to another provider format")
		}
	}
	return nil
}
