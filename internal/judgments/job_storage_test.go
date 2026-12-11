package judgments

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"forgetmenote/internal/pg/pgtest"
	"github.com/Wrightworks-Studios/forgetmenote-core/decide"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// compatibleReviewAnswer judges every comparison compatible, so a review files
// no findings.
func compatibleReviewAnswer(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Questions map[string]decide.Question `json:"questions"`
	}
	json.NewDecoder(r.Body).Decode(&request)
	answers := map[string]any{}
	for id, q := range request.Questions {
		probabilities := map[string]float64{}
		for key := range q.Criteria.(map[string]any) {
			probabilities[key] = 0
		}
		probabilities["compatible"] = 1
		answers[id] = map[string]any{"type": "choice", "choice": "compatible", "confidence": 1, "probabilities": probabilities}
	}
	json.NewEncoder(w).Encode(map[string]any{"model": "jev-1.13.0", "answers": answers, "usage": map[string]int{"input_tokens": 60, "output_tokens": 20}})
}

// saveRelatedNotes adds n short notes about the same subject to alice's
// notebook, so a consistency review plans several comparisons for each.
func saveRelatedNotes(t *testing.T, app *Service, n int) {
	t.Helper()
	store, _ := app.catalog.Access("alice", "default", "edit")
	for i := range n {
		text := fmt.Sprintf("# Workshop hall %d\nThe workshop in hall %d opens at %02d:00 on weekdays.", i, i%7, 8+i%10)
		if _, err := store.Save(context.Background(), fmt.Sprintf("halls/hall-%02d.md", i), []byte(text), "", "alice"); err != nil {
			t.Fatal(err)
		}
	}
}

// settleReview waits up to a minute for job id to stop running, reading it
// once a second, for reviews that plan more work than waitReview allows for.
func settleReview(t *testing.T, app *Service, id string) map[string]any {
	t.Helper()
	var value map[string]any
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		w := proxyCall(app, "alice", "GET", "/p/default/api/judgments/jobs/"+id, "")
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &value) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		if value["state"] != "running" && value["state"] != "queued" {
			return value
		}
	}
	t.Fatalf("job did not settle: state=%v examined=%v total=%v", value["state"], value["examined"], value["total"])
	return nil
}

// recordWrite is one committed insert or update of a judgment record.
type recordWrite struct {
	Name  string
	Bytes int
}

// watchRecordWrites logs, from now on, every committed insert and update of
// app's judgment records with the size of the body Postgres stores, and
// returns what reads the log in order.
func watchRecordWrites(t *testing.T, app *Service) func() []recordWrite {
	t.Helper()
	ctx := context.Background()
	name := "judgment_writes_" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToLower(app.db.Org))
	for _, statement := range []string{
		"CREATE TABLE " + name + " (seq bigserial PRIMARY KEY, name text NOT NULL, bytes int NOT NULL)",
		"CREATE FUNCTION " + name + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO " + name + " (name, bytes) VALUES (NEW.name, octet_length(NEW.body::text)); RETURN NEW; END $$",
		"CREATE TRIGGER " + name + " AFTER INSERT OR UPDATE ON jev_records FOR EACH ROW WHEN (NEW.org = '" + app.db.Org + "') EXECUTE FUNCTION " + name + "()",
	} {
		if _, err := app.db.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := app.db.Pool.Exec(ctx, "DROP TRIGGER IF EXISTS "+name+" ON jev_records; DROP FUNCTION IF EXISTS "+name+"(); DROP TABLE IF EXISTS "+name); err != nil {
			t.Errorf("stop logging judgment record writes: %v", err)
		}
	})
	return func() []recordWrite {
		rows, err := app.db.Pool.Query(ctx, "SELECT name, bytes FROM "+name+" ORDER BY seq")
		if err != nil {
			t.Fatal(err)
		}
		writes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recordWrite])
		if err != nil {
			t.Fatal(err)
		}
		return writes
	}
}

