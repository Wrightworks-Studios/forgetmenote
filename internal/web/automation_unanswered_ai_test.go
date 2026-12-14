package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"forgetmenote/internal/automation"
	"forgetmenote/internal/pg/pgtest"
)

// hourlyAIScript installs a package that asks the model one question an hour,
// answered by respond, which is told how many calls the provider has received.
func hourlyAIScript(t *testing.T, code string, respond func(w http.ResponseWriter, call int32)) (*Server, automation.Spec, *atomic.Int32) {
	t.Helper()
	return aiScript(t, code, nil, respond)
}

// aiScript is hourlyAIScript with the connection's capabilities, for example a
// streamed answer.
func aiScript(t *testing.T, code string, capabilities map[string]any, respond func(w http.ResponseWriter, call int32)) (*Server, automation.Spec, *atomic.Int32) {
	t.Helper()
	app, e := scriptFixture(t, code, []string{"ai.structured"}, nil, nil)
	calls := &atomic.Int32{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		respond(w, calls.Add(1))
	}))
	t.Cleanup(provider.Close)
	connection := map[string]any{"id": "local", "label": "Fixture", "format": "chat-completions", "baseURL": provider.URL, "models": []string{"synthetic"}, "defaultModel": "synthetic", "local": true}
	if capabilities != nil {
		connection["capabilities"] = capabilities
	}
	raw, _ := json.Marshal(map[string]any{"defaultConnection": "local", "connections": []any{connection}})
	file := filepath.Join(t.TempDir(), "chat.json")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := app.ConfigureChat(file); err != nil {
		t.Fatal(err)
	}
	e.run.Spec.AIConnection = "local"
	e.run.Spec.IntervalSeconds = 3600
	if err := refreshScriptContract(t, app, e); err != nil {
		t.Fatal(err)
	}
	return app, e.run.Spec, calls
}

func answerSeven(w http.ResponseWriter) {
	w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"value\":7}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
}

// dropConnection loses the provider's answer after it received the request.
func dropConnection(t *testing.T, w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	conn.Close()
}

// scheduledRun schedules spec at a time and runs what that queued. It returns
// the newest run and how many runs the job has.
func scheduledRun(t *testing.T, app *Server, spec automation.Spec, at time.Time) (automation.Run, int) {
	t.Helper()
	if err := app.automations.Queue.Schedule([]automation.Spec{spec}, at); err != nil {
		t.Fatal(err)
	}
	if _, err := app.automations.Queue.RunNext(t.Context(), app.automationrun.RunAutomation); err != nil {
		t.Fatal(err)
	}
	runs, err := app.automations.Queue.List()
	if err != nil || len(runs) == 0 {
		t.Fatal("no scheduled run", err)
	}
	return runs[len(runs)-1], len(runs)
}

const askOnce = `def main(host):
    schema = {'type': 'object', 'properties': {'value': {'type': 'integer'}}, 'required': ['value'], 'additionalProperties': False}
    return host.call('ask', 'ai.structured', prompt='Read the synthetic value.', schema=schema)
`

// Each run caches its own analysis, as a package keyed by its evidence does.
const askOnceCached = `def main(host):
    schema = {'type': 'object', 'properties': {'value': {'type': 'integer'}}, 'required': ['value'], 'additionalProperties': False}
    return host.call('ask', 'ai.structured', cacheKey=host.call('', 'run.info')['id'], prompt='Read the synthetic value.', schema=schema)
`

