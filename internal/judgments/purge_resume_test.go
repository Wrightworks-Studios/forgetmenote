package judgments

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockFirstCall answers with answer, holding the first call until release
// closes and closing entered when it arrives.
func blockFirstCall(answer http.HandlerFunc) (handler http.HandlerFunc, entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	return func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		answer(w, r)
	}, entered, release
}

func waitEntered(t *testing.T, entered chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no paid call began")
	}
}

// onlyJob returns the one stored job.
func onlyJob(t *testing.T, app *Service) string {
	t.Helper()
	app.judgmentState.mu.Lock()
	ids, err := app.judgmentState.jobIDs()
	app.judgmentState.mu.Unlock()
	if err != nil || len(ids) != 1 {
		t.Fatal("stored jobs:", ids, err)
	}
	return ids[0]
}

// An automatic review a purge interrupts runs again by itself, so the
// notebook's automatic checks go on from the notebook as the purge left it.
func TestJudgmentPurgeRequeuesAnAutomaticReview(t *testing.T) {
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
	if _, err := app.RedactRecords(ctx, "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal("the automatic review after the purge:", job["state"], job["message"])
	}
	app.scanJudgmentAutomatic(ctx, now.Add(4*time.Minute))
	settings, err := app.loadJudgmentNotebook("default")
	snapshot, _ := store.SnapshotScoped(ctx, "", judgmentActiveScope())
	if err != nil || len(snapshot.Files) == 0 {
		t.Fatal(err)
	}
	for _, file := range snapshot.Files {
		if settings.Baseline[file.Path] != file.Hash {
			t.Fatalf("the automatic baseline did not move on: %s", file.Path)
		}
	}
}

// An automatic organization run a purge interrupts runs again by itself, so
// it neither stays stopped nor keeps later automatic runs from starting.
func TestJudgmentPurgeRequeuesAnAutomaticOrganizationRun(t *testing.T) {
	handler, entered, release := blockFirstCall(syntheticOrganizationAnswer)
	app := reviewFixture(t, handler)
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/organization", `{"enabled":true,"generation":0,"policy":{"tags":true,"vocabulary":["workshop"]}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	change := func(path string) {
		doc, _ := store.Read(ctx, path, "")
		if _, err := store.Save(ctx, path, append(doc.Content, []byte("\nChanged.\n")...), doc.Revision, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	change("a.md")
	now := time.Now()
	app.scanOrganizationAutomatic(ctx, now)
	app.scanOrganizationAutomatic(ctx, now.Add(3*time.Minute))
	waitEntered(t, entered)
	id := onlyJob(t, app)
	if _, err := app.RedactRecords(ctx, "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal("the automatic run after the purge:", job["state"], job["message"])
	}
	change("b.md")
	app.scanOrganizationAutomatic(ctx, now.Add(6*time.Minute))
	app.scanOrganizationAutomatic(ctx, now.Add(9*time.Minute))
	app.judgmentState.mu.Lock()
	ids, err := app.judgmentState.jobIDs()
	app.judgmentState.mu.Unlock()
	if err != nil || len(ids) != 2 {
		t.Fatal("no later automatic run started:", ids, err)
	}
	for _, other := range ids {
		if job := waitReview(t, app, other); job["state"] != "completed" {
			t.Fatal(job["state"], job["message"])
		}
	}
}

// A purge leaves the message of a job that was already paused, which may say
// how to recover it, and adds that the purge ran.
func TestJudgmentPurgeKeepsAPausedJobsMessage(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			http.Error(w, "synthetic outage", 503)
			return
		}
		compatibleReviewAnswer(w, r)
	})
	id := startReview(t, app, `{"kind":"consistency","operationId":"paused-message"}`)
	paused := waitReview(t, app, id)
	before := paused["message"].(string)
	if paused["state"] != "paused" || before == "" {
		t.Fatal(paused["state"], before)
	}
	if _, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	after := waitReview(t, app, id)
	if after["state"] != "paused" || !strings.Contains(after["message"].(string), before) || !strings.Contains(after["message"].(string), "purge") {
		t.Fatalf("the paused job's message %q became %q", before, after["message"])
	}
}

