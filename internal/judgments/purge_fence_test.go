package judgments

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"forgetmenote/internal/auth"
	"forgetmenote/internal/pg/pgtest"
	"forgetmenote/internal/workspace"

	"github.com/jackc/pgx/v5"
)

// These tests run judgment work on one gateway while another runs the step
// of a notebook purge that redacts the notebook's judgment records. The
// notebook's notes are left as they were, so nothing but the purge itself
// can stop the work: a purge that also rewrote the notes would stop much of
// it at its source checks, which are a separate guard.

// purgedText is the text the purges here erase.
const purgedText = "door code K7-PURGE-4411-SYNTHETIC"

// purgeRedaction replaces purgedText as a purge's redaction does.
func purgeRedaction(raw []byte) ([]byte, bool, error) {
	if !bytes.Contains(raw, []byte(purgedText)) {
		return raw, false, nil
	}
	return bytes.ReplaceAll(raw, []byte(purgedText), []byte("[purged]")), true, nil
}

// saveWithPurgedText adds purgedText to alice's notes a.md and b.md.
func saveWithPurgedText(t *testing.T, app *Service) {
	t.Helper()
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "edit")
	for _, path := range []string{"a.md", "b.md"} {
		doc, err := store.Read(ctx, path, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.Save(ctx, path, []byte(string(doc.Content)+"\nThe "+purgedText+" opens it.\n"), doc.Revision, "alice"); err != nil {
			t.Fatal(err)
		}
	}
}

// unpurgedRecords lists the jobs, plans and results of app's org that still
// hold purgedText.
func unpurgedRecords(t *testing.T, app *Service) []string {
	t.Helper()
	rows, err := app.db.Pool.Query(context.Background(), `SELECT name FROM jev_records WHERE org = $1 AND (name ^@ 'jobs/' OR name ^@ 'plans/' OR name ^@ 'results/') AND strpos(body::text, $2) > 0 ORDER BY name`, app.db.Org, purgedText)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

var judgmentWriteHolds atomic.Int32

// holdJudgmentRecordWrites makes every insert and update of app's judgment
// records whose new row meets condition wait until release runs or the test
// ends, as pgtest.HoldWrites does for a whole table. waiting counts the held
// writes and the statements waiting behind them.
func holdJudgmentRecordWrites(t *testing.T, app *Service, condition string) (waiting func(n int) int, release func()) {
	t.Helper()
	name := fmt.Sprintf("hold_jev_%s_%d", strings.ReplaceAll(app.db.Org, "-", "_"), judgmentWriteHolds.Add(1))
	ctx := context.Background()
	hold, err := app.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() { once.Do(func() { hold.Rollback(ctx) }) }
	t.Cleanup(func() {
		release()
		if _, err := app.db.Pool.Exec(ctx, "DROP TRIGGER IF EXISTS "+name+" ON jev_records; DROP FUNCTION IF EXISTS "+name+"()"); err != nil {
			t.Errorf("stop holding writes: %v", err)
		}
	})
	if _, err = hold.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", name); err != nil {
		t.Fatal(err)
	}
	holder := pgtest.Backend(t, hold)
	if _, err = app.db.Pool.Exec(ctx, "CREATE FUNCTION "+name+"() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock_shared(hashtext('"+name+"')); RETURN NEW; END $$"); err != nil {
		t.Fatal(err)
	}
	if _, err = app.db.Pool.Exec(ctx, "CREATE TRIGGER "+name+" BEFORE INSERT OR UPDATE ON jev_records FOR EACH ROW WHEN (NEW.org = '"+app.db.Org+"' AND ("+condition+")) EXECUTE FUNCTION "+name+"()"); err != nil {
		t.Fatal(err)
	}
	return pgtest.WaitingFor(t, app.db, holder), release
}

// purgeBehind starts a purge of the default notebook's judgment records on
// app and waits until it has finished or waits for a held write, as waiting
// reports, before it returns what reports the purge's outcome.
func purgeBehind(t *testing.T, app *Service, waiting func(int) int, behind int) func() error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true)
		done <- err
	}()
	var outcome error
	finished := false
	for deadline := time.Now().Add(10 * time.Second); waiting(0) < behind; time.Sleep(10 * time.Millisecond) {
		select {
		case outcome = <-done:
			finished = true
		default:
		}
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the purge neither finished nor waited")
		}
	}
	return func() error {
		if finished {
			return outcome
		}
		return <-done
	}
}

// stoppedOn waits until no runner on app holds job id.
func stoppedOn(t *testing.T, app *Service, id string) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); app.judgmentState.running()[id]; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the run did not stop")
		}
	}
}