// A review's checkpoints write what changed, not the job: what one completed
// comparison writes to the judgment records stays a few KiB however much work
// the job plans, apart from the plan written once when the job is created.
func TestJudgmentReviewWritesPerComparisonDoNotGrowWithTheJob(t *testing.T) {
	app := reviewFixture(t, compatibleReviewAnswer)
	saveRelatedNotes(t, app, 24)
	writes := watchRecordWrites(t, app)
	id := startReview(t, app, `{"kind":"consistency","operationId":"bytes"}`)
	job := settleReview(t, app, id)
	if job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	comparisons := int(job["total"].(float64))
	created, run, largest, results := 0, 0, 0, 0
	seen := map[string]bool{}
	for _, write := range writes() {
		first := !seen[write.Name]
		seen[write.Name] = true
		if first && (write.Name == jobName(id) || strings.HasPrefix(write.Name, "plans/")) {
			created += write.Bytes
			continue
		}
		if strings.HasPrefix(write.Name, "results/") {
			results += write.Bytes
		}
		run += write.Bytes
		largest = max(largest, write.Bytes)
	}
	t.Logf("%d comparisons: %d bytes written at creation; the run wrote %d bytes, %d per comparison (%d of them results), the largest write %d bytes", comparisons, created, run, run/comparisons, results/comparisons, largest)
	if comparisons < 80 || created < 16<<10 {
		t.Fatalf("the fixture plans too little to tell: %d comparisons, %d bytes at creation", comparisons, created)
	}
	if run/comparisons > 6<<10 || largest > 8<<10 {
		t.Fatalf("a comparison wrote %d bytes on average and one write %d bytes, in a job whose creation wrote %d: checkpoints rewrite the job", run/comparisons, largest, created)
	}
}

// A review that stopped between saving a comparison's result and advancing
// past it, as a crash there leaves it, continues from the saved judgment after
// a restart: the result is written again and no judgment is bought twice.
func TestJudgmentReviewResumesBetweenResultAndProgress(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		compatibleReviewAnswer(w, r)
	})
	saveRelatedNotes(t, app, 2)
	// The job's progress past its third comparison cannot be written.
	restore := failJudgmentRecordWrites(t, app, "NEW.name LIKE 'jobs/%' AND (NEW.body->>'cursor')::int > 2")
	id := startReview(t, app, `{"kind":"consistency","operationId":"between"}`)
	stopped := waitReview(t, app, id)
	if stopped["state"] != "paused" || stopped["examined"] != float64(2) || len(stopped["results"].([]any)) != 2 {
		t.Fatal("the stopped review:", stopped["state"], stopped["examined"], stopped["message"])
	}
	var saved judgmentResultRecord
	if err := app.judgmentState.read(resultName(id, 2), &saved); err != nil || saved.Index != 2 {
		t.Fatal("the third result was not saved before progress", err)
	}
	if calls.Load() != 3 {
		t.Fatal("judgments bought before the stop:", calls.Load())
	}
	restore()
	reopened := reopen(t, app)
	if w := proxyCall(reopened, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	job := waitReview(t, reopened, id)
	total := int(job["total"].(float64))
	if job["state"] != "completed" || len(job["results"].([]any)) != total || total < 4 {
		t.Fatal("the continued review:", job["state"], job["message"], len(job["results"].([]any)), total)
	}
	if int(calls.Load()) != total {
		t.Fatalf("%d judgments bought for %d comparisons", calls.Load(), total)
	}
	records, err := usageLedger(t, reopened).Records()
	if err != nil || len(records) != total {
		t.Fatalf("the ledger holds %d attempts for %d comparisons: %v", len(records), total, err)
	}
	ids := map[string]bool{}
	for _, result := range job["results"].([]any) {
		ids[result.(map[string]any)["id"].(string)] = true
	}
	if len(ids) != total {
		t.Fatal("results repeat", len(ids), total)
	}
}