// A job prepared after the purge moved the notebook's fence, but listed with
// the notebook's records, is left as it is: its runner read the notebook as
// the purge left it and goes on.
func TestJudgmentPurgeLeavesAJobPreparedAfterItsFence(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			http.Error(w, "synthetic outage", 503)
			return
		}
		compatibleReviewAnswer(w, r)
	})
	id := startReview(t, app, `{"kind":"consistency","operationId":"after-fence"}`)
	if job := waitReview(t, app, id); job["state"] != "paused" {
		t.Fatal(job["state"], job["message"])
	}
	// A record listed before the job, whose redaction is the moment the job
	// stands for one prepared, and queued, under the purge's new fence.
	if err := app.judgmentState.records.Write("citations/"+strings.Repeat("0", 64)+".json", map[string]any{"project": "default"}); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	redact := func(raw []byte) ([]byte, bool, error) {
		once.Do(func() {
			var fence judgmentPurgeFence
			var job judgmentJob
			if err := app.judgmentState.read(purgeFenceName("default"), &fence); err != nil {
				t.Error(err)
				return
			}
			if err := app.judgmentState.read(jobName(id), &job); err != nil {
				t.Error(err)
				return
			}
			job.Fence, job.State, job.Message = fence.Fence, "queued", "Queued after the purge."
			if err := app.judgmentState.write(jobName(id), job); err != nil {
				t.Error(err)
			}
		})
		return purgeRedaction(raw)
	}
	if _, err := app.RedactRecords(context.Background(), "default", redact, true); err != nil {
		t.Fatal(err)
	}
	job, err := app.judgmentState.readJobState(id)
	if err != nil || job.State != "queued" || job.Message != "Queued after the purge." {
		t.Fatal("the purge stopped a job prepared after its fence:", job.State, job.Message, err)
	}
}

// Continue on a review a purge stopped while its runner on this gateway is
// still waiting for its paid call runs the review once that runner leaves.
func TestJudgmentContinueAfterAPurgeWaitsForTheStoppedRunner(t *testing.T) {
	handler, entered, release := blockFirstCall(compatibleReviewAnswer)
	app := reviewFixture(t, handler)
	id := startReview(t, app, `{"kind":"consistency","operationId":"continue-stopped"}`)
	waitEntered(t, entered)
	if _, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	if !app.judgmentState.running()[id] {
		t.Fatal("the stopped runner left before Continue")
	}
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	close(release)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal("Continue during the stopped run:", job["state"], job["message"])
	}
}

// An Undo of an applied organization action that a purge of the notebook
// meets, between reading the run and recording what it did, records the
// notes as they are: undone with the action marked undone, or neither.
func TestOrganizerUndoAcrossAPurgeRecordsWhatItDid(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(ctx, "dest/index.md", []byte("# Workshops\nWorkshop planning.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	id := organizerStart(t, app, `{"kind":"organize","operationId":"undo-purge","organization":{"mode":"apply","scope":"selected","paths":["a.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	consistent := func(when string) {
		t.Helper()
		_, moved := store.Read(ctx, "dest/a.md", "")
		job, err := app.judgmentState.readJob(id)
		if err != nil {
			t.Fatal(err)
		}
		result, err := app.readJudgmentResult(job, 0)
		if err != nil {
			t.Fatal(when, "the action's result:", err)
		}
		if undone := os.IsNotExist(moved) || moved != nil; undone != (result.Status == "undone") {
			t.Fatalf("%s: the note was undone=%v but its action is %s", when, undone, result.Status)
		}
	}
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'results/%'")
	done := make(chan int, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`).Code
	}()
	waiting(1)
	purged := purgeBehind(t, app, waiting, 2)
	release()
	if err := purged(); err != nil {
		t.Fatal(err)
	}
	<-done
	consistent("after an Undo the purge met")
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/undo", `{}`); w.Code != 200 || strings.Contains(w.Body.String(), `"error"`) {
		t.Fatal("Undo again:", w.Code, w.Body.String())
	}
	consistent("after Undo again")
	if _, err := store.Read(ctx, "a.md", ""); err != nil {
		t.Fatal("the note was not moved back:", err)
	}
}

// A dismissal that a purge of the notebook meets after it suppressed the
// action records the action dismissed, as it suppressed it.
func TestOrganizerDismissAcrossAPurgeRecordsWhatItDid(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(ctx, "dest/index.md", []byte("# Workshops\nWorkshop planning.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	id := organizerStart(t, app, `{"kind":"organize","operationId":"dismiss-purge","organization":{"mode":"preview","scope":"selected","paths":["a.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'notebooks/%'")
	done := make(chan int, 1)
	go func() {
		done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/organization/dismiss", `{}`).Code
	}()
	waiting(1)
	if err := purgeBehind(t, app, waiting, 2)(); err != nil {
		t.Fatal(err)
	}
	release()
	code := <-done
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	result, err := app.readJudgmentResult(job, 0)
	if err != nil {
		t.Fatal(err)
	}
	var details organizationAction
	raw, _ := json.Marshal(result.Details)
	json.Unmarshal(raw, &details)
	settings, err := app.loadJudgmentNotebook("default")
	if err != nil {
		t.Fatal(err)
	}
	suppressed := settings.Organization != nil && settings.Organization.Suppressed[details.Key] != ""
	if suppressed != (result.Status == "dismissed") {
		t.Fatalf("the action is %s with its key suppressed=%v (dismissal answered %d)", result.Status, suppressed, code)
	}
}
