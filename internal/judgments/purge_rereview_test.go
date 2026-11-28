package judgments

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"forgetmenote/internal/decision"
	"forgetmenote/internal/pg/pgtest"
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
	if _, err = gatewayOf(t, app).markOrganizationResult(job, 0, func(a *organizationAction, result *judgmentJobResult) error {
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

// An automatic job that changed between the purge reading the notebook for
// it and the purge stopping it is failed rather than queued to run on what
// the purge read.
func TestJudgmentPurgeFailsAnAutomaticJobThatChangedSinceItsNotesWereRead(t *testing.T) {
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
	id := onlyJob(t, app)
	// A record listed before the job, whose redaction stands for the moment
	// the job changes: its runner checkpoints.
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
			job.UpdatedAt = "2026-01-02T03:04:05Z"
			if err = app.saveJudgmentJob(&job); err != nil {
				t.Error(err)
			}
		})
		return purgeRedaction(raw)
	}
	if _, err := app.RedactRecords(ctx, "default", redact, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	stoppedOn(t, app, id)
	if job, err := app.judgmentState.readJobState(id); err != nil || job.State != "failed" {
		t.Fatal("an automatic job that changed meanwhile:", job.State, job.Message, err)
	}
}

// A job a purge could neither redact nor delete, as when the database
// refuses every change of its records, is recorded in the notebook's fence,
// and a later pass, after the gateway restarts, deletes it unread.
func TestJudgmentPurgeDeletesWhatItLeftOnALaterPass(t *testing.T) {
	app := reviewFixture(t, compatibleReviewAnswer)
	saveWithPurgedText(t, app)
	ctx := context.Background()
	id := startReview(t, app, `{"kind":"consistency","operationId":"left-later"}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	trigger := "fail_left_" + strings.ReplaceAll(app.db.Org, "-", "_")
	for _, statement := range []string{
		"CREATE FUNCTION " + trigger + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected failure'; END $$",
		"CREATE TRIGGER " + trigger + " BEFORE INSERT OR UPDATE ON jev_records FOR EACH ROW WHEN (NEW.org = '" + app.db.Org + "' AND strpos(NEW.name, '" + id + "') > 0) EXECUTE FUNCTION " + trigger + "()",
		"CREATE TRIGGER " + trigger + "_delete BEFORE DELETE ON jev_records FOR EACH ROW WHEN (OLD.org = '" + app.db.Org + "' AND strpos(OLD.name, '" + id + "') > 0) EXECUTE FUNCTION " + trigger + "()",
	} {
		if _, err := app.db.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	restore := func() {
		app.db.Pool.Exec(context.Background(), "DROP TRIGGER IF EXISTS "+trigger+" ON jev_records; DROP TRIGGER IF EXISTS "+trigger+"_delete ON jev_records; DROP FUNCTION IF EXISTS "+trigger+"()")
	}
	t.Cleanup(restore)
	if _, err := app.RedactRecords(ctx, "default", purgeRedaction, true); err == nil || !strings.Contains(err.Error(), "deleted later") {
		t.Fatal("what the purge left is not reported:", err)
	}
	restore()
	reopened := reopen(t, app)
	if deleted, err := reopened.deletePurgeLeftovers(ctx); err != nil || deleted == 0 {
		t.Fatal("the later pass deleted", deleted, err)
	}
	if names := unpurgedRecords(t, reopened); len(names) != 0 {
		t.Fatal("the erased text is still in", names)
	}
	var fence judgmentPurgeFence
	if err := reopened.judgmentState.read(purgeFenceName("default"), &fence); err != nil || len(fence.Pending) != 0 {
		t.Fatal("the fence still names", fence.Pending, err)
	}
}

// The purge stops a job from what it read of the notebook before, so it
// reads none while it holds the job: it decides from the job alone, and
// fails a live automatic job it read nothing for.
func TestJudgmentPurgeStopsAJobWithoutReadingTheNotebook(t *testing.T) {
	read := strings.Repeat("a", 64)
	stop := purgeStop("fence", map[string]purgeSources{read: {left: true, updatedAt: "then"}})
	for id, want := range map[string]string{read: "queued", strings.Repeat("b", 64): "failed"} {
		job := judgmentJob{Version: 2, ID: id, Automatic: true, State: "running", UpdatedAt: "then", Notes: []judgmentJobNote{}, Work: []judgmentJobWork{{Kind: "consistency"}}}
		raw, err := json.Marshal(job)
		if err != nil {
			t.Fatal(err)
		}
		out, err := stop(jobName(id), raw, raw)
		var got judgmentJob
		if err != nil || !decision.DecodeRecord(out, &got) || got.State != want || got.Fence != "fence" {
			t.Fatalf("job %s: %s %v", id, out, err)
		}
	}
}