// A purge on one gateway stops a review another gateway is running, held in
// a paid comparison: the comparison's usage stays in the ledger, nothing it
// or the run writes afterwards brings the erased text back, and the review
// is paused, so Continue resumes it without buying the finished comparisons
// again.
func TestJudgmentPurgeStopsAReviewRunningOnAnotherGateway(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
		}
		compatibleReviewAnswer(w, r)
	})
	saveWithPurgedText(t, app)
	other := gatewayOf(t, app)
	id := startReview(t, other, `{"kind":"consistency","operationId":"purge-running"}`)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the second comparison was not judged")
	}
	if _, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	stoppedOn(t, other, id)
	if names := unpurgedRecords(t, app); len(names) != 0 {
		t.Fatal("the erased text came back in", names)
	}
	records, err := usageLedger(t, other).Records()
	if err != nil {
		t.Fatal(err)
	}
	attempted := false
	for _, record := range records {
		attempted = attempted || record.Scope.Run == id && record.Scope.Operation == "task-1-0" && record.Status != "reserved"
	}
	if !attempted {
		t.Fatalf("the comparison in flight left no settled attempt: %+v", records)
	}
	job := waitReview(t, app, id)
	if job["state"] != "paused" || !strings.Contains(job["message"].(string), "purge") || job["examined"] != float64(1) {
		t.Fatal("the review after the purge:", job["state"], job["examined"], job["message"])
	}
	if w := proxyCall(app, "alice", "POST", "/p/default/api/judgments/jobs/"+id+"/continue", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if job = waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	if records, err = usageLedger(t, app).Records(); err != nil {
		t.Fatal(err)
	}
	operations := []string{}
	for _, record := range records {
		if record.Scope.Run == id {
			operations = append(operations, record.Scope.Operation)
		}
	}
	if strings.Join(operations, " ") != "task-0-0 task-1-0 task-1-1 task-2-0" {
		t.Fatal("Continue bought", operations)
	}
}

// A runner's checkpoint that waits for the job while a purge redacts it, as
// a review pausing with the finding it was about to file does, cannot write
// the erased text back; one that wrote first is redacted.
func TestJudgmentPurgeRedactsOrRefusesACheckpointRacingIt(t *testing.T) {
	for _, purgeFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("purge first ", purgeFirst), func(t *testing.T) {
			var calls atomic.Int32
			app := reviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 2 {
					http.Error(w, "synthetic outage", 503)
					return
				}
				compatibleReviewAnswer(w, r)
			})
			saveWithPurgedText(t, app)
			other := gatewayOf(t, app)
			id := startReview(t, other, `{"kind":"consistency","operationId":"purge-checkpoint"}`)
			if job := waitReview(t, other, id); job["state"] != "paused" {
				t.Fatal(job["state"], job["message"])
			}
			// The runner on the other gateway judged a contradiction and saved
			// the finding it is about to file, quoting the notes.
			runner, err := other.judgmentState.readJob(id)
			if err != nil {
				t.Fatal(err)
			}
			work := &runner.Work[runner.Cursor]
			work.Verdict = "contradiction"
			work.Finding = &workspace.FindingInput{Key: "synthetic", Path: "a.md", Title: "Possible contradiction", Text: "a.md:\n> The " + purgedText + " opens it.", Evidence: []workspace.SourceEvidence{{Path: "a.md", Explanation: "The " + purgedText + " opens it."}}}
			if err = other.saveJudgmentJob(&runner); err != nil {
				t.Fatal(err)
			}
			// Filing it failed, so the runner pauses with it.
			runner.State, runner.Message = "paused", "The finding could not be saved. Continue reconciles its recorded retry intent."
			checkpoint := func(done chan<- error) { done <- other.saveJudgmentJob(&runner) }
			saved := make(chan error, 1)
			var purged func() error
			waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name = '"+jobName(id)+"'")
			if purgeFirst {
				purged = purgeBehind(t, app, waiting, 1)
				go checkpoint(saved)
				waiting(2)
			} else {
				go checkpoint(saved)
				waiting(1)
				purged = purgeBehind(t, app, waiting, 2)
			}
			release()
			if err = purged(); err != nil {
				t.Fatal("the purge:", err)
			}
			checkpointErr := <-saved
			if names := unpurgedRecords(t, app); len(names) != 0 {
				t.Fatal("the erased text came back in", names, "checkpoint:", checkpointErr)
			}
			if purgeFirst && !errors.Is(checkpointErr, context.Canceled) {
				t.Fatal("a checkpoint after the purge was not refused:", checkpointErr)
			}
			if err = other.saveJudgmentJob(&runner); !errors.Is(err, context.Canceled) {
				t.Fatal("the runner's next checkpoint was not refused:", err)
			}
			if job := waitReview(t, app, id); job["state"] != "paused" || !strings.Contains(job["message"].(string), "purge") {
				t.Fatal("the review after the purge:", job["state"], job["message"])
			}
		})
	}
}

