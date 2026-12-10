package llmwire

import (
	"encoding/json"
	"io"
)

func encodeResponses(req Request, caps Capabilities, body map[string]any) (map[string]any, string, error) {
	if req.JSONOutput {
		body["text"] = map[string]any{"format": map[string]string{"type": "json_object"}}
	}
	input := []any{}
	for _, m := range req.Messages {
		if m.Role == "tool" {
			input = append(input, map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": m.Content})
			continue
		}
		if len(m.Continuation) > 0 {
			var items []json.RawMessage
			if json.Unmarshal(m.Continuation, &items) != nil {
				return nil, "", ErrInvalidOutput
			}
			for _, item := range items {
				input = append(input, item)
			}
			continue
		}
		if m.Content != "" || len(m.Images) > 0 {
			var content any = m.Content
			if len(m.Images) > 0 {
				blocks := []any{map[string]any{"type": "input_text", "text": m.Content}}
				for _, data := range m.Images {
					blocks = append(blocks, map[string]any{"type": "input_image", "image_url": data, "detail": "auto"})
				}
				content = blocks
			}
			input = append(input, map[string]any{"role": m.Role, "content": content})
		}
		for _, c := range m.ToolCalls {
			input = append(input, map[string]any{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": string(c.Arguments)})
		}
	}
	body["input"] = input
	if req.System != "" {
		body["instructions"] = req.System
	}
	if caps.StoreFalse {
		body["store"] = false
	}
	if caps.EncryptedReasoning {
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	if caps.ReasoningEffort != "" {
		body["reasoning"] = map[string]any{"effort": caps.ReasoningEffort}
	}
	tools := []any{}
	for _, t := range req.Tools {
		v := map[string]any{"type": "function", "name": t.Name, "description": t.Description, "parameters": t.Schema}
		if caps.StrictTools {
			v["strict"] = true
		}
		tools = append(tools, v)
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if req.FinalAnswer {
		body["tool_choice"] = "none"
	}
	return body, "/responses", nil

}
func decodeResponses(raw []byte) (Response, error) {
	var v responsesWire
	if err := ParseJSON(raw, &v); err != nil {
		return Response{}, err
	}
	return parseResponses(v)
}

type responsesWire struct {
	Status string            `json:"status"`
	Output []json.RawMessage `json:"output"`
	Usage  NativeUsage       `json:"usage"`
}

func parseResponses(v responsesWire) (Response, error) {
	r := Response{Message: Message{Role: "assistant"}, Usage: v.Usage.Normalized(Responses), Finish: v.Status}
	r.UsageFinal = v.Usage.HasTotals(Responses) && (v.Status == "completed" || v.Status == "incomplete" || v.Status == "failed")
	r.Message.Continuation, _ = json.Marshal(v.Output)
	for _, raw := range v.Output {
		var block nativeBlock
		if err := ParseJSON(raw, &block); err != nil {
			return r, err
		}
		switch block.Type {
		case "message":
			for _, c := range block.Content {
				if c.Type == "output_text" {
					r.Message.Content += c.Text
				}
				if c.Type == "refusal" {
					return r, ContractError("provider declined the request")
				}
			}
		case "function_call":
			r.Message.ToolCalls = append(r.Message.ToolCalls, ToolCall{ID: block.CallID, Name: block.Name, Arguments: json.RawMessage(block.Arguments)})
		case "reasoning":
		default:
			return r, ErrInvalidOutput
		}
	}
	if v.Status != "completed" {
		return r, ContractError("provider response did not complete")
	}
	if len(v.Output) == 0 {
		return r, ErrInvalidOutput
	}
	return r, nil
}
func streamResponses(reader io.Reader, limit int, emit func(Event) error) (result Response, streamErr error) {
	result = Response{Message: Message{Role: "assistant"}}
	observed := observation{limit: limit}
	defer func() { observed.apply(&result) }()
	arguments := map[int]string{}
	err := scanSSE(reader, limit, func(raw []byte) (bool, error) {
		var e struct {
			Type     string          `json:"type"`
			Delta    string          `json:"delta"`
			Index    int             `json:"output_index"`
			Item     json.RawMessage `json:"item"`
			Response responsesWire   `json:"response"`
		}
		if err := ParseJSON(raw, &e); err != nil {
			return false, err
		}
		switch e.Type {
		case "response.created", "response.in_progress":
			result.Usage = usageLowerBound(result.Usage, e.Response.Usage.Normalized(Responses))
		case "response.output_text.delta":
			if err := observed.add(e.Delta, false); err != nil {
				return false, err
			}
			result.Message.Content += e.Delta
			if len(result.Message.Content) > limit {
				return false, ErrLimit
			}
			return false, emit(Event{Type: "text_delta", Text: e.Delta})
		case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
			return false, observed.add(e.Delta, true)
		case "response.output_item.done":
			var block nativeBlock
			if json.Unmarshal(e.Item, &block) != nil {
				return false, ErrInvalidOutput
			}
			if block.Type == "reasoning" {
				return false, observed.add(string(e.Item), true)
			}
		case "response.output_item.added":
			if e.Index < 0 || e.Index > 1024 {
				return false, ErrInvalidOutput
			}
			var block nativeBlock
			if json.Unmarshal(e.Item, &block) != nil {
				return false, ErrInvalidOutput
			}
			if block.Type == "function_call" {
				if err := observed.add(block.Arguments, false); err != nil {
					return false, err
				}
				arguments[e.Index] = block.Arguments
			}
			if block.Type == "reasoning" {
				return false, observed.add(string(e.Item), true)
			}
		case "response.function_call_arguments.delta":
			if err := observed.add(e.Delta, false); err != nil {
				return false, err
			}
			prior, ok := arguments[e.Index]
			if !ok {
				return false, ErrInvalidOutput
			}
			if len(prior)+len(e.Delta) > limit {
				return false, ErrLimit
			}
			arguments[e.Index] = prior + e.Delta
		case "response.completed":
			parsed, err := parseResponses(e.Response)
			if !parsed.UsageFinal {
				parsed.Usage = usageLowerBound(parsed.Usage, result.Usage)
			}
			if result.Message.Content != "" && result.Message.Content != parsed.Message.Content {
				return false, ErrInvalidOutput
			}
			emitCompletedText := result.Message.Content == "" && parsed.Message.Content != ""
			result = parsed
			if emitCompletedText {
				if err := emit(Event{Type: "text_delta", Text: parsed.Message.Content}); err != nil {
					return false, err
				}
			}
			return true, err
		case "response.incomplete", "response.failed", "error":
			if e.Response.Status != "" || len(e.Response.Output) > 0 {
				parsed, _ := parseResponses(e.Response)
				if !parsed.UsageFinal {
					parsed.Usage = usageLowerBound(parsed.Usage, result.Usage)
				}
				result = parsed
			}
			return false, ErrInvalidOutput
		}
		return false, nil
	})
	return result, err
}
