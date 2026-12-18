package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// streamAnswer sends content as a streamed chat-completions answer, one chunk
// per part, waiting gap between chunks. It returns how many parts it sent before
// the client went away.
func streamAnswer(w http.ResponseWriter, r *http.Request, parts []string, gap time.Duration) int {
	w.Header().Set("Content-Type", "text/event-stream")
	for i, part := range parts {
		if i > 0 && gap > 0 {
			select {
			case <-r.Context().Done():
				return i
			case <-time.After(gap):
			}
		}
		raw, _ := json.Marshal(part)
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\n", raw)
		w.(http.Flusher).Flush()
	}
	fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n")
	return len(parts)
}

// streamedParts splits text into one chunk per character, as a provider
// streams a long answer.
func streamedParts(text string) []string {
	parts := []string{}
	for _, r := range text {
		parts = append(parts, string(r))
	}
	return parts
}

// streamingConnection makes the fixture's connection stream its answers.
func streamingConnection(t *testing.T, app *Server) {
	t.Helper()
	config := *app.chat.Config
	config.Connections = append(config.Connections[:0:0], config.Connections...)
	config.Connections[0].Capabilities.Stream = true
	raw, _ := json.Marshal(config)
	file := filepath.Join(t.TempDir(), "chat.json")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := app.ConfigureChat(file); err != nil {
		t.Fatal(err)
	}
}

// An automation checks its authority before it sends a model request and
// before it uses the answer. While a streamed answer arrives it rechecks about
// once a second, not for every chunk: each check can reread the run's
// repository sources.
func TestStreamedModelAnswerIsRecheckedAboutOnceASecond(t *testing.T) {
	t.Run("a long answer", func(t *testing.T) {
		text := strings.Repeat("SYNTHETIC_STREAMED_ANSWER ", 20)
		app, run, ctx := automationProviderFixture(t, 2, 2, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			streamAnswer(w, r, streamedParts(text), 0)
		})
		streamingConnection(t, app)
		var checks atomic.Int32
		answer, err := app.automationrun.AnswerChecked(ctx, run, "Answer.", false, nil, func(context.Context) error {
			checks.Add(1)
			return nil
		})
		if err != nil || answer != text {
			t.Fatalf("streamed answer = %q, %v", answer, err)
		}
		if n := checks.Load(); n < 2 || n > 4 {
			t.Fatalf("a %d-chunk answer arriving at once ran the check %d times, want one before sending, one before use and at most two more", len(text), n)
		}
	})
	t.Run("authority lost while the answer arrives", func(t *testing.T) {
		parts := streamedParts("SYNTHETIC_SLOW_ANSWER")
		sent := make(chan int, 1)
		app, run, ctx := automationProviderFixture(t, 2, 2, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			sent <- streamAnswer(w, r, parts, 200*time.Millisecond)
		})
		streamingConnection(t, app)
		var checks atomic.Int32
		_, err := app.automationrun.AnswerChecked(ctx, run, "Answer.", false, nil, func(context.Context) error {
			if checks.Add(1) > 1 {
				return errors.New("synthetic authority revoked")
			}
			return nil
		})
		if err == nil || err.Error() != "automation model request failed: request check refused" {
			t.Fatalf("revoked authority reported as %v", err)
		}
		// The answer takes about four seconds; the recheck a second in stops it.
		if n := <-sent; n == 0 || n >= len(parts) {
			t.Fatalf("provider sent %d of %d chunks after authority was revoked", n, len(parts))
		}
	})
}

// countGitHubTokens counts the installation tokens the fixture's repository
// source asks GitHub for.
type countGitHubTokens struct {
	base   http.RoundTripper
	tokens atomic.Int32
}

func (c *countGitHubTokens) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/access_tokens") {
		c.tokens.Add(1)
	}
	return c.base.RoundTrip(r)
}

// A script's streamed AI step does not ask GitHub for a token for every chunk
// of the answer: its authority check rereads the package from the repository
// source, which confirms the installation's access with GitHub.
func TestStreamedScriptAIStepAsksGitHubForFewTokens(t *testing.T) {
	parts := append([]string{`{"value":`}, append(streamedParts(strings.Repeat(" ", 200)), "7}")...)
	app, spec, calls := aiScript(t, askOnce, map[string]any{"stream": true}, func(w http.ResponseWriter, _ int32) {
		streamAnswer(w, &http.Request{}, parts, 0)
	})
	client := app.repositoryConnections.github.Client
	counter := &countGitHubTokens{base: client.HTTP.Transport}
	client.HTTP.Transport = counter
	run, _ := scheduledRun(t, app, spec, time.Now())
	if run.State != "completed" || calls.Load() != 1 {
		t.Fatalf("streamed AI step ended %s after %d provider calls: %s", run.State, calls.Load(), run.Error)
	}
	n := counter.tokens.Load()
	t.Logf("one run with a %d-chunk answer asked GitHub for %d installation tokens", len(parts), n)
	if n > 30 {
		t.Fatal("too many token requests for one model call")
	}
}
