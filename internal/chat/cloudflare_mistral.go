package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Wrightworks-Studios/forgetmenote-core/llmwire"
)

const mistralModel = "@cf/mistralai/mistral-small-3.1-24b-instruct"

// The native inference endpoint accepts original inline images and guided_json.
// Its envelope contains standard completion choices and authoritative usage.
type mistralFormat struct{}

func (mistralFormat) encode(req *Request, caps Capabilities) (map[string]any, string, error) {
	if err := cloudflareNativeRequest(*req, "cloudflare-mistral"); err != nil {
		return nil, "", err
	}
	if req.Model != mistralModel || len(req.Tools) != 0 || req.ReasoningEffort != "" || req.JSONOutput {
		return nil, "", llmwire.ContractError("unsupported native Mistral extraction")
	}
	images := 0
	for _, message := range req.Messages {
		if message.Role != "user" || len(message.ToolCalls) != 0 || len(message.Continuation) != 0 {
			return nil, "", llmwire.ContractError("Mistral extraction requires original user evidence without chat history")
		}
		images += len(message.Images)
	}
	if images != 1 {
		return nil, "", llmwire.ContractError("Mistral extraction requires exactly one image")
	}
	// The extraction body is the Chat Completions body without its model.
	encoded, _, err := llmwire.Body(llmwire.ChatCompletions, req.wire(), caps)
	if err != nil {
		return nil, "", err
	}
	delete(encoded, "model")
	encoded["stream"], encoded["temperature"] = false, 0
	if len(req.Schema) > 0 {
		var schema map[string]any
		if json.Unmarshal(req.Schema, &schema) != nil || schema["type"] != "object" {
			return nil, "", llmwire.ContractError("Mistral extraction requires an object output contract")
		}
		encoded["guided_json"] = schema
	}
	return encoded, "/run/" + mistralModel, nil
}

func (mistralFormat) authorize(header http.Header, credential string) {
	(moondreamFormat{}).authorize(header, credential)
}

func (mistralFormat) decode(p *Provider, raw []byte) (Response, error) {
	var completion json.RawMessage
	if err := cloudflareResult(raw, &completion); err != nil {
		return Response{}, err
	}
	out, err := llmwire.Decode(llmwire.ChatCompletions, completion, p.connection.Capabilities)
	if err != nil {
		return out, err
	}
	if !out.UsageFinal || out.Finish != "stop" || len(out.Message.ToolCalls) != 0 || strings.TrimSpace(out.Message.Content) == "" {
		return out, llmwire.ErrInvalidOutput
	}
	return out, nil
}

func (mistralFormat) stream(_ *Provider, _ io.Reader, _ func(Event) error) (Response, error) {
	return Response{}, llmwire.ContractError("Mistral extraction uses non-streaming native inference")
}
