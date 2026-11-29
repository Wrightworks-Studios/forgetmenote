package judgments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"forgetmenote/internal/chat"
	"forgetmenote/internal/workspace"
)

// An Undo a purge overtakes after its notes commit records only that the
// action is undone: not the Trash-link summary or the revision it held from
// before the purge, which the purge may have erased, and answers without
// that revision.
func TestOrganizerUndoAPurgeOvertakesRecordsOnlyItsStatus(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/organization", `{"enabled":true,"generation":0,"policy":{"tags":true,"vocabulary":["workshop"]}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	store, _ := app.catalog.Access("alice", "default", "owner")
	for path, content := range map[string]string{"dest/index.md": "# Workshops\nWorkshop planning.\n", "linker.md": "# Linker\n[A](a.md)\n"} {
		if _, err := store.Save(ctx, path, []byte(content), "", "alice"); err != nil {
			t.Fatal(err)
		}
	}
	status, err := store.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	trashed, err := store.TrashNotes(ctx, []string{"linker.md"}, status.Revision, "alice")
	if err != nil || len(trashed.Entries) != 1 {
		t.Fatal(trashed, err)
	}
	linker := trashed.Entries[0].Path
	id := organizerStart(t, app, `{"kind":"organize","operationId":"undo-overtaken","organization":{"mode":"apply","scope":"selected","paths":["a.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	// The Undo has moved the note back and records its baseline when the purge
	// erases the Trash note's path from the run's records.
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'notebooks/%' AND NEW.body->'organization'->'baseline' ? 'a.md'")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`)
	}()
	waiting(1)
	erase := func(raw []byte) ([]byte, bool, error) {
		if !strings.Contains(string(raw), linker) {
			return raw, false, nil
		}
		return []byte(strings.ReplaceAll(string(raw), linker, "[purged]")), true, nil
	}
	if _, err = app.RedactRecords(ctx, "default", erase, true); err != nil {
		t.Fatal(err)
	}
	release()
	w := <-done
	var answer struct {
		Outcomes []map[string]any `json:"outcomes"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &answer); w.Code != 200 || err != nil || len(answer.Outcomes) != 1 {
		t.Fatal("the overtaken Undo answered", w.Code, w.Body.String())
	}
	if revision, ok := answer.Outcomes[0]["revision"]; ok {
		t.Fatalf("the overtaken Undo answered the revision %v from before the purge: %s", revision, w.Body.String())
	}
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	result, err := app.readJudgmentResult(job, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	a, _ := actionFromResult(result)
	if result.Status != "undone" || strings.Contains(string(raw), linker) || a.UndoRevision != "" {
		t.Fatalf("the overtaken Undo recorded %s, revision %q: %s", result.Status, a.UndoRevision, raw)
	}
}

// An automatic review a purge failed, its notes as they were, keeps no later
// automatic check from starting a new review of the same notes.
func TestJudgmentAutomaticReviewAPurgeFailedIsNotRepeated(t *testing.T) {
	handler, entered, release := blockFirstCall(compatibleReviewAnswer)
	app := reviewFixture(t, handler)
	var once0 sync.Once
	free := func() { once0.Do(func() { close(release) }) }
	t.Cleanup(free)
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
	first := onlyJob(t, app)
	// The purge's reading of the notebook misses the job: it changes, as
	// nothing but a fresh job would, before the purge holds it.
	if err := app.judgmentState.records.Write("citations/"+strings.Repeat("0", 64)+".json", map[string]any{"project": "default"}); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	redact := func(raw []byte) ([]byte, bool, error) {
		once.Do(func() {
			var stored judgmentJob
			if err := app.judgmentState.read(jobName(first), &stored); err != nil {
				t.Error(err)
				return
			}
			stored.CreatedAt = "2026-01-02T03:04:05Z"
			if err := app.judgmentState.write(jobName(first), stored); err != nil {
				t.Error(err)
			}
		})
		return purgeRedaction(raw)
	}
	if _, err := app.RedactRecords(ctx, "default", redact, true); err != nil {
		t.Fatal(err)
	}
	if job, err := app.judgmentState.readJobState(first); err != nil || job.State != "failed" {
		t.Fatal("the job the purge's reading missed:", job.State, err)
	}
	free()
	stoppedOn(t, app, first)
	app.scanJudgmentAutomatic(ctx, now.Add(4*time.Minute))
	ids := jobIDs(t, app)
	if len(ids) != 2 {
		t.Fatal("no new automatic review after the purge:", ids)
	}
	for _, id := range ids {
		if id != first {
			if job := waitReview(t, app, id); job["state"] != "completed" {
				t.Fatal("the new automatic review:", job["state"], job["message"])
			}
		}
	}
}

// Continue on a review a purge stopped, while its runner here is still
// finishing its paid call, answers with the review queued.
func TestJudgmentContinueAfterAPurgeAnswersQueued(t *testing.T) {
	handler, entered, release := blockFirstCall(compatibleReviewAnswer)
	app := reviewFixture(t, handler)
	t.Cleanup(func() { close(release) })
	id := startReview(t, app, `{"kind":"consistency","operationId":"continue-answer"}`)
	waitEntered(t, entered)
	if _, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`)
	var job map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job["state"] != "queued" {
		t.Fatal("Continue answered", w.Code, w.Body.String())
	}
}

// An Undo whose last check of its run fails for another reason than a purge
// fails rather than skip what it suppresses.
func TestOrganizerUndoFailsWhenItCannotReadItsRunAgain(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	id := appliedMove(t, app, "undo-unreadable")
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'results/%' AND NEW.body->'result'->>'status' = 'undone'")
	done := make(chan int, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`).Code
	}()
	waiting(1)
	// The run's record becomes unreadable before Undo checks it again.
	if _, err := app.db.Pool.Exec(ctx, `UPDATE jev_records SET body = '{"version": 3}' WHERE org = $1 AND name = $2`, app.db.Org, jobName(id)); err != nil {
		t.Fatal(err)
	}
	release()
	if code := <-done; code == 200 {
		t.Fatal("an Undo that could not read its run again answered", code)
	}
	_ = workspace.ErrConflict
}

// Undo or dismissal marking an action whose run or result record is gone
// meanwhile answers that it is not found, not a storage failure.
func TestOrganizerMarkingAnActionWhoseRecordIsGoneAnswersNotFound(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	id := appliedMove(t, app, "mark-removed")
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	mark := func(*organizationAction, *judgmentJobResult, bool) error { return nil }
	for _, name := range []string{resultName(id, 0), jobName(id)} {
		if _, err = app.db.Pool.Exec(context.Background(), `DELETE FROM jev_records WHERE org = $1 AND name = $2`, app.db.Org, name); err != nil {
			t.Fatal(err)
		}
		if _, _, err = app.markOrganizationResult(job, 0, mark); !errors.Is(err, chat.ErrNotFound) {
			t.Fatalf("marking with %s gone: %v", name, err)
		}
	}
}
