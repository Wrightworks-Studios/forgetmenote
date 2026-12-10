package llmwire

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
)

// Decode reads a complete, non-streamed response body.
func Decode(format string, raw []byte, caps Capabilities) (Response, error) {
	switch format {
	case Responses:
		return decodeResponses(raw)
	case Messages:
		return decodeMessages(raw)
	case ChatCompletions:
		return decodeCompletion(raw, caps)
	}
	return Response{}, errUnsupportedFormat
}

// Stream reads a server-sent event stream and calls emit with each text delta
// as it arrives. limit bounds each event and each accumulated text, reasoning
// or tool argument (ByteLimit gives it for an output token budget), not the
// stream as a whole. The reader's owner bounds the stream's lifetime.
func Stream(format string, r io.Reader, caps Capabilities, limit int, emit func(Event) error) (Response, error) {
	if emit == nil {
		emit = func(Event) error { return nil }
	}
	switch format {
	case Responses:
		return streamResponses(r, limit, emit)
	case Messages:
		return streamMessages(r, limit, emit)
	case ChatCompletions:
		return streamCompletion(r, caps, limit, emit)
	}
	return Response{}, errUnsupportedFormat
}

// Counts generated material without making private reasoning an answer or event.
// Count decoded material, never repeated SSE metadata or keepalives.
type observation struct{ outputBytes, reasoningBytes, limit int }

func (o *observation) add(text string, reasoning bool) error {
	n := len(text)
	if n > o.limit-o.outputBytes {
		o.outputBytes = o.limit
		return ErrLimit
	}
	o.outputBytes += n
	if reasoning {
		o.reasoningBytes += n
	}
	return nil
}
func (o observation) apply(r *Response) {
	if o.outputBytes > r.ObservedOutputBytes {
		r.ObservedOutputBytes = o.outputBytes
	}
	if o.reasoningBytes > r.ObservedReasoningBytes {
		r.ObservedReasoningBytes = o.reasoningBytes
	}
}

// Bound individual frames, not the total stream. Long reasoning responses can
// carry far more framing bytes than generated text. The request context owns
// their lifetime; retained content has its own limits.
func scanSSE(r io.Reader, limit int, handle func([]byte) (bool, error)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, min(4096, limit)), limit)
	data := []byte{}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) > 0 {
				done, err := handle(data)
				if err != nil {
					return err
				}
				if done {
					return nil
				}
				data = data[:0]
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, value...)
			if len(data) > limit {
				return ErrLimit
			}
		}
	}
	if scanner.Err() != nil {
		return ErrInvalidOutput
	}
	return ErrInvalidOutput
}

// NativeUsage is a provider's usage object in any of the three formats.
type NativeUsage struct {
	inputPresent, outputPresent, promptPresent, completionPresent bool
	InputTokens                                                   int64 `json:"input_tokens"`
	OutputTokens                                                  int64 `json:"output_tokens"`
	PromptTokens                                                  int64 `json:"prompt_tokens"`
	CompletionTokens                                              int64 `json:"completion_tokens"`
	CacheRead                                                     int64 `json:"cache_read_input_tokens"`
	CacheWrite                                                    int64 `json:"cache_creation_input_tokens"`
	PromptCacheHit                                                int64 `json:"prompt_cache_hit_tokens"`
	InputDetails                                                  struct {
		Cached     int64 `json:"cached_tokens"`
		CacheWrite int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputDetails struct {
		Reasoning int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	PromptDetails struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails struct {
		Reasoning int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// Presence is distinct from a zero count and from provisional usage at stream start.
func (u *NativeUsage) UnmarshalJSON(raw []byte) error {
	type fields NativeUsage
	var v fields
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	var present map[string]json.RawMessage
	if err := json.Unmarshal(raw, &present); err != nil {
		return err
	}
	*u = NativeUsage(v)
	has := func(key string) bool { value, ok := present[key]; return ok && string(value) != "null" }
	u.inputPresent = has("input_tokens")
	u.outputPresent = has("output_tokens")
	u.promptPresent = has("prompt_tokens")
	u.completionPresent = has("completion_tokens")
	return nil
}

// HasTotals reports whether both the input and output totals of format were present.
func (u NativeUsage) HasTotals(format string) bool {
	if format == ChatCompletions {
		return u.promptPresent && u.completionPresent
	}
	return u.inputPresent && u.outputPresent
}

// Normalized returns the counts of format as Usage.
func (u NativeUsage) Normalized(format string) Usage {
	v := Usage{CacheWriteTokens: u.InputDetails.CacheWrite, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CachedTokens: u.InputDetails.Cached, ReasoningTokens: u.OutputDetails.Reasoning}
	if format == Messages {
		// Messages input_tokens excludes both cache reads and cache creation.
		v.InputTokens += u.CacheRead + u.CacheWrite
		v.CachedTokens = u.CacheRead
		v.CacheWriteTokens = u.CacheWrite
	}
	if format == ChatCompletions {
		v.InputTokens = u.PromptTokens
		v.OutputTokens = u.CompletionTokens
		v.CachedTokens = u.PromptDetails.Cached
		if v.CachedTokens == 0 {
			v.CachedTokens = u.PromptCacheHit
		}
		v.ReasoningTokens = u.CompletionDetails.Reasoning
	}
	return v
}

// Provisional native counters remain lower bounds even when an event reports
// only one component. Only an explicitly final native total replaces them.
func usageLowerBound(prior, reported Usage) Usage {
	for _, pair := range [][2]*int64{{&prior.InputTokens, &reported.InputTokens}, {&prior.OutputTokens, &reported.OutputTokens}, {&prior.CachedTokens, &reported.CachedTokens}, {&prior.CacheWriteTokens, &reported.CacheWriteTokens}, {&prior.ReasoningTokens, &reported.ReasoningTokens}} {
		if *pair[1] > *pair[0] {
			*pair[0] = *pair[1]
		}
	}
	return prior
}

type nativeBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Text      string          `json:"text"`
	Input     json.RawMessage `json:"input"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}
