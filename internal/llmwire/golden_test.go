package llmwire

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/iotest"
)

// testdata/golden.json was recorded from the server's provider before these
// formats moved into this package. It pins request bytes, headers, decoded
// responses and stream results, errors included. A change to any of them is
// a wire change.
type goldenCorpus struct {
	Encode []goldenEncode `json:"encode"`
	Decode []goldenDecode `json:"decode"`
	Stream []goldenDecode `json:"stream"`
}
type goldenEncode struct {
	Name    string       `json:"name"`
	Format  string       `json:"format"`
	Caps    Capabilities `json:"caps"`
	Request Request      `json:"request"`
	// BadSchema replaces the first tool schema with bytes that are not JSON.
	BadSchema string `json:"badSchema"`
	Want      struct {
		Path     string            `json:"path"`
		Body     string            `json:"body"`
		Tools    []Tool            `json:"tools"`
		Header   map[string]string `json:"header"`
		Error    string            `json:"error"`
		Contract bool              `json:"contract"`
	} `json:"want"`
}
type goldenDecode struct {
	Name   string       `json:"name"`
	Format string       `json:"format"`
	Caps   Capabilities `json:"caps"`
	Limit  int          `json:"limit"`
	Body   string       `json:"body"`
	Want   goldenResult `json:"want"`
}

// Decoders may return partial tool arguments that are not JSON, so the record
// keeps every raw field as a string.
type goldenResult struct {
	Message struct {
		Role      string `json:"role"`
		Content   string `json:"content"`
		ToolCalls []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"toolCalls,omitempty"`
		Continuation string `json:"continuation,omitempty"`
	} `json:"message"`
	Usage                  Usage   `json:"usage"`
	Finish                 string  `json:"finish,omitempty"`
	UsageFinal             bool    `json:"usageFinal,omitempty"`
	ObservedOutputBytes    int     `json:"observedOutputBytes,omitempty"`
	ObservedReasoningBytes int     `json:"observedReasoningBytes,omitempty"`
	Events                 []Event `json:"events,omitempty"`
	Error                  string  `json:"error,omitempty"`
	Contract               bool    `json:"contract,omitempty"`
}

func loadGolden(t *testing.T) goldenCorpus {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus goldenCorpus
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Encode) == 0 || len(corpus.Decode) == 0 || len(corpus.Stream) == 0 {
		t.Fatal("empty golden corpus")
	}
	return corpus
}

func goldenResultOf(t *testing.T, r Response, events []Event, err error) string {
	t.Helper()
	var out goldenResult
	out.Message.Role, out.Message.Content, out.Message.Continuation = r.Message.Role, r.Message.Content, string(r.Message.Continuation)
	for _, call := range r.Message.ToolCalls {
		out.Message.ToolCalls = append(out.Message.ToolCalls, struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}{call.ID, call.Name, string(call.Arguments)})
	}
	out.Usage, out.Finish, out.UsageFinal, out.Events = r.Usage, r.Finish, r.UsageFinal, events
	out.ObservedOutputBytes, out.ObservedReasoningBytes = r.ObservedOutputBytes, r.ObservedReasoningBytes
	if err != nil {
		out.Error, out.Contract = err.Error(), errors.Is(err, ErrContract)
	}
	return goldenJSON(t, out)
}

func goldenJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestGoldenEncode(t *testing.T) {
	for _, tt := range loadGolden(t).Encode {
		t.Run(tt.Name, func(t *testing.T) {
			req := tt.Request
			if tt.BadSchema != "" {
				req.Tools = []Tool{{Name: req.Tools[0].Name, Description: req.Tools[0].Description, Schema: json.RawMessage(tt.BadSchema)}}
			}
			got, err := Encode(tt.Format, req, tt.Caps)
			if tt.Want.Error != "" {
				if err == nil || err.Error() != tt.Want.Error || errors.Is(err, ErrContract) != tt.Want.Contract {
					t.Fatalf("error %v, want %q (contract %v)", err, tt.Want.Error, tt.Want.Contract)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Path != tt.Want.Path || string(got.Body) != tt.Want.Body {
				t.Fatalf("got %s %s\nwant %s %s", got.Path, got.Body, tt.Want.Path, tt.Want.Body)
			}
			if goldenJSON(t, got.Request.Tools) != goldenJSON(t, tt.Want.Tools) {
				t.Fatalf("prepared tools %s, want %s", goldenJSON(t, got.Request.Tools), goldenJSON(t, tt.Want.Tools))
			}
			header := http.Header{}
			for name, value := range Header(tt.Format) {
				header.Set(name, value)
			}
			name, prefix := CredentialHeader(tt.Format)
			header.Set(name, prefix+"synthetic-credential")
			want := http.Header{}
			for name, value := range tt.Want.Header {
				want.Set(name, value)
			}
			if goldenJSON(t, header) != goldenJSON(t, want) {
				t.Fatalf("headers %v, want %v", header, want)
			}
			accept := "application/json"
			if tt.Caps.Stream {
				accept = "text/event-stream"
			}
			for name, value := range map[string]string{"Content-Type": "application/json", "Accept": accept} {
				if got.Header[name] != value {
					t.Fatalf("%s %q, want %q", name, got.Header[name], value)
				}
			}
			for name, value := range Header(tt.Format) {
				if got.Header[name] != value {
					t.Fatalf("%s %q, want %q", name, got.Header[name], value)
				}
			}
			if len(got.Header) != 2+len(Header(tt.Format)) {
				t.Fatalf("unexpected headers %v", got.Header)
			}
		})
	}
}

func TestGoldenDecode(t *testing.T) {
	for _, tt := range loadGolden(t).Decode {
		t.Run(tt.Name, func(t *testing.T) {
			r, err := Decode(tt.Format, []byte(tt.Body), tt.Caps)
			if got, want := goldenResultOf(t, r, nil, err), goldenJSON(t, tt.Want); got != want {
				t.Fatalf("got  %s\nwant %s", got, want)
			}
		})
	}
}

func TestGoldenStream(t *testing.T) {
	for _, tt := range loadGolden(t).Stream {
		t.Run(tt.Name, func(t *testing.T) {
			want := goldenJSON(t, tt.Want)
			// Results never depend on how the transport splits the stream.
			for _, reader := range []io.Reader{strings.NewReader(tt.Body), iotest.OneByteReader(strings.NewReader(tt.Body))} {
				var events []Event
				r, err := Stream(tt.Format, reader, tt.Caps, tt.Limit, func(e Event) error { events = append(events, e); return nil })
				if got := goldenResultOf(t, r, events, err); got != want {
					t.Fatalf("got  %s\nwant %s", got, want)
				}
			}
		})
	}
}
