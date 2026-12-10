package chat

import (
	"io"
	"net/http"

	"github.com/Wrightworks-Studios/forgetmenote-core/llmwire"
)

// providerWire owns one supported external protocol. Provider retains credentials,
// admission, cancellation, capabilities and usage validation for all formats.
type providerWire interface {
	// encode may replace req.Tools with the tools actually sent.
	encode(*Request, Capabilities) (map[string]any, string, error)
	authorize(http.Header, string)
	decode(*Provider, []byte) (Response, error)
	stream(*Provider, io.Reader, func(Event) error) (Response, error)
}

func selectProviderWire(format string) (providerWire, error) {
	switch format {
	case llmwire.Responses, llmwire.Messages, llmwire.ChatCompletions:
		return nativeWire(format), nil
	case "cloudflare-moondream":
		return moondreamFormat{}, nil
	case "cloudflare-mistral":
		return mistralFormat{}, nil
	default:
		return nil, llmwire.ContractError("unsupported configured provider format")
	}
}

// nativeWire is one of the provider protocols llmwire encodes and decodes.
type nativeWire string

func (w nativeWire) encode(req *Request, caps Capabilities) (map[string]any, string, error) {
	prepared, err := llmwire.Prepare(string(w), req.wire(), caps)
	if err != nil {
		return nil, "", err
	}
	// Admission, fitting and response checks see the tools actually sent.
	req.Tools = prepared.Tools
	return llmwire.Body(string(w), prepared, caps)
}
func (w nativeWire) authorize(header http.Header, credential string) {
	for name, value := range llmwire.Header(string(w)) {
		header.Set(name, value)
	}
	if credential != "" {
		name, prefix := llmwire.CredentialHeader(string(w))
		header.Set(name, prefix+credential)
	}
}
func (w nativeWire) decode(p *Provider, raw []byte) (Response, error) {
	return llmwire.Decode(string(w), raw, p.connection.Capabilities)
}
func (w nativeWire) stream(p *Provider, reader io.Reader, emit func(Event) error) (Response, error) {
	return llmwire.Stream(string(w), reader, p.connection.Capabilities, p.outputBytes(), emit)
}

func (p *Provider) parseResponse(raw []byte) (Response, error) { return p.wire.decode(p, raw) }
func (p *Provider) readStream(r io.Reader, emit func(Event) error) (Response, error) {
	return p.wire.stream(p, r, emit)
}
