package automation

import (
	"context"
	"errors"
	"forgetmenote/internal/pg/pgtest"
	"testing"
	"time"
)

func TestUnknownScriptOutcomeBlocksScheduledAndManualRepeats(t *testing.T) {
	spec := scriptSpec(t)
	spec.Disabled = false
	q, err := Open(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	original, err := q.Enqueue(spec, "first")
	if err != nil {
		t.Fatal(err)
	}
	_, err = q.RunNext(t.Context(), func(ctx context.Context, r *Run, save func() error) error {
		r.Script = &ScriptCheckpoint{Steps: map[string]*ScriptStep{"paid": {State: "started", Effect: true}}}
		if err := save(); err != nil {
			return err
		}
		return errors.New("model outcome unknown")
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := q.Get(original.ID)
	if got.State != "action-required" {
		t.Fatalf("unknown outcome can repeat: %+v", got)
	}
	if _, err = q.Enqueue(spec, "manual"); err == nil {
		t.Fatal("manual replay bypassed reconciliation")
	}
	if err = q.Schedule([]Spec{spec}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	runs, err := q.List()
	if err != nil || len(runs) != 1 {
		t.Fatal("scheduled another paid attempt", len(runs), err)
	}
}

func TestScriptConfigurationChangeRetainsUncertainCheckpoint(t *testing.T) {
	spec := scriptSpec(t)
	q, err := Open(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	original, err := q.Enqueue(spec, "first")
	if err != nil {
		t.Fatal(err)
	}
	_, err = q.RunNext(t.Context(), func(ctx context.Context, r *Run, save func() error) error {
		r.Script = &ScriptCheckpoint{Steps: map[string]*ScriptStep{"paid": {State: "started", Effect: true}}}
		if err := save(); err != nil {
			return err
		}
		if err := q.CancelSuperseded(spec.ID, "changed"); err != nil {
			return err
		}
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := q.Get(original.ID)
	if got.State != "action-required" || !got.Script.Uncertain() {
		t.Fatalf("changed definition lost pending generation: %+v", got)
	}
}

// A run that ends, is cancelled, is superseded or expires with an unfinished
// step keeps its job blocked only when that step may have changed something
// outside the run. An unanswered AI call cannot have.
func TestOnlyUnfinishedWritesNeedReconciliation(t *testing.T) {
	steps := func(operations ...string) *ScriptCheckpoint {
		c := &ScriptCheckpoint{Steps: map[string]*ScriptStep{"done": {Operation: "messages.post", State: "completed", Effect: true}}}
		for _, operation := range operations {
			c.Steps[operation] = &ScriptStep{Operation: operation, State: "started", Effect: true}
		}
		return c
	}
	for name, tc := range map[string]struct {
		script  *ScriptCheckpoint
		blocked bool
	}{
		"structured":       {steps("ai.structured"), false},
		"decisions":        {steps("ai.decisions"), false},
		"evaluate":         {steps("decision.evaluate"), false},
		"post":             {steps("messages.post"), true},
		"publish":          {steps("notebooks.publish"), true},
		"submit":           {steps("connectors.submit"), true},
		"search":           {steps("web.search"), true},
		"unknown":          {steps("later.operation"), true},
		"structured+write": {steps("ai.structured", "connectors.submit"), true},
	} {
		for _, ending := range []string{"failed", "cancelled", "superseded", "expired"} {
			t.Run(name+"/"+ending, func(t *testing.T) {
				spec := scriptSpec(t)
				spec.Disabled = false
				spec.Script.RetentionHours = 1
				q, err := Open(pgtest.Org(t))
				if err != nil {
					t.Fatal(err)
				}
				first, err := q.Enqueue(spec, "first")
				if err != nil {
					t.Fatal(err)
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				if _, err = q.RunNext(ctx, func(ctx context.Context, r *Run, save func() error) error {
					r.Script = tc.script
					if err := save(); err != nil {
						return err
					}
					switch ending {
					case "cancelled":
						return errors.Join(q.Cancel(r.ID), ctx.Err())
					case "superseded":
						return errors.Join(q.CancelSuperseded(spec.ID, "changed"), ctx.Err())
					case "expired":
						// The gateway stops, so the run is queued to resume.
						stop()
					}
					return errors.New("outcome unknown")
				}); err != nil {
					t.Fatal(err)
				}
				if ending == "expired" {
					if err = q.PruneLearning(time.Now().Add(2 * time.Hour)); err != nil {
						t.Fatal(err)
					}
				}
				want := map[string]string{"failed": "failed", "cancelled": "cancelled", "superseded": "cancelled", "expired": "failed"}[ending]
				if tc.blocked {
					want = "action-required"
				}
				got, err := q.Get(first.ID)
				if err != nil || got.State != want || !got.Script.Uncertain() {
					t.Fatalf("run is %s, want %s with its unfinished step on record: %v", got.State, want, err)
				}
				if _, err = q.Enqueue(spec, "second"); (err != nil) != tc.blocked {
					t.Fatalf("next run: %v, want blocked %t", err, tc.blocked)
				}
			})
		}
	}
}