// A model call whose answer is lost has nothing to reconcile: the run ends
// with the call's possible cost on record and is not repeated, and the job
// runs again at its next scheduled time.
func TestScriptUnansweredAICallDoesNotBlockTheNextRun(t *testing.T) {
	for name, code := range map[string]string{"plain": askOnce, "cached": askOnceCached} {
		t.Run(name, func(t *testing.T) {
			app, spec, calls := hourlyAIScript(t, code, func(w http.ResponseWriter, call int32) {
				if call == 1 {
					dropConnection(t, w)
					return
				}
				answerSeven(w)
			})
			now := time.Now()
			failed, _ := scheduledRun(t, app, spec, now)
			if failed.State != "failed" {
				t.Fatalf("the run whose AI call got no answer is %s: %s", failed.State, failed.Error)
			}
			if step := failed.Script.Steps["ask"]; failed.InputTokens == 0 || !failed.Script.Uncertain() || !strings.Contains(step.Error, "automation model request failed") {
				t.Fatalf("the unanswered call's possible cost is not on record: %d input tokens, step %+v", failed.InputTokens, step)
			}
			if _, runs := scheduledRun(t, app, spec, now); runs != 1 || calls.Load() != 1 {
				t.Fatalf("the failed run repeated its paid call: %d runs, %d calls", runs, calls.Load())
			}
			next, runs := scheduledRun(t, app, spec, now.Add(time.Hour))
			if runs != 2 || next.State != "completed" || calls.Load() != 2 {
				t.Fatalf("the next scheduled run did not start and finish: %d runs, %d calls, %s: %s", runs, calls.Load(), next.State, next.Error)
			}
		})
	}
}

// A gateway that dies during a model call leaves the call started. The run is
// recovered without buying the call again, ends failed and frees the job.
func TestScriptAICallInterruptedByACrashIsNotRepeatedAndFreesTheJob(t *testing.T) {
	asked, hung := make(chan struct{}), make(chan struct{})
	app, spec, calls := hourlyAIScript(t, askOnce, func(w http.ResponseWriter, call int32) {
		if call == 1 {
			close(asked)
			<-hung
			return
		}
		answerSeven(w)
	})
	db := pgtest.Org(t)
	other, leave := pgtest.Gateway(t, db)
	var err error
	if app.automations.Queue, err = automation.Open(other); err != nil {
		t.Fatal(err)
	}
	crashed := app.automations.Queue
	now := time.Now()
	if err = crashed.Schedule([]automation.Spec{spec}, now); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = crashed.RunNext(context.Background(), app.automationrun.RunAutomation)
	}()
	defer func() { close(hung); <-ended }()
	<-asked
	leave()

	if app.automations.Queue, err = automation.Open(db); err != nil {
		t.Fatal(err)
	}
	recovered, runs := scheduledRun(t, app, spec, now)
	if runs != 1 || recovered.State != "failed" || calls.Load() != 1 || !strings.Contains(recovered.Error, "unknown outcome") {
		t.Fatalf("recovered run is %s after %d calls in %d runs: %s", recovered.State, calls.Load(), runs, recovered.Error)
	}
	if step := recovered.Script.Steps["ask"]; step == nil || step.State != "started" || len(step.Input) == 0 {
		t.Fatalf("the interrupted call is not on record: %+v", step)
	}
	next, runs := scheduledRun(t, app, spec, now.Add(time.Hour))
	if runs != 2 || next.State != "completed" || calls.Load() != 2 {
		t.Fatalf("the next scheduled run did not start and finish: %d runs, %d calls, %s: %s", runs, calls.Load(), next.State, next.Error)
	}
}

// A message that may have been sent still needs reconciling before the job
// runs again, also after a restart.
func TestScriptUnknownPostStillBlocksTheNextRun(t *testing.T) {
	app, e, posts := slackPostFixture(t, "def main(host):\n    return host.call('post', 'messages.post', text='Synthetic result')\n", nil, nil, func(w http.ResponseWriter, _ int) { dropConnection(t, w) })
	e.run.Spec.IntervalSeconds = 3600
	if err := refreshScriptContract(t, app, e); err != nil {
		t.Fatal(err)
	}
	dir, now := t.TempDir(), time.Now()
	for i := range 3 {
		var err error
		if app.automations.Queue, err = automation.Open(pgtest.Dir(t, dir)); err != nil {
			t.Fatal(err)
		}
		run, runs := scheduledRun(t, app, e.run.Spec, now.Add(time.Duration(i)*time.Hour))
		if run.State != "action-required" || runs != 1 || posts.count() != 1 {
			t.Fatalf("after %d hours: %d runs, %d posts, %s: %s", i, runs, posts.count(), run.State, run.Error)
		}
	}
}
