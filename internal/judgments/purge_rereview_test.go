package judgments

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"forgetmenote/internal/chat"
	"forgetmenote/internal/pg/pgtest"
	"forgetmenote/internal/workspace"
	"github.com/Wrightworks-Studios/forgetmenote-core/decide"
)

// appliedMove runs an applying organization run that moves a.md into dest
// and returns the run's ID.
func appliedMove(t *testing.T, app *Service, operation string) string {
	t.Helper()
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(context.Background(), "dest/index.md", []byte("# Workshops\nWorkshop planning.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	id := organizerStart(t, app, `{"kind":"organize","operationId":"`+operation+`","organization":{"mode":"apply","scope":"selected","paths":["a.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	return id
}

// An Undo whose request a purge's rewrite of the notebook overtakes before it
// reads the run, while the purge has not redacted the run yet, changes no
// note: the history it expects is never newer than the run it read.
func TestOrganizerUndoExpectsNoHistoryNewerThanTheRunItRead(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	id := appliedMove(t, app, "undo-before-read")
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(ctx, "c.md", []byte("# Keys\nThe "+purgedText+" opens it.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	// The judgment records cannot be read until the purge has rewritten the
	// notebook.
	hold, err := app.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	if _, err = hold.Exec(ctx, "LOCK TABLE jev_records IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`).Code
	}()
	pgtest.WaitingFor(t, app.db, pgtest.Backend(t, hold))(1)
	purgeNotes(t, app, "c.md", purgedText)
	hold.Rollback(ctx)
	code := <-done
	if _, err := store.Read(ctx, "dest/a.md", ""); err != nil {
		t.Fatalf("an Undo that read the run after the purge's rewrite moved the note back (answered %d): %v", code, err)
	}
}

// A dismissal or Undo records its outcome only over the action it read: one
// another gateway changed meanwhile is a conflict, and keeps that change.
func TestOrganizerDismissalRecordsOnlyOverTheActionItRead(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(ctx, "dest/index.md", []byte("# Workshops\nWorkshop planning.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	id := organizerStart(t, app, `{"kind":"organize","operationId":"dismiss-over","organization":{"mode":"preview","scope":"selected","paths":["a.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	// While the dismissal suppresses the action, another gateway records a
	// different outcome for it.
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'notebooks/%'")
	done := make(chan int, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/dismiss", `{}`).Code
	}()
	waiting(1)
	if _, _, err = gatewayOf(t, app).markOrganizationResult(job, 0, func(a *organizationAction, result *judgmentJobResult, _ bool) error {
		a.Status, result.Status = "skipped", "skipped"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	release()
	if code := <-done; code != http.StatusConflict {
		t.Fatal("a dismissal over a changed action answered", code)
	}
	if result, err := app.readJudgmentResult(job, 0); err != nil || result.Status != "skipped" {
		t.Fatal("the other gateway's outcome:", result.Status, err)
	}
}

// automaticReviewInFlight starts an automatic review of a changed a.md held
// in its first paid comparison until the test ends, and returns the app and
// the job.
func automaticReviewInFlight(t *testing.T) (*Service, string, chan struct{}) {
	t.Helper()
	handler, entered, release := blockFirstCall(compatibleReviewAnswer)
	app := reviewFixture(t, handler)
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/settings", `{"consistency":"automatic"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "edit")
	doc, _ := store.Read(ctx, "a.md", "")
	if _, err := store.Save(ctx, "a.md", []byte("# Workshop\nThe workshop opens at 10:00 on weekdays."), doc.Revision, "alice"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	app.scanJudgmentAutomatic(ctx, now)
	app.scanJudgmentAutomatic(ctx, now.Add(3*time.Minute))
	waitEntered(t, entered)
	// Released even when the test stops early, before the runner is waited for.
	t.Cleanup(func() { close(release) })
	return app, onlyJob(t, app), release
}

// An automatic job whose runner checkpoints between the purge reading the
// notebook for it and the purge stopping it, moving on within the notes the
// purge read, is queued to run again: a checkpoint changes nothing that
// decides its notes.
func TestJudgmentPurgeRequeuesAnAutomaticJobThatCheckpointedSince(t *testing.T) {
	app, id, _ := automaticReviewInFlight(t)
	ctx := context.Background()
	// A record listed before the job, whose redaction stands for the moment
	// the job's runner checkpoints, one comparison on.
	if err := app.judgmentState.records.Write("citations/"+strings.Repeat("0", 64)+".json", map[string]any{"project": "default"}); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	redact := func(raw []byte) ([]byte, bool, error) {
		once.Do(func() {
			job, err := app.judgmentState.readJob(id)
			if err != nil {
				t.Error(err)
				return
			}
			job.Work[job.Cursor].Verdict = "compatible"
			job.Cursor++
			if err = app.saveJudgmentJob(&job); err != nil {
				t.Error(err)
			}
		})
		return purgeRedaction(raw)
	}
	if _, err := app.RedactRecords(ctx, "default", redact, true); err != nil {
		t.Fatal(err)
	}
	if job, err := app.judgmentState.readJobState(id); err != nil || job.State != "queued" || job.Cursor != 1 {
		t.Fatal("an automatic job that checkpointed meanwhile:", job.State, job.Cursor, job.Message, err)
	}
}

// A record that is no job, among the notebook's, keeps no live automatic job
// whose notes the purge left as they were from being queued to run again.
func TestJudgmentPurgeRequeuesAnAutomaticJobBesideAnInvalidRecord(t *testing.T) {
	app, id, _ := automaticReviewInFlight(t)
	if err := app.judgmentState.records.Write("jobs/"+strings.Repeat("f", 64)+".json", map[string]any{"version": 3, "project": "default", "automatic": true, "state": "queued", "cancelled": false}); err != nil {
		t.Fatal(err)
	}
	app.RedactRecords(context.Background(), "default", purgeRedaction, true)
	if job, err := app.judgmentState.readJobState(id); err != nil || job.State != "queued" {
		t.Fatal("the automatic job beside an invalid record:", job.State, job.Message, err)
	}
}

// A live automatic job listed after more of the notebook's finished
// automatic jobs than one listing returns is read like any other, and queued
// to run again when its notes are as the purge left them.
func TestJudgmentPurgeRequeuesAnAutomaticJobListedAfterManyFinishedOnes(t *testing.T) {
	app, id, _ := automaticReviewInFlight(t)
	finished := syntheticJudgmentJob("completed")
	finished.Automatic, finished.UpdatedAt = true, chat.Now()
	names, bodies := []string{}, []string{}
	for i := range judgmentJobLimit + 1 {
		// Named before the live job, whose ID is a digest.
		finished.ID = fmt.Sprintf("%064x", i)
		raw, err := json.Marshal(finished)
		if err != nil {
			t.Fatal(err)
		}
		names, bodies = append(names, jobName(finished.ID)), append(bodies, string(raw))
	}
	if _, err := app.db.Pool.Exec(context.Background(), `INSERT INTO jev_records (org, name, body) SELECT $1, name, body::jsonb FROM unnest($2::text[], $3::text[]) AS stored(name, body)`, app.db.Org, names, bodies); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	if job, err := app.judgmentState.readJobState(id); err != nil || job.State != "queued" {
		t.Fatal("the automatic job listed after the finished ones:", job.State, job.Message, err)
	}
}

// Undo records the notes' organization baseline as soon as it has undone
// them, so a result it then cannot record leaves no automatic run to apply
// the action again.
func TestOrganizerUndoRecordsTheBaselineBeforeItsResult(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/organization", `{"enabled":true,"generation":0,"policy":{"tags":true,"vocabulary":["workshop"]}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	id := appliedMove(t, app, "undo-baseline")
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	// An earlier Undo recorded the intent; the result cannot be written now.
	account, _ := app.catalog.Account("alice")
	if _, _, err = app.markOrganizationResult(job, 0, func(a *organizationAction, _ *judgmentJobResult, _ bool) error {
		a.Undo = &workspace.OrganizationUndo{ID: job.ID + ":0", Action: *a.Request, Actor: job.AccountID, Executor: account.ID, Revision: a.Result.Revision}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	failJudgmentRecordWrites(t, app, "NEW.name LIKE 'results/%'")
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`); w.Code == 200 {
		t.Fatal("an Undo whose result could not be recorded answered", w.Code, w.Body.String())
	}
	store, _ := app.catalog.Access("alice", "default", "read")
	doc, err := store.Read(ctx, "a.md", "")
	if err != nil {
		t.Fatal("the Undo did not move the note back:", err)
	}
	settings, err := app.loadJudgmentNotebook("default")
	if err != nil || settings.Organization == nil || settings.Organization.Baseline["a.md"] != workspace.ContentHash(doc.Content) {
		t.Fatal("the undone note's baseline was not recorded", err)
	}
}

// The purge stops a job from what it read of the notebook before, so it
// reads none while it holds the job: it decides from the job alone, and
// fails a live automatic job it read nothing for, or one whose organization
// actions applied more since.
func TestJudgmentPurgeStopsAJobWithoutReadingTheNotebook(t *testing.T) {
	read, unread, advanced := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	sources := map[string]purgeSources{}
	jobs := map[string]judgmentJob{}
	for _, id := range []string{read, unread, advanced} {
		jobs[id] = judgmentJob{Version: 2, ID: id, Automatic: true, State: "running", CreatedAt: "then", Inventory: "inventory", UpdatedAt: "then", Notes: []judgmentJobNote{}, Work: []judgmentJobWork{{Kind: "consistency"}}}
	}
	sources[read] = sourcesOf(jobs[read], true)
	sources[advanced] = sourcesOf(jobs[advanced], true)
	later := jobs[read]
	later.UpdatedAt = "now"
	jobs[read] = later
	moved := jobs[advanced]
	moved.Organization = &organizationRun{Paths: map[string]string{}}
	moved.Advances = []organizationAdvance{{Kind: "move"}}
	jobs[advanced] = moved
	stop := purgeStop("fence", sources)
	for id, want := range map[string]string{read: "queued", unread: "failed", advanced: "failed"} {
		raw, err := json.Marshal(jobs[id])
		if err != nil {
			t.Fatal(err)
		}
		out, err := stop(jobName(id), raw, raw)
		var got judgmentJob
		if err != nil || !decide.DecodeStrict(out, &got) || got.State != want || got.Fence != "fence" {
			t.Fatalf("job %s: %s %v", id[:1], out, err)
		}
	}
}
