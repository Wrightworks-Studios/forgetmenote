package judgments

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"forgetmenote/internal/workspace"
)

// purgeNotes erases text from path in alice's notebook, every version of it,
// as a purge rewrites the notebook's history before it redacts the judgment
// records.
func purgeNotes(t *testing.T, app *Service, path, text string) {
	t.Helper()
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	plan, err := store.PreparePurge(ctx, workspace.PurgeScope{Kind: workspace.PurgeText, Text: text, Paths: []string{path}}, nil)
	if err != nil || plan.Blocked != "" {
		t.Fatal("the purge plan:", plan.Blocked, err)
	}
	if _, err = store.ExecutePurge(ctx, plan, plan.Confirmation, "alice", "a synthetic leak", nil); err != nil {
		t.Fatal(err)
	}
}

// jobIDs lists the stored jobs.
func jobIDs(t *testing.T, app *Service) []string {
	t.Helper()
	app.judgmentState.mu.Lock()
	defer app.judgmentState.mu.Unlock()
	ids, err := app.judgmentState.jobIDs()
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// An Undo whose notes a purge rewrites after the Undo read its run, and
// before it commits, changes no note: the notebook refuses it.
func TestOrganizerUndoRefusesNotesAPurgeRewroteMeanwhile(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(ctx, "dest/index.md", []byte("# Workshops\nWorkshop planning.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	id := organizerStart(t, app, `{"kind":"organize","operationId":"undo-rewrite","organization":{"mode":"apply","scope":"selected","paths":["a.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	if _, err := store.Save(ctx, "c.md", []byte("# Keys\nThe "+purgedText+" opens it.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	// The Undo has read the run and records its intent while the purge
	// rewrites the notebook; the purge redacts the judgment records after.
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'results/%'")
	done := make(chan int, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`).Code
	}()
	waiting(1)
	purgeNotes(t, app, "c.md", purgedText)
	release()
	<-done
	if _, err := store.Read(ctx, "dest/a.md", ""); err != nil {
		t.Fatal("an Undo the purge met moved the note back:", err)
	}
	if _, err := app.RedactRecords(ctx, "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := app.readJudgmentResult(job, 0); err != nil || result.Status != "applied" {
		t.Fatal("the action after the refused Undo:", result.Status, err)
	}
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`); w.Code != 200 || strings.Contains(w.Body.String(), `"error"`) {
		t.Fatal("Undo after the purge:", w.Code, w.Body.String())
	}
	if _, err := store.Read(ctx, "a.md", ""); err != nil {
		t.Fatal("Undo after the purge did not move the note back:", err)
	}
}

// An Undo of a run whose fence a purge moves while it works answers a
// conflict before it changes anything more, after recording what it did.
func TestOrganizerUndoStopsWithAConflictWhenAPurgeMovesTheRun(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(ctx, "dest/index.md", []byte("# Workshops\nWorkshop planning.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	id := organizerStart(t, app, `{"kind":"organize","operationId":"undo-conflict","organization":{"mode":"apply","scope":"selected","paths":["a.md","b.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	// An earlier Undo recorded the later action's intent.
	account, _ := app.catalog.Account("alice")
	if _, _, err = app.markOrganizationResult(job, 1, func(a *organizationAction, _ *judgmentJobResult, _ bool) error {
		a.Undo = &workspace.OrganizationUndo{ID: job.ID + ":1", Action: *a.Request, Actor: job.AccountID, Executor: account.ID, Revision: a.Result.Revision}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Undo starts with the later action; the purge moves the run's fence while
	// Undo suppresses it.
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'notebooks/%'")
	done := make(chan int, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`).Code
	}()
	waiting(1)
	if _, err = app.RedactRecords(ctx, "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	release()
	if code := <-done; code != http.StatusConflict {
		t.Fatal("an Undo the purge met answered", code)
	}
	if job, err = app.judgmentState.readJob(id); err != nil {
		t.Fatal(err)
	}
	for index, path := range map[int]string{0: "dest/a.md", 1: "dest/b.md"} {
		result, err := app.readJudgmentResult(job, index)
		if err != nil {
			t.Fatal(err)
		}
		_, missing := store.Read(ctx, path, "")
		if (missing != nil) != (result.Status == "undone") {
			t.Fatalf("%s: moved back=%v, its action %s", path, missing != nil, result.Status)
		}
	}
}

// A job that two purges stopped carries the first purge's message once.
func TestJudgmentPurgeAgainKeepsOneMessage(t *testing.T) {
	handler, entered, release := blockFirstCall(compatibleReviewAnswer)
	app := reviewFixture(t, handler)
	id := startReview(t, app, `{"kind":"consistency","operationId":"two-purges"}`)
	waitEntered(t, entered)
	for range 2 {
		if _, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	job := waitReview(t, app, id)
	if job["state"] != "paused" || job["message"] != judgmentPurgeMessage {
		t.Fatalf("after two purges: %v %q", job["state"], job["message"])
	}
}

// An automatic review whose notes a purge changed is not run again, which
// could only pause: it fails, and the next automatic check starts a new one
// from the notebook as the purge left it.
func TestJudgmentPurgeOfAnAutomaticReviewsNotesStartsANewOne(t *testing.T) {
	handler, entered, release := blockFirstCall(compatibleReviewAnswer)
	app := reviewFixture(t, handler)
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/settings", `{"consistency":"automatic"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "edit")
	doc, _ := store.Read(ctx, "a.md", "")
	if _, err := store.Save(ctx, "a.md", []byte("# Workshop\nThe workshop opens at 10:00 on weekdays. The "+purgedText+" opens it."), doc.Revision, "alice"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	app.scanJudgmentAutomatic(ctx, now)
	app.scanJudgmentAutomatic(ctx, now.Add(3*time.Minute))
	waitEntered(t, entered)
	first := onlyJob(t, app)
	purgeNotes(t, app, "a.md", purgedText)
	if _, err := app.RedactRecords(ctx, "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	stoppedOn(t, app, first)
	// The job's view says its sources changed; the job itself has failed.
	if job, err := app.judgmentState.readJobState(first); err != nil || job.State != "failed" {
		t.Fatal("the automatic review whose notes the purge changed:", job.State, job.Message, err)
	}
	app.scanJudgmentAutomatic(ctx, now.Add(4*time.Minute))
	app.scanJudgmentAutomatic(ctx, now.Add(7*time.Minute))
	ids := jobIDs(t, app)
	if len(ids) != 2 {
		t.Fatal("no new automatic review:", ids)
	}
	for _, id := range ids {
		if id != first {
			if job := waitReview(t, app, id); job["state"] != "completed" {
				t.Fatal("the new automatic review:", job["state"], job["message"])
			}
		}
	}
}

// An automatic organization run whose notes a purge changed fails, so it
// keeps no later automatic run from starting from the purged notebook.
func TestJudgmentPurgeOfAnAutomaticOrganizationRunsNotesStartsANewOne(t *testing.T) {
	handler, entered, release := blockFirstCall(syntheticOrganizationAnswer)
	app := reviewFixture(t, handler)
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/organization", `{"enabled":true,"generation":0,"policy":{"tags":true,"vocabulary":["workshop"]}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	doc, _ := store.Read(ctx, "a.md", "")
	if _, err := store.Save(ctx, "a.md", append(doc.Content, []byte("\nThe "+purgedText+" opens it.\n")...), doc.Revision, "alice"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	app.scanOrganizationAutomatic(ctx, now)
	app.scanOrganizationAutomatic(ctx, now.Add(3*time.Minute))
	waitEntered(t, entered)
	first := onlyJob(t, app)
	purgeNotes(t, app, "a.md", purgedText)
	if _, err := app.RedactRecords(ctx, "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	stoppedOn(t, app, first)
	if job, err := app.judgmentState.readJobState(first); err != nil || job.State != "failed" {
		t.Fatal("the automatic run whose notes the purge changed:", job.State, job.Message, err)
	}
	app.scanOrganizationAutomatic(ctx, now.Add(6*time.Minute))
	app.scanOrganizationAutomatic(ctx, now.Add(9*time.Minute))
	ids := jobIDs(t, app)
	if len(ids) != 2 {
		t.Fatal("no new automatic run:", ids)
	}
	for _, id := range ids {
		if id != first {
			if job := waitReview(t, app, id); job["state"] != "completed" {
				t.Fatal("the new automatic run:", job["state"], job["message"])
			}
		}
	}
}