// A job the release before stored whole, as one version-2 record, still reads,
// lists and pages its results after the upgrade, and one in flight continues
// from its checkpoint with a new attempt only for its unfinished comparison.
// Its first change stores its work as a plan; after that it writes only its
// own record.
func TestJudgmentReviewContinuesAVersion2JobAfterUpgrade(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 3 {
			http.Error(w, "synthetic outage", 503)
			return
		}
		compatibleReviewAnswer(w, r)
	})
	saveRelatedNotes(t, app, 2)
	id := startReview(t, app, `{"kind":"consistency","operationId":"upgrade"}`)
	if paused := waitReview(t, app, id); paused["state"] != "paused" || paused["examined"] != float64(2) {
		t.Fatal(paused["state"], paused["examined"], paused["message"])
	}
	// Store it as the release before did, running when that release stopped.
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	legacy := job
	legacy.Version, legacy.State = 2, "running"
	legacy.Work = slices.Clone(job.Work)
	for i := range legacy.Cursor {
		legacy.Work[i].Verdict = "compatible"
	}
	if err = app.judgmentState.records.Remove(planName(id)); err != nil {
		t.Fatal(err)
	}
	if err = app.judgmentState.write(jobName(id), legacy); err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err = app.judgmentState.read(jobName(id), &stored); err != nil || stored["version"] != float64(2) || len(stored["work"].([]any)) != job.Total {
		t.Fatal("the version-2 record:", stored["version"], err)
	}
	reopened := reopen(t, app)
	writes := watchRecordWrites(t, reopened)
	w := proxyCall(reopened, "alice", "GET", "/p/default/api/judgments/jobs/"+id+"?limit=1&offset=1", "")
	var page map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page["state"] != "paused" || page["resultTotal"] != float64(2) || len(page["results"].([]any)) != 1 {
		t.Fatal("the version-2 job after the upgrade:", w.Code, w.Body.String())
	}
	if w = proxyCall(reopened, "alice", "GET", "/p/default/api/judgments/jobs", ""); w.Code != 200 || !strings.Contains(w.Body.String(), id) {
		t.Fatal("the version-2 job is not listed:", w.Code, w.Body.String())
	}
	if w = proxyCall(reopened, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	done := waitReview(t, reopened, id)
	if done["state"] != "completed" || len(done["results"].([]any)) != job.Total {
		t.Fatal("the continued job:", done["state"], done["message"])
	}
	if int(calls.Load()) != job.Total+1 {
		t.Fatalf("%d judgments bought for %d comparisons and one retry", calls.Load(), job.Total)
	}
	stored = nil
	var plan judgmentPlan
	if err = reopened.judgmentState.read(jobName(id), &stored); err != nil || stored["version"] != float64(judgmentJobVersion) || stored["work"] != nil {
		t.Fatal("the job's record after its first change:", stored["version"], err)
	}
	if err = reopened.judgmentState.read(planName(id), &plan); err != nil || len(plan.Work) != job.Total || plan.Job != id {
		t.Fatal("the job's plan:", len(plan.Work), err)
	}
	plans := 0
	for _, write := range writes() {
		if write.Name == planName(id) {
			plans++
		} else if write.Name == jobName(id) && write.Bytes > 4<<10 {
			t.Fatalf("a checkpoint after the upgrade wrote %d bytes", write.Bytes)
		}
	}
	if plans != 1 {
		t.Fatalf("the plan was written %d times", plans)
	}
}

// Cancelling a review writes only its own record: its plan and completed
// results stay as they were, still paged, and Continue is refused.
func TestJudgmentReviewCancelKeepsItsPlanAndResults(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 3 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		compatibleReviewAnswer(w, r)
	})
	saveRelatedNotes(t, app, 2)
	id := startReview(t, app, `{"kind":"consistency","operationId":"cancel-plan"}`)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the third comparison was not judged")
	}
	var before, after json.RawMessage
	if err := app.judgmentState.read(planName(id), &before); err != nil {
		t.Fatal(err)
	}
	writes := watchRecordWrites(t, app)
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/cancel", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	close(release)
	if job := waitReview(t, app, id); job["state"] != "cancelled" {
		t.Fatal(job["state"], job["message"])
	}
	for deadline := time.Now().Add(10 * time.Second); app.judgmentState.running()[id]; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the run did not stop")
		}
	}
	for _, write := range writes() {
		if write.Name != jobName(id) {
			t.Fatalf("cancelling wrote %s", write.Name)
		}
	}
	if err := app.judgmentState.read(planName(id), &after); err != nil || !bytes.Equal(before, after) {
		t.Fatal("cancelling changed the plan", err)
	}
	w := proxyCall(app, "alice", "GET", "/p/default/api/judgments/jobs/"+id+"?limit=1", "")
	var page map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page["resultTotal"] != float64(2) || page["resultNext"] != float64(1) {
		t.Fatal("the cancelled review's results:", w.Code, w.Body.String())
	}
	if w = proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != http.StatusConflict {
		t.Fatal("a cancelled review continued:", w.Code, w.Body.String())
	}
}

