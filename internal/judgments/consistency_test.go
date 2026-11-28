package judgments

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"forgetmenote/internal/catalog"
)

// setConsistency sets a notebook's consistency mode as user.
func setConsistency(t *testing.T, app *Service, user, notebook, mode string) map[string]any {
	t.Helper()
	w := proxyCall(app, user, "POST", "/p/"+notebook+"/api/judgments/settings", `{"consistency":"`+mode+`"}`)
	if w.Code != 200 {
		t.Fatalf("set %s consistency to %s: %d %s", notebook, mode, w.Code, w.Body.String())
	}
	var value map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

// consistencyOf is a notebook's consistency mode as its settings route shows it.
func consistencyOf(t *testing.T, app *Service, user, notebook string) map[string]any {
	t.Helper()
	w := proxyCall(app, user, "GET", "/p/"+notebook+"/api/judgments/settings", "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var value map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func modeOf(value map[string]any) any {
	settings, _ := value["settings"].(map[string]any)
	return settings["consistency"]
}

// previewConsistency is the number of comparisons a consistency check of the
// default notebook would make.
func previewConsistency(t *testing.T, app *Service) int {
	t.Helper()
	w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/preview", `{"kind":"consistency"}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var value struct {
		Total *int `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil || value.Total == nil {
		t.Fatalf("preview without a total: %s", w.Body.String())
	}
	return *value.Total
}

func jobCount(t *testing.T, app *Service) int {
	t.Helper()
	ids, err := app.JobIDs()
	if err != nil {
		t.Fatal(err)
	}
	return len(ids)
}

// schedulerPass runs at what one pass of the scheduler duty runs: the
// instance's policy sync, job maintenance, the queue and the automatic scan.
func schedulerPass(t *testing.T, app *Service, at time.Time) {
	t.Helper()
	ctx := context.Background()
	app.hooks.SyncInstanceAI(ctx)
	app.maintainJudgmentJobs(at)
	app.launchNextJudgmentJob()
	app.scanJudgmentAutomatic(ctx, at)
}

// storedJudgment is a job as stored, read without presentation.
func storedJudgment(t *testing.T, app *Service, id string) judgmentJob {
	t.Helper()
	app.judgmentState.mu.Lock()
	defer app.judgmentState.mu.Unlock()
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func editNote(t *testing.T, app *Service, notebook, path, text string) {
	t.Helper()
	store, err := app.catalog.Access(catalog.Bootstrap, notebook, "edit")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := store.Read(context.Background(), path, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Save(context.Background(), doc.Path, []byte(text), doc.Revision, "alice"); err != nil {
		t.Fatal(err)
	}
}

// A notebook checks nothing until it is given a mode: no start, preview,
// automatic scan or caller reaches the judge.
func TestConsistencyChecksStartOffInEveryNotebook(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); syntheticReviewAnswer(w, r) })
	if err := app.catalog.Create(catalog.Bootstrap, "fresh", "Fresh"); err != nil {
		t.Fatal(err)
	}
	if err := app.catalog.Member(catalog.Bootstrap, "fresh", "alice", "owner"); err != nil {
		t.Fatal(err)
	}
	store, _ := app.catalog.Access("alice", "fresh", "edit")
	for path, text := range map[string]string{"a.md": "# Workshop\nThe workshop opens at 09:00 on weekdays.", "b.md": "# Workshop\nThe workshop opens at 11:00 on weekdays."} {
		if _, err := store.Save(context.Background(), path, []byte(text), "", "alice"); err != nil {
			t.Fatal(err)
		}
	}
	settings := consistencyOf(t, app, "alice", "fresh")
	if modeOf(settings) != "off" || settings["canManage"] != true {
		t.Fatalf("a new notebook's consistency settings: %v", settings)
	}
	for _, path := range []string{"/p/fresh/api/judgments/jobs", "/p/fresh/api/judgments/jobs/preview"} {
		w := proxyCall(app, "alice", "POST", path, `{"kind":"consistency","operationId":"off"}`)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "consistency_off") {
			t.Fatalf("POST %s with consistency off: %d %s", path, w.Code, w.Body.String())
		}
	}
	if _, err := app.CreateJob(context.Background(), "alice", "fresh", JobInput{Kind: "consistency", OperationID: "automatic-off"}, true, map[string]bool{"a.md": true}, nil); err == nil {
		t.Fatal("an automatic check started in a notebook with consistency off")
	}
	editNote(t, app, "fresh", "a.md", "# Workshop\nThe workshop opens at 10:00 on weekdays.")
	now := time.Now()
	app.scanJudgmentAutomatic(context.Background(), now)
	app.scanJudgmentAutomatic(context.Background(), now.Add(3*time.Minute))
	if n := jobCount(t, app); n != 0 || calls.Load() != 0 {
		t.Fatalf("consistency off made %d jobs and %d calls", n, calls.Load())
	}
	// Other reviews are not consistency checks.
	if w := proxyCall(app, "alice", "POST", "/p/fresh/api/judgments/jobs/preview", `{"kind":"organization","sources":[{"path":"a.md"}]}`); w.Code != 200 {
		t.Fatalf("an organization preview in a notebook with consistency off: %d %s", w.Code, w.Body.String())
	}
	if w := proxyCall(app, "bob", "POST", "/p/fresh/api/judgments/settings", `{"consistency":"manual"}`); w.Code == 200 {
		t.Fatal("a reader set the consistency mode")
	}
	if w := proxyCall(app, "alice", "POST", "/p/fresh/api/judgments/settings", `{"consistency":"sometimes"}`); w.Code != 400 {
		t.Fatalf("an unknown mode: %d %s", w.Code, w.Body.String())
	}
}

// Manual checks run only when asked. The comparison count a person confirms
// comes from the job's own preparation, buys nothing and records no usage,
// and a run whose work no longer matches the confirmed count is refused.
func TestManualConsistencyCountsComparisonsBeforeAnyPaidCall(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); syntheticReviewAnswer(w, r) })
	if settings := setConsistency(t, app, "alice", "default", "manual"); modeOf(settings) != "manual" {
		t.Fatalf("manual mode not saved: %v", settings)
	}
	editNote(t, app, "default", "a.md", "# Workshop\nThe workshop opens at 10:00 on weekdays.")
	now := time.Now()
	app.scanJudgmentAutomatic(context.Background(), now)
	app.scanJudgmentAutomatic(context.Background(), now.Add(3*time.Minute))
	if n := jobCount(t, app); n != 0 || calls.Load() != 0 {
		t.Fatalf("manual consistency checked a change by itself: %d jobs, %d calls", n, calls.Load())
	}
	total := previewConsistency(t, app)
	records, err := usageLedger(t, app).Records()
	if err != nil {
		t.Fatal(err)
	}
	if total < 1 || calls.Load() != 0 || len(records) != 0 || jobCount(t, app) != 0 {
		t.Fatalf("preview: total=%d calls=%d usage=%d jobs=%d", total, calls.Load(), len(records), jobCount(t, app))
	}
	w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs", fmt.Sprintf(`{"kind":"consistency","operationId":"stale","expectedWork":%d}`, total+1))
	if w.Code != http.StatusConflict || jobCount(t, app) != 0 || calls.Load() != 0 {
		t.Fatalf("a run that no longer matches its confirmed count: %d %s", w.Code, w.Body.String())
	}
	id := startReview(t, app, fmt.Sprintf(`{"kind":"consistency","operationId":"confirmed","expectedWork":%d}`, total))
	job := waitReview(t, app, id)
	if job["state"] != "completed" || job["total"] != float64(total) || calls.Load() != int32(total) {
		t.Fatalf("confirmed run: %v with %d calls for %d comparisons", job, calls.Load(), total)
	}
}

// Turning consistency off stops a check at its next comparison and refuses
// Continue; what it found stays readable.
func TestConsistencyOffRefusesContinueAndKeepsResults(t *testing.T) {
	var calls atomic.Int32
	var outage atomic.Bool
	outage.Store(true)
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		// The provider fails the comparison of the later opening hours alone.
		if outage.Load() && strings.Contains(string(raw), "11:00") && !strings.Contains(string(raw), "09:00") {
			http.Error(w, "synthetic outage", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		syntheticReviewAnswer(w, r)
	})
	setConsistency(t, app, "alice", "default", "manual")
	id := startReview(t, app, `{"kind":"consistency","operationId":"interrupted"}`)
	paused := waitReview(t, app, id)
	examined, _ := paused["examined"].(float64)
	if paused["state"] != "paused" || examined < 1 || examined >= paused["total"].(float64) {
		t.Fatalf("the outage did not pause the check partway: %v", paused)
	}
	setConsistency(t, app, "alice", "default", "off")
	before := calls.Load()
	w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "consistency_off") {
		t.Fatalf("Continue with consistency off: %d %s", w.Code, w.Body.String())
	}
	job := waitReview(t, app, id)
	if calls.Load() != before || job["state"] != "paused" || len(job["results"].([]any)) != int(examined) {
		t.Fatalf("the check with consistency off: %v after %d calls", job, calls.Load()-before)
	}
	setConsistency(t, app, "alice", "default", "manual")
	outage.Store(false)
	if w = proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if job = waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job)
	}
}

// An automatic check queued before automatic checks were turned off can never
// be admitted again: the next scheduler pass cancels it with the reason, so
// retention can remove it, and it never runs, even after automatic checks are
// turned on again with a new baseline.
func TestAutomaticConsistencyQueuedBeforeItWasTurnedOffIsCancelled(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); syntheticReviewAnswer(w, r) })
	setConsistency(t, app, "alice", "default", "automatic")
	editNote(t, app, "default", "a.md", "# Workshop\nThe workshop opens at 10:00 on weekdays.")
	id, err := app.CreateJob(context.Background(), "alice", "default", JobInput{Kind: "consistency", OperationID: "automatic-earlier"}, true, map[string]bool{"a.md": true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i, mode := range []string{"off", "manual", "automatic"} {
		setConsistency(t, app, "alice", "default", mode)
		schedulerPass(t, app, now.Add(time.Duration(i)*time.Minute))
		time.Sleep(200 * time.Millisecond)
		stored := storedJudgment(t, app, id)
		if stored.State != "cancelled" || !stored.Cancelled || !strings.Contains(stored.Message, "does not run") || calls.Load() != 0 {
			t.Fatalf("with consistency %s the earlier automatic check is stored %s (%q) after %d calls", mode, stored.State, stored.Message, calls.Load())
		}
		if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != http.StatusConflict {
			t.Fatalf("Continue with consistency %s: %d %s", mode, w.Code, w.Body.String())
		}
	}
	if removed, err := app.pruneJudgmentJobs(now.Add(31 * 24 * time.Hour)); err != nil || removed != 1 {
		t.Fatalf("retention removed %d settled checks: %v", removed, err)
	}
}

// A person's check queued in a notebook whose consistency is then turned off
// is paused with the reason at the next scheduler pass, without a call, and
// Continue resumes it once the notebook is checked manually again.
func TestManualConsistencyQueuedWhenTurnedOffWaitsPaused(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); syntheticReviewAnswer(w, r) })
	id, err := app.CreateJob(context.Background(), "alice", "default", JobInput{Kind: "consistency", OperationID: "queued-manual"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	setConsistency(t, app, "alice", "default", "off")
	schedulerPass(t, app, time.Now())
	time.Sleep(200 * time.Millisecond)
	stored := storedJudgment(t, app, id)
	if stored.State != "paused" || stored.Cancelled || !strings.Contains(stored.Message, "does not run") || calls.Load() != 0 {
		t.Fatalf("the queued check in a notebook turned off is stored %s (%q) after %d calls", stored.State, stored.Message, calls.Load())
	}
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("Continue with consistency off: %d %s", w.Code, w.Body.String())
	}
	setConsistency(t, app, "alice", "default", "manual")
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatalf("Continue once manual again: %d %s", w.Code, w.Body.String())
	}
	if job := waitReview(t, app, id); job["state"] != "completed" || calls.Load() == 0 {
		t.Fatalf("the resumed check: %v after %d calls", job, calls.Load())
	}
}

// Checks the mode refuses leave the queue, so a check it admits still launches
// when more than judgmentJobLimit refused ones are stored, and retention then
// frees room for new jobs.
func TestRefusedConsistencyChecksStarveNeitherQueueNorJobLimit(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); syntheticReviewAnswer(w, r) })
	admitted, err := app.CreateJob(context.Background(), "alice", "default", JobInput{Kind: "consistency", OperationID: "admitted"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	account, err := app.catalog.Account("alice")
	if err != nil {
		t.Fatal(err)
	}
	refused := syntheticJudgmentJob("queued")
	refused.Automatic, refused.AccountID = true, account.ID
	refused.CreatedAt = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	storeJudgmentJobs(t, app, judgmentJobLimit, refused, func(int) time.Time { return time.Now().Add(-time.Hour) })
	for range 2 {
		app.launchNextJudgmentJob()
	}
	if job := waitReview(t, app, admitted); job["state"] != "completed" || calls.Load() == 0 {
		t.Fatalf("the admitted check behind %d refused ones: %v after %d calls", judgmentJobLimit, job, calls.Load())
	}
	queued, _, _, err := app.judgmentState.scanJobs(map[string]any{"state": "queued"})
	if err != nil || len(queued) != 0 {
		t.Fatalf("%d refused checks still wait in the queue: %v", len(queued), err)
	}
	if job := waitReview(t, app, startReview(t, app, `{"kind":"consistency","operationId":"after-the-limit"}`)); job["state"] != "completed" {
		t.Fatal(job)
	}
}

// The policy sync reads no notebook's settings while the policy checks no
// notebook automatically and a pass at its revision found none the instance
// still checks; each pass reads only the notebooks it checks automatically.
func TestInstanceConsistencySyncReadsOnlyWhatItMayChange(t *testing.T) {
	app := reviewFixture(t, syntheticReviewAnswer)
	for _, id := range []string{"second", "third"} {
		if err := app.catalog.Create(catalog.Bootstrap, id, id); err != nil {
			t.Fatal(err)
		}
	}
	policy := func(reviews bool, modes map[string]string) {
		t.Helper()
		config, _ := app.catalog.AISettings()
		config.Reviews, config.Consistency = reviews, modes
		if _, err := app.catalog.SetAISettings(catalog.Bootstrap, config); err != nil {
			t.Fatal(err)
		}
	}
	queries := traceJudgmentRecords(t, app)
	ctx := context.Background()
	passes := func(n int) int {
		t.Helper()
		queries.take()
		for range n {
			app.SyncInstanceConsistency(ctx)
		}
		return queries.take()
	}
	for _, step := range []struct {
		name      string
		reviews   bool
		modes     map[string]string
		perPass   int
		firstPass bool
	}{
		{"reviews with every notebook off", true, map[string]string{}, 0, true},
		{"one notebook automatic", true, map[string]string{"default": catalog.ConsistencyAutomatic}, 1, true},
		{"back to manual", true, map[string]string{"default": catalog.ConsistencyManual}, 0, true},
		{"reviews off", false, map[string]string{"default": catalog.ConsistencyAutomatic}, 0, true},
	} {
		policy(step.reviews, step.modes)
		if first := passes(1); first == 0 {
			t.Fatalf("%s: the first pass at a new policy read nothing", step.name)
		}
		if n := passes(3); n != 3*step.perPass {
			t.Fatalf("%s: three later passes issued %d statements, not %d", step.name, n, 3*step.perPass)
		}
	}
	if stored, err := app.loadJudgmentNotebook("default"); err != nil || stored.AutoChecks {
		t.Fatalf("automatic checks outlived the policy: %+v %v", stored, err)
	}
}

// Under the instance policy each notebook's mode is the Administration's,
// Reviews is its ceiling, and automatic checks start from a baseline taken
// when the policy turns them on.
func TestInstancePolicySetsEachNotebookConsistencyMode(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); syntheticReviewAnswer(w, r) })
	policy := func(reviews bool, modes map[string]string) {
		t.Helper()
		config, _ := app.catalog.AISettings()
		config.Reviews, config.Consistency = reviews, modes
		if _, err := app.catalog.SetAISettings(catalog.Bootstrap, config); err != nil {
			t.Fatal(err)
		}
	}
	policy(true, map[string]string{})
	settings := consistencyOf(t, app, "alice", "default")
	if modeOf(settings) != "off" || settings["managed"] != true || settings["canManage"] != false {
		t.Fatalf("a notebook the policy does not name: %v", settings)
	}
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/preview", `{"kind":"consistency"}`); w.Code != http.StatusConflict {
		t.Fatalf("preview with the policy's consistency off: %d %s", w.Code, w.Body.String())
	}
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/settings", `{"consistency":"automatic"}`); w.Code != http.StatusConflict {
		t.Fatalf("an Owner overrode the instance policy: %d %s", w.Code, w.Body.String())
	}
	policy(true, map[string]string{"default": catalog.ConsistencyManual})
	if modeOf(consistencyOf(t, app, "alice", "default")) != "manual" || previewConsistency(t, app) < 1 {
		t.Fatal("the policy's manual mode does not admit a check")
	}
	now := time.Now()
	schedulerPass(t, app, now)
	if stored, _ := app.loadJudgmentNotebook("default"); stored.AutoChecks {
		t.Fatal("manual mode recorded an automatic baseline")
	}

	policy(true, map[string]string{"default": catalog.ConsistencyAutomatic})
	schedulerPass(t, app, now)
	stored, err := app.loadJudgmentNotebook("default")
	if err != nil || !stored.AutoChecks || stored.EnabledBy != catalog.Bootstrap || len(stored.Baseline) != 2 || calls.Load() != 0 {
		t.Fatalf("the policy's automatic mode: %+v %v after %d calls", stored, err, calls.Load())
	}
	editNote(t, app, "default", "a.md", "# Workshop\nThe workshop opens at 10:00 on weekdays.")
	schedulerPass(t, app, now.Add(time.Minute))
	schedulerPass(t, app, now.Add(4*time.Minute))
	ids, err := app.JobIDs()
	if err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	if job := waitReview(t, app, ids[0]); job["state"] != "completed" || calls.Load() == 0 {
		t.Fatalf("automatic check under the policy: %v after %d calls", job, calls.Load())
	}

	// Reviews off turns every notebook off, whatever its mode.
	policy(false, map[string]string{"default": catalog.ConsistencyAutomatic})
	before := calls.Load()
	if modeOf(consistencyOf(t, app, "alice", "default")) != "off" {
		t.Fatal("consistency outlived notebook reviews")
	}
	editNote(t, app, "default", "a.md", "# Workshop\nThe workshop opens at 12:00 on weekdays.")
	schedulerPass(t, app, now.Add(10*time.Minute))
	schedulerPass(t, app, now.Add(14*time.Minute))
	if stored, _ = app.loadJudgmentNotebook("default"); stored.AutoChecks || calls.Load() != before || jobCount(t, app) != 1 {
		t.Fatalf("with reviews off: %+v, %d calls, %d jobs", stored, calls.Load()-before, jobCount(t, app))
	}
}

// An instance the earlier release's policy checked automatically checks no
// notebook after the upgrade. The first scheduler pass cancels the automatic
// checks that policy queued or paused, which no later mode can admit, so they
// never run and retention can remove them, and turning automatic checks on
// again records a new baseline.
func TestUpgradeTurnsOffEveryNotebookThePolicyChecked(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); syntheticReviewAnswer(w, r) })
	policy := func(modes map[string]string) {
		t.Helper()
		config, _ := app.catalog.AISettings()
		config.Reviews, config.Consistency = true, modes
		if _, err := app.catalog.SetAISettings(catalog.Bootstrap, config); err != nil {
			t.Fatal(err)
		}
	}
	// The earlier release: the policy reviewed every notebook automatically;
	// an automatic check of an import waits in the queue and another paused.
	policy(map[string]string{"default": catalog.ConsistencyAutomatic})
	app.SyncInstanceConsistency(context.Background())
	editNote(t, app, "default", "a.md", "# Workshop\nThe workshop opens at 10:00 on weekdays.")
	ids := []string{}
	for _, operation := range []string{"automatic-import", "automatic-paused"} {
		id, err := app.CreateJob(context.Background(), catalog.Bootstrap, "default", JobInput{Kind: "consistency", OperationID: operation}, true, map[string]bool{"a.md": true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	app.judgmentState.mu.Lock()
	_, err := app.judgmentState.updateJob(ids[1], func(job *judgmentJob) error { job.State = "paused"; return nil })
	app.judgmentState.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err = app.Records().Read(NotebookName("default"), &record); err != nil {
		t.Fatal(err)
	}
	delete(record, "consistency")
	delete(record, "enabledAt")
	if err = app.Records().Write(NotebookName("default"), record); err != nil {
		t.Fatal(err)
	}
	policy(map[string]string{})

	// The upgraded release's scheduler passes.
	now := time.Now()
	settled := func(when string) {
		t.Helper()
		time.Sleep(200 * time.Millisecond)
		for _, id := range ids {
			stored := storedJudgment(t, app, id)
			if stored.State != "cancelled" || !stored.Cancelled || !strings.Contains(stored.Message, "does not run") || calls.Load() != 0 {
				t.Fatalf("%s the earlier policy's automatic check is stored %s (%q) after %d calls", when, stored.State, stored.Message, calls.Load())
			}
			if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code == 200 {
				t.Fatalf("Continue resumed the earlier policy's automatic check %s", when)
			}
		}
	}
	for _, at := range []time.Time{now, now.Add(3 * time.Minute)} {
		schedulerPass(t, app, at)
	}
	settled("after the upgrade")
	stored, err := app.loadJudgmentNotebook("default")
	if err != nil || stored.AutoChecks || modeOf(consistencyOf(t, app, "alice", "default")) != "off" {
		t.Fatalf("the notebook the policy checked: %+v %v", stored, err)
	}
	for _, modes := range []map[string]string{{"default": catalog.ConsistencyManual}, {"default": catalog.ConsistencyAutomatic}} {
		policy(modes)
		schedulerPass(t, app, now.Add(5*time.Minute))
		settled(fmt.Sprintf("with modes %v", modes))
	}
	store, _ := app.catalog.Access(catalog.Bootstrap, "default", "read")
	status, err := store.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stored, err = app.loadJudgmentNotebook("default"); err != nil || !stored.AutoChecks || stored.BaselineRevision != status.Revision {
		t.Fatalf("turning automatic checks on again kept the earlier baseline: %+v %v", stored, err)
	}
	if removed, err := app.pruneJudgmentJobs(now.Add(31 * 24 * time.Hour)); err != nil || removed != len(ids) {
		t.Fatalf("retention removed %d of the %d settled checks: %v", removed, len(ids), err)
	}
}

// A notebook its Owner turned automatic checks on in before modes keeps them;
// one the earlier instance policy turned on is off.
func TestEarlierAutomaticChecksReadAsTheirMode(t *testing.T) {
	app := reviewFixture(t, syntheticReviewAnswer)
	for _, earlier := range []struct{ enabledBy, mode string }{{"alice", "automatic"}, {catalog.Bootstrap, "off"}} {
		account, err := app.catalog.Account(earlier.enabledBy)
		if err != nil {
			t.Fatal(err)
		}
		if err = app.Records().Write(NotebookName("default"), map[string]any{"version": 1, "notebook": "default", "autoChecks": true, "enabledBy": earlier.enabledBy, "accountId": account.ID, "baseline": map[string]string{}}); err != nil {
			t.Fatal(err)
		}
		if mode := modeOf(consistencyOf(t, app, "alice", "default")); mode != earlier.mode {
			t.Fatalf("automatic checks %s turned on read as %v", earlier.enabledBy, mode)
		}
	}
}

// Under an adopted instance policy an Owner cannot change a notebook's
// consistency settings by any route: the POST is refused and the record the
// policy's sync armed stays exactly as it was.
func TestOwnerCannotChangeConsistencyUnderTheInstancePolicy(t *testing.T) {
	app := reviewFixture(t, syntheticReviewAnswer)
	config, _ := app.catalog.AISettings()
	config.Reviews, config.Consistency = true, map[string]string{"default": catalog.ConsistencyAutomatic}
	if _, err := app.catalog.SetAISettings(catalog.Bootstrap, config); err != nil {
		t.Fatal(err)
	}
	app.SyncInstanceConsistency(context.Background())
	record := func() string {
		t.Helper()
		var stored map[string]any
		if err := app.Records().Read(NotebookName("default"), &stored); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(stored)
		return string(raw)
	}
	armed := record()
	if stored, _ := app.loadJudgmentNotebook("default"); !stored.AutoChecks || stored.EnabledBy != catalog.Bootstrap {
		t.Fatalf("the policy did not arm the notebook: %+v", stored)
	}
	for _, mode := range []string{"off", "manual", "automatic"} {
		if _, err := app.setConsistency(context.Background(), "default", "alice", mode); err == nil {
			t.Fatalf("the Owner's write path set %s under the policy", mode)
		}
		w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/settings", `{"consistency":"`+mode+`"}`)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "consistency_managed") {
			t.Fatalf("an Owner's %s under the policy: %d %s", mode, w.Code, w.Body.String())
		}
		if after := record(); after != armed {
			t.Fatalf("an Owner's %s changed the record the policy armed:\n%s\n%s", mode, armed, after)
		}
	}
	if settings := consistencyOf(t, app, "alice", "default"); settings["managed"] != true || settings["canManage"] != false || modeOf(settings) != "automatic" {
		t.Fatalf("settings under the policy: %v", settings)
	}
}

// A gateway's settling pass leaves alone an automatic check another gateway
// is running, even once the notebook's mode refuses it: that runner's own
// admission stops it after the comparison in flight, which is recorded, and
// the job is settled once its runner has let go of it.
func TestSettlingLeavesACheckAnotherGatewayRunsToItsRunner(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	a := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		syntheticReviewAnswer(w, r)
	})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	b := gatewayOf(t, a)
	policy := func(modes map[string]string) {
		t.Helper()
		config, _ := a.catalog.AISettings()
		config.Reviews, config.Consistency = true, modes
		if _, err := a.catalog.SetAISettings(catalog.Bootstrap, config); err != nil {
			t.Fatal(err)
		}
	}
	policy(map[string]string{"default": catalog.ConsistencyAutomatic})
	a.SyncInstanceConsistency(context.Background())
	editNote(t, a, "default", "a.md", "# Workshop\nThe workshop opens at 10:00 on weekdays.")
	id, err := b.CreateJob(context.Background(), catalog.Bootstrap, "default", JobInput{Kind: "consistency", OperationID: "automatic-elsewhere"}, true, map[string]bool{"a.md": true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.launchJudgmentJob(id, false)
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the other gateway never asked for its comparison")
	}
	policy(map[string]string{})
	a.SyncInstanceConsistency(context.Background())
	a.maintainJudgmentJobs(time.Now())
	a.launchNextJudgmentJob()
	if stored := storedJudgment(t, a, id); stored.State != "running" || stored.Cancelled {
		t.Fatalf("a settling pass changed a check another gateway runs: %s cancelled=%v (%q)", stored.State, stored.Cancelled, stored.Message)
	}
	close(release)
	released = true
	var stored judgmentJob
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if stored = storedJudgment(t, a, id); stored.State != "running" {
			break
		}
	}
	if stored.State != "paused" || stored.Cancelled || calls.Load() != 1 {
		t.Fatalf("the runner did not stop itself after its comparison: %s cancelled=%v after %d calls", stored.State, stored.Cancelled, calls.Load())
	}
	records, err := usageLedger(t, b).Records()
	if err != nil || len(records) != 1 || records[0].Usage == nil {
		t.Fatalf("the comparison in flight was not recorded with its usage: %+v %v", records, err)
	}
	a.maintainJudgmentJobs(time.Now())
	if stored = storedJudgment(t, a, id); stored.State != "cancelled" || !stored.Cancelled {
		t.Fatalf("the check its runner let go of was not settled: %s", stored.State)
	}
}

// An automatic check left running by a gateway that stopped is settled once
// no runner can still hold it; one whose runner may still be live is not.
func TestSettlingCancelsARefusedCheckADeadGatewayLeftRunning(t *testing.T) {
	app := reviewFixture(t, syntheticReviewAnswer)
	setConsistency(t, app, "alice", "default", "off")
	account, err := app.catalog.Account("alice")
	if err != nil {
		t.Fatal(err)
	}
	running := syntheticJudgmentJob("running")
	running.Automatic, running.AccountID = true, account.ID
	orphaned := storeJudgmentJobs(t, app, 1, running, func(int) time.Time { return time.Now().Add(-time.Hour) })[0]
	live := storeJudgmentJobs(t, app, 1, running, func(int) time.Time { return time.Now() })[0]
	app.maintainJudgmentJobs(time.Now())
	if stored := storedJudgment(t, app, orphaned); stored.State != "cancelled" || !stored.Cancelled {
		t.Fatalf("a refused check a stopped gateway left running is %s", stored.State)
	}
	if stored := storedJudgment(t, app, live); stored.State != "running" || stored.Cancelled {
		t.Fatalf("a refused check a live runner may hold is %s", stored.State)
	}
}