// An applying organization run on another gateway that has committed a move
// and is saving its outcome, the moved note's text with it, when a purge
// runs leaves no erased text in the run's records, and stops.
func TestJudgmentPurgeStopsAnOrganizationRunSavingAnAppliedAction(t *testing.T) {
	app := reviewFixture(t, organizerChoiceAnswer)
	saveWithPurgedText(t, app)
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "owner")
	if _, err := store.Save(ctx, "dest/index.md", []byte("# Workshops\nWorkshop planning.\n"), "", "alice"); err != nil {
		t.Fatal(err)
	}
	other := gatewayOf(t, app)
	waiting, release := holdJudgmentRecordWrites(t, app, "NEW.name LIKE 'results/%'")
	id := organizerStart(t, other, `{"kind":"organize","operationId":"purge-organize","organization":{"mode":"apply","scope":"selected","paths":["a.md","b.md"],"policy":{"moves":true,"folders":["dest"]}}}`)
	waiting(1)
	if _, err := store.Read(ctx, "dest/a.md", ""); err != nil {
		t.Fatal("the move was not applied before its outcome was saved:", err)
	}
	purged := purgeBehind(t, app, waiting, 2)
	release()
	if err := purged(); err != nil {
		t.Fatal("the purge:", err)
	}
	stoppedOn(t, other, id)
	if names := unpurgedRecords(t, app); len(names) != 0 {
		t.Fatal("the erased text came back in", names)
	}
	job, err := app.judgmentState.readJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "paused" || !strings.Contains(job.Message, "purge") {
		t.Fatal("the run after the purge:", job.State, job.Cursor, job.Message)
	}
}

// A purge leaves the results it redacted readable: their checksums cover
// the redacted text, so the job pages them and notifications still list.
func TestJudgmentPurgeKeepsRedactedResultsReadable(t *testing.T) {
	app := reviewFixture(t, syntheticReviewAnswer)
	saveWithPurgedText(t, app)
	id := startReview(t, app, `{"kind":"consistency","operationId":"purge-readable"}`)
	if job := waitReview(t, app, id); job["state"] != "completed" {
		t.Fatal(job["state"], job["message"])
	}
	if _, err := app.RedactRecords(context.Background(), "default", purgeRedaction, true); err != nil {
		t.Fatal(err)
	}
	if names := unpurgedRecords(t, app); len(names) != 0 {
		t.Fatal("the purge left the text in", names)
	}
	w := proxyCall(app, "alice", "GET", "/p/default/api/judgments/jobs/"+id, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "[purged]") {
		t.Fatal("the purged job's results:", w.Code, w.Body.String())
	}
	if w = proxyCall(app, "alice", "GET", "/api/notifications", ""); w.Code != 200 {
		t.Fatal("notifications after the purge:", w.Code, w.Body.String())
	}
}

// A job prepared from the notebook before a purge and stored after it is
// refused, so what it read of the notes before is not stored.
func TestJudgmentPurgeRefusesAJobPreparedBeforeIt(t *testing.T) {
	const tag = "k7purge4411synthetic"
	app := reviewFixture(t, syntheticOrganizationAnswer)
	ctx := context.Background()
	store, _ := app.catalog.Access("alice", "default", "edit")
	doc, err := store.Read(ctx, "a.md", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Save(ctx, "a.md", []byte("---\ntags: ["+tag+"]\n---\n"+string(doc.Content)), doc.Revision, "alice"); err != nil {
		t.Fatal(err)
	}
	account, err := app.catalog.Account("alice")
	if err != nil {
		t.Fatal(err)
	}
	id := auth.Digest(account.ID + "\x00default\x00purge-prepared")
	// Hold the job's record, so the job is prepared but waits to be stored.
	hold, err := app.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	if _, err = hold.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('jev-record ' || $2 || ' ' || $1, 0))`, app.db.Org, jobName(id)); err != nil {
		t.Fatal(err)
	}
	other := gatewayOf(t, app)
	created := make(chan error, 1)
	go func() {
		_, err := other.CreateJob(ctx, "alice", "default", JobInput{Kind: "organization", OperationID: "purge-prepared"}, false, nil, nil)
		created <- err
	}()
	pgtest.WaitingFor(t, app.db, pgtest.Backend(t, hold))(1)
	redact := func(raw []byte) ([]byte, bool, error) {
		if !bytes.Contains(raw, []byte(tag)) {
			return raw, false, nil
		}
		return bytes.ReplaceAll(raw, []byte(tag), []byte("[purged]")), true, nil
	}
	if _, err = app.RedactRecords(ctx, "default", redact, true); err != nil {
		t.Fatal(err)
	}
	hold.Rollback(ctx)
	createErr := <-created
	rows, err := app.db.Pool.Query(ctx, `SELECT name FROM jev_records WHERE org = $1 AND strpos(body::text, $2) > 0`, app.db.Org, tag)
	if err != nil {
		t.Fatal(err)
	}
	if names, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(names) != 0 {
		t.Fatal("a job prepared before the purge stored", names, err, "creation:", createErr)
	}
	if !errors.Is(createErr, workspace.ErrConflict) {
		t.Fatal("the job prepared before the purge was not refused:", createErr)
	}
}