// A purge of a notebook redacts its jobs' plans, which name its notes.
func TestJudgmentPurgeRedactsJobPlans(t *testing.T) {
	app := reviewFixture(t, compatibleReviewAnswer)
	id := startReview(t, app, `{"kind":"consistency","operationId":"purge-plan"}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	redact := func(raw []byte) ([]byte, bool, error) {
		if !bytes.Contains(raw, []byte("b.md")) {
			return raw, false, nil
		}
		return bytes.ReplaceAll(raw, []byte("b.md"), []byte("[purged]")), true, nil
	}
	if n, err := app.RedactRecords(context.Background(), "default", redact, true); err != nil || n == 0 {
		t.Fatal("redacted", n, err)
	}
	var plan json.RawMessage
	if err := app.judgmentState.read(planName(id), &plan); err != nil || bytes.Contains(plan, []byte("b.md")) || !bytes.Contains(plan, []byte("[purged]")) {
		t.Fatalf("the plan was not redacted: %s %v", plan, err)
	}
}

// Continue records a new attempt only for the unfinished comparison, and the
// attempt survives a restart: after a second failure and a restart the next
// Continue makes a third attempt, never one the ledger already holds.
func TestJudgmentReviewContinueRecordsEachAttemptAcrossRestarts(t *testing.T) {
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if n := calls.Add(1); n == 2 || n == 3 {
			http.Error(w, "synthetic outage", 503)
			return
		}
		compatibleReviewAnswer(w, r)
	})
	id := startReview(t, app, `{"kind":"consistency","operationId":"attempts"}`)
	if job := waitReview(t, app, id); job["state"] != "paused" || job["examined"] != float64(1) {
		t.Fatal(job["state"], job["examined"], job["message"])
	}
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if job := waitReview(t, app, id); job["state"] != "paused" || job["examined"] != float64(1) {
		t.Fatal(job["state"], job["examined"], job["message"])
	}
	reopened := reopen(t, app)
	if w := proxyCall(reopened, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	job := waitReview(t, reopened, id)
	if job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	records, err := usageLedger(t, reopened).Records()
	if err != nil {
		t.Fatal(err)
	}
	operations := []string{}
	for _, record := range records {
		operations = append(operations, record.Scope.Operation)
	}
	want := []string{"task-0-0", "task-1-0", "task-1-1", "task-1-2", "task-2-0"}
	if int(job["total"].(float64)) != 3 || !slices.Equal(operations, want) {
		t.Fatalf("attempts %v, want %v", operations, want)
	}
}

// An applying organization run that moves more notes than one batch holds
// keeps each applied move in its own record and reads its notes and paths
// back from its plan and those moves, after a restart too; a run the release
// before stored whole continues from its checkpoint the same way.
func TestOrganizerRunReadsAppliedMovesBackFromItsPlan(t *testing.T) {
	for _, version := range []int{2, judgmentJobVersion} {
		t.Run(fmt.Sprint("version ", version), func(t *testing.T) {
			var calls atomic.Int32
			app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 5 {
					http.Error(w, "synthetic outage", 503)
					return
				}
				organizerChoiceAnswer(w, r)
			})
			ctx := context.Background()
			store, _ := app.catalog.Access("alice", "default", "owner")
			notes := []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md"}
			for _, p := range append([]string{"dest/index.md"}, notes[2:]...) {
				if _, err := store.Save(ctx, p, []byte("# Workshop "+p+"\nWorkshop planning.\n"), "", "alice"); err != nil {
					t.Fatal(err)
				}
			}
			id := organizerStart(t, app, `{"kind":"organize","operationId":"moves","organization":{"mode":"apply","scope":"selected","paths":["a.md","b.md","c.md","d.md","e.md","f.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
			if job := waitReview(t, app, id); job["state"] != "paused" || job["examined"] != float64(4) {
				t.Fatal(job["state"], job["examined"], job["message"])
			}
			if version == 2 {
				job, err := app.judgmentState.readJob(id)
				if err != nil {
					t.Fatal(err)
				}
				legacy := job
				legacy.Version, legacy.Advances = 2, nil
				if err = app.judgmentState.records.Remove(planName(id)); err != nil {
					t.Fatal(err)
				}
				if err = app.judgmentState.write(jobName(id), legacy); err != nil {
					t.Fatal(err)
				}
			}
			reopened := reopen(t, app)
			if w := proxyCall(reopened, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			if job := waitReview(t, reopened, id); job["state"] != "completed" || job["examined"] != float64(6) {
				t.Fatal(job["state"], job["examined"], job["message"])
			}
			snapshot, err := store.SnapshotScoped(ctx, "", judgmentActiveScope())
			if err != nil {
				t.Fatal(err)
			}
			current := map[string]string{}
			for _, f := range snapshot.Files {
				current[f.Path] = f.Hash
			}
			job, err := reopened.judgmentState.readJob(id)
			if err != nil {
				t.Fatal(err)
			}
			read := map[string]string{}
			for _, note := range job.Notes {
				read[note.Path] = note.CurrentHash
			}
			if len(current) != 7 || !maps.Equal(read, current) {
				t.Fatalf("the run's notes read back as %v, the notebook holds %v", read, current)
			}
			for _, p := range notes {
				if job.Organization.Paths[p] != "dest/"+p || !slices.Contains(job.Organization.Allowed, "dest/"+p) || slices.Contains(job.Organization.Allowed, p) {
					t.Fatalf("%s read back at %q, allowed %v", p, job.Organization.Paths[p], job.Organization.Allowed)
				}
			}
			if !slices.Equal(job.Organization.Input.Paths, notes) {
				t.Fatal("the run's selection read back as", job.Organization.Input.Paths)
			}
			var stored judgmentJob
			if err = reopened.judgmentState.read(jobName(id), &stored); err != nil || stored.Version != judgmentJobVersion || len(stored.Advances) != map[int]int{2: 2, 3: 6}[version] || stored.Organization.Input.Paths != nil {
				t.Fatal("the run's record:", stored.Version, len(stored.Advances), err)
			}
		})
	}
}

// A purge of the notebook and the first change of a version-2 job, which
// writes the job's plan from it, are serialized whichever starts first: no
// purged text survives in the job, its plan or its results.
func TestJudgmentPurgeAndVersion2ConversionLeaveNothingUnredacted(t *testing.T) {
	const secret = "sk-live-purge-0123456789"
	for _, purgeFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("purge first ", purgeFirst), func(t *testing.T) {
			var calls atomic.Int32
			app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 2 {
					http.Error(w, "synthetic outage", 503)
					return
				}
				compatibleReviewAnswer(w, r)
			})
			ctx := context.Background()
			store, _ := app.catalog.Access("alice", "default", "edit")
			if _, err := store.Save(ctx, "keys/"+secret+".md", []byte("# Workshop keys\nThe workshop key cabinet opens at 09:00 on weekdays."), "", "alice"); err != nil {
				t.Fatal(err)
			}
			id := startReview(t, app, `{"kind":"consistency","operationId":"purge-conversion"}`)
			if job := waitReview(t, app, id); job["state"] != "paused" {
				t.Fatal(job["state"], job["message"])
			}
			// Store it as the release before did: one version-2 record, no plan.
			job, err := app.judgmentState.readJob(id)
			if err != nil {
				t.Fatal(err)
			}
			job.Version = 2
			if err = app.judgmentState.records.Remove(planName(id)); err != nil {
				t.Fatal(err)
			}
			if err = app.judgmentState.write(jobName(id), job); err != nil {
				t.Fatal(err)
			}
			redact := func(raw []byte) ([]byte, bool, error) {
				if !bytes.Contains(raw, []byte(secret)) {
					return raw, false, nil
				}
				return bytes.ReplaceAll(raw, []byte(secret), []byte("[purged]")), true, nil
			}
			cancel := func(done chan<- int) {
				done <- proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/cancel", `{}`).Code
			}
			purge := func(done chan<- error) {
				_, err := app.RedactRecords(ctx, "default", redact, true)
				done <- err
			}
			// The first to start holds the job's record with its first write
			// waiting; the other starts behind it, then both go on.
			cancelled, purged := make(chan int, 1), make(chan error, 1)
			waiting, release := pgtest.HoldWrites(t, app.db, "jev_records")
			if purgeFirst {
				go purge(purged)
				waiting(1)
				go cancel(cancelled)
			} else {
				go cancel(cancelled)
				waiting(1)
				go purge(purged)
			}
			waiting(2)
			release()
			if code := <-cancelled; code != 200 {
				t.Fatal("the cancellation answered", code)
			}
			if err = <-purged; err != nil {
				t.Fatal("the purge:", err)
			}
			var plan judgmentPlan
			if err = app.judgmentState.read(planName(id), &plan); err != nil || len(plan.Notes) == 0 {
				t.Fatal("the version-2 job has no plan:", err)
			}
			rows, err := app.db.Pool.Query(ctx, `SELECT name FROM jev_records WHERE org = $1 AND (name ^@ 'plans/' OR name ^@ 'jobs/' OR name ^@ 'results/') AND strpos(body::text, $2) > 0 ORDER BY name`, app.db.Org, secret)
			if err != nil {
				t.Fatal(err)
			}
			unredacted, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || len(unredacted) != 0 {
				t.Fatal("purged text survives in", unredacted, err)
			}
		})
	}
}
