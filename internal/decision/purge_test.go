package decision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"forgetmenote/internal/pg/pgtest"

	"github.com/jackc/pgx/v5"
)

// A purge redacts the judgment records of its notebook: those naming it as a
// project or notebook at any depth, and its jobs' plans and results; other
// notebooks' records stay as they are.
func TestRedactNotebookRedactsOnlyThatNotebooksRecords(t *testing.T) {
	records, err := OpenRecords(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-live-jev-0123456789"
	job, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for name, body := range map[string]any{
		"jobs/" + job + ".json":           map[string]any{"project": "keys", "message": secret},
		"results/" + job + "-0001.json":   map[string]any{"quote": secret},
		"plans/" + job + ".json":          map[string]any{"notes": []any{map[string]any{"path": secret + ".md"}}},
		"notebooks/digest.json":           map[string]any{"notebook": "keys", "baseline": secret},
		"notifications/someone.json":      map[string]any{"items": []any{map[string]any{"project": "keys", "text": secret}}},
		"jobs/" + other + ".json":         map[string]any{"project": "other", "message": secret},
		"results/" + other + "-0001.json": map[string]any{"quote": secret},
		"plans/" + other + ".json":        map[string]any{"notes": []any{map[string]any{"path": secret + ".md"}}},
	} {
		if err := records.Write(name, body); err != nil {
			t.Fatal(err)
		}
	}
	redact := func(raw []byte) ([]byte, bool, error) {
		if !bytes.Contains(raw, []byte(secret)) {
			return raw, false, nil
		}
		return bytes.ReplaceAll(raw, []byte(secret), []byte("[purged]")), true, nil
	}
	if n, err := records.RedactNotebook(t.Context(), "keys", redact, false); err != nil || n != 5 {
		t.Fatal("dry run:", n, err)
	}
	if n, err := records.RedactNotebook(t.Context(), "keys", redact, true); err != nil || n != 5 {
		t.Fatal("redact:", n, err)
	}
	for name, kept := range map[string]bool{"jobs/" + job + ".json": false, "results/" + job + "-0001.json": false, "plans/" + job + ".json": false, "notebooks/digest.json": false, "notifications/someone.json": false, "jobs/" + other + ".json": true, "results/" + other + "-0001.json": true, "plans/" + other + ".json": true} {
		var body map[string]any
		if err := records.Read(name, &body); err != nil {
			t.Fatal(name, err)
		}
		raw, _ := records.read(t.Context(), records.db.Pool, name)
		if bytes.Contains(raw, []byte(secret)) != kept {
			t.Fatalf("%s: %s", name, raw)
		}
	}
}

// A record the redaction refuses is left as it was and reported; the
// notebook's other records are still redacted.
func TestRedactNotebookSkipsARecordItCannotRedact(t *testing.T) {
	records, err := OpenRecords(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-live-jev-skip-0123456789"
	first, second := "jobs/"+strings.Repeat("a", 64)+".json", "jobs/"+strings.Repeat("b", 64)+".json"
	for _, name := range []string{first, second} {
		if err := records.Write(name, map[string]any{"project": "keys", "message": secret}); err != nil {
			t.Fatal(err)
		}
	}
	refused := errors.New("this record cannot be redacted")
	redact := func(raw []byte) ([]byte, bool, error) {
		if !bytes.Contains(raw, []byte(secret)) {
			return raw, false, nil
		}
		if bytes.Contains(raw, []byte(`"version"`)) {
			return nil, false, refused
		}
		return bytes.ReplaceAll(raw, []byte(secret), []byte("[purged]")), true, nil
	}
	// The first record (by name) is refused.
	if err := records.Write(first, map[string]any{"project": "keys", "message": secret, "version": 1}); err != nil {
		t.Fatal(err)
	}
	n, err := records.RedactNotebook(t.Context(), "keys", redact, true)
	if !errors.Is(err, refused) || n != 1 {
		t.Fatal("redact:", n, err)
	}
	for name, kept := range map[string]bool{first: true, second: false} {
		raw, _ := records.read(t.Context(), records.db.Pool, name)
		if bytes.Contains(raw, []byte(secret)) != kept {
			t.Fatalf("%s: %s", name, raw)
		}
	}
}

// A redaction that refuses everything counts each record of the notebook it
// could not redact once, a job with its plan and results included, and is
// never given a notebook's purge fence, which holds none of its content.
func TestRedactNotebookCountsOnlyRecordsWithContent(t *testing.T) {
	records, err := OpenRecords(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	job := strings.Repeat("c", 64)
	for name, body := range map[string]any{
		"jobs/" + job + ".json":         map[string]any{"version": 2, "project": "keys", "owner": "reader"},
		"plans/" + job + ".json":        map[string]any{"version": 1, "job": job},
		"results/" + job + "-0001.json": map[string]any{"job": job},
		"purges/digest.json":            map[string]any{"version": 1, "notebook": "keys", "fence": "token"},
	} {
		if err := records.Write(name, body); err != nil {
			t.Fatal(err)
		}
	}
	given := 0
	refuse := func(raw []byte) ([]byte, bool, error) {
		given++
		if bytes.Contains(raw, []byte(`"fence"`)) {
			t.Error("the purge fence was given to the redaction")
		}
		return nil, false, errors.New("refused")
	}
	for _, write := range []bool{false, true} {
		given = 0
		_, err := records.RedactNotebook(t.Context(), "keys", refuse, write)
		if err == nil || !strings.HasPrefix(err.Error(), "3 judgment records cannot be redacted") || given != 3 {
			t.Fatalf("write %v: %d records given, %v", write, given, err)
		}
	}
}

// failRecordWrites makes Postgres refuse the writes of the records named
// name in records' org until the test ends or the returned function runs.
func failRecordWrites(t *testing.T, records *Records, name string) func() {
	t.Helper()
	trigger := "fail_" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToLower(records.db.Org))
	ctx := t.Context()
	if _, err := records.db.Pool.Exec(ctx, "CREATE FUNCTION "+trigger+"() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected write failure'; END $$"); err != nil {
		t.Fatal(err)
	}
	if _, err := records.db.Pool.Exec(ctx, "CREATE TRIGGER "+trigger+" BEFORE INSERT OR UPDATE ON jev_records FOR EACH ROW WHEN (NEW.org = '"+records.db.Org+"' AND NEW.name = '"+name+"') EXECUTE FUNCTION "+trigger+"()"); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if _, err := records.db.Pool.Exec(context.Background(), "DROP TRIGGER IF EXISTS "+trigger+" ON jev_records; DROP FUNCTION IF EXISTS "+trigger+"()"); err != nil {
			t.Errorf("restore writes: %v", err)
		}
	}
	t.Cleanup(stop)
	return stop
}

// A purge that cannot redact some of a job's results still finishes the job
// and its plan and redacts the notebook's other records; it says how many
// records could not be redacted and may still quote the content: those of
// each batch whose transaction failed.
func TestPurgeNotebookFinishesAJobWhoseResultsItCannotAllRedact(t *testing.T) {
	// One batch of all seven results, or batches of two: one of them fails.
	for batch, kept := range map[int]int{redactBatch: 7, 2: 2} {
		t.Run(fmt.Sprint("batches of ", batch), func(t *testing.T) {
			was := redactBatch
			redactBatch = batch
			t.Cleanup(func() { redactBatch = was })
			records, err := OpenRecords(pgtest.Org(t))
			if err != nil {
				t.Fatal(err)
			}
			const secret = "sk-live-jev-batch-0123456789"
			job, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
			for _, name := range []string{"jobs/" + job + ".json", "plans/" + job + ".json", "jobs/" + other + ".json", "notebooks/digest.json"} {
				if err := records.Write(name, map[string]any{"project": "keys", "quote": secret}); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 7 {
				if err := records.Write(fmt.Sprintf("results/%s-%08d.json", job, i), map[string]any{"job": job, "quote": secret}); err != nil {
					t.Fatal(err)
				}
			}
			finish := func(name string, _, after []byte) ([]byte, error) {
				if !strings.HasPrefix(name, "jobs/") {
					return after, nil
				}
				return bytes.Replace(after, []byte(`{`), []byte(`{"fence":"next",`), 1), nil
			}
			failRecordWrites(t, records, fmt.Sprintf("results/%s-%08d.json", job, 4))
			_, err = records.PurgeNotebook(t.Context(), "keys", redactingText(secret), finish)
			if want := fmt.Sprintf("%d judgment records could not be redacted and may still quote the content", kept); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("the purge said %v, not %q", err, want)
			}
			for _, name := range []string{"jobs/" + job + ".json", "plans/" + job + ".json", "jobs/" + other + ".json", "notebooks/digest.json"} {
				raw, _ := records.read(t.Context(), records.db.Pool, name)
				if bytes.Contains(raw, []byte(secret)) || strings.HasPrefix(name, "jobs/") && !bytes.Contains(raw, []byte(`"fence"`)) {
					t.Fatalf("%s was not finished: %s", name, raw)
				}
			}
			if left := holding(t, records, secret); len(left) != kept {
				t.Fatal("the results that keep the text:", left)
			}
		})
	}
}

// A purge stopped by failures in a row inside a job's results counts that
// job's records once: those its failed batches held as kept, the rest as
// not reached.
func TestPurgeNotebookStoppedInsideAJobCountsItsRecordsOnce(t *testing.T) {
	was := redactBatch
	redactBatch = 1
	t.Cleanup(func() { redactBatch = was })
	records, err := OpenRecords(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-live-jev-stopped-0123456789"
	job := strings.Repeat("a", 64)
	writeSecretJob(t, records, job, secret, 5)
	if _, err := records.db.Pool.Exec(t.Context(), "CREATE FUNCTION fail_results_"+records.db.Org+"() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected write failure'; END $$"); err != nil {
		t.Fatal(err)
	}
	if _, err := records.db.Pool.Exec(t.Context(), "CREATE TRIGGER fail_results_"+records.db.Org+" BEFORE INSERT OR UPDATE ON jev_records FOR EACH ROW WHEN (NEW.org = '"+records.db.Org+"' AND NEW.name LIKE 'results/%') EXECUTE FUNCTION fail_results_"+records.db.Org+"()"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		records.db.Pool.Exec(context.Background(), "DROP TRIGGER IF EXISTS fail_results_"+records.db.Org+" ON jev_records; DROP FUNCTION IF EXISTS fail_results_"+records.db.Org+"()")
	})
	_, err = records.PurgeNotebook(t.Context(), "keys", redactingText(secret), keepFinished)
	for _, want := range []string{"3 judgment records could not be redacted and may still quote the content", "2 judgment records were not checked and may still quote the content"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the purge said %v, not %q", err, want)
		}
	}
}

// A purge redacts a job's results in batches, each its own transaction: one
// that fails leaves only its own results as they were.
func TestPurgeNotebookRedactsAJobsResultsInBatches(t *testing.T) {
	batch := redactBatch
	redactBatch = 2
	t.Cleanup(func() { redactBatch = batch })
	records, err := OpenRecords(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-live-jev-batches-0123456789"
	job := strings.Repeat("a", 64)
	if err := records.Write("jobs/"+job+".json", map[string]any{"project": "keys"}); err != nil {
		t.Fatal(err)
	}
	for i := range 7 {
		if err := records.Write(fmt.Sprintf("results/%s-%08d.json", job, i), map[string]any{"job": job, "quote": secret}); err != nil {
			t.Fatal(err)
		}
	}
	redact := func(raw []byte) ([]byte, bool, error) {
		if !bytes.Contains(raw, []byte(secret)) {
			return raw, false, nil
		}
		return bytes.ReplaceAll(raw, []byte(secret), []byte("[purged]")), true, nil
	}
	finish := func(_ string, _, after []byte) ([]byte, error) { return after, nil }
	failRecordWrites(t, records, fmt.Sprintf("results/%s-%08d.json", job, 4))
	n, err := records.PurgeNotebook(t.Context(), "keys", redact, finish)
	if err == nil || n != 5 {
		t.Fatal("redacted", n, err)
	}
	for i := range 7 {
		raw, _ := records.read(t.Context(), records.db.Pool, fmt.Sprintf("results/%s-%08d.json", job, i))
		if kept := i == 4 || i == 5; bytes.Contains(raw, []byte(secret)) != kept {
			t.Fatalf("result %d: %s", i, raw)
		}
	}
}

// writeSecretJob stores job of notebook keys, with a plan and n results, each
// holding secret.
func writeSecretJob(t *testing.T, records *Records, job, secret string, n int) {
	t.Helper()
	if err := records.Write("jobs/"+job+".json", map[string]any{"project": "keys", "quote": secret}); err != nil {
		t.Fatal(err)
	}
	if err := records.Write("plans/"+job+".json", map[string]any{"job": job, "quote": secret}); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := records.Write(fmt.Sprintf("results/%s-%08d.json", job, i), map[string]any{"job": job, "quote": secret}); err != nil {
			t.Fatal(err)
		}
	}
}

func redactingText(secret string) func([]byte) ([]byte, bool, error) {
	return func(raw []byte) ([]byte, bool, error) {
		if !bytes.Contains(raw, []byte(secret)) {
			return raw, false, nil
		}
		return bytes.ReplaceAll(raw, []byte(secret), []byte("[purged]")), true, nil
	}
}

func keepFinished(_ string, _, after []byte) ([]byte, error) { return after, nil }

// holding lists the records of records' org that hold secret.
func holding(t *testing.T, records *Records, secret string) []string {
	t.Helper()
	rows, err := records.db.Pool.Query(t.Context(), `SELECT name FROM jev_records WHERE org = $1 AND strpos(body::text, $2) > 0 ORDER BY name`, records.db.Org, secret)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// A purge that cannot finish a job leaves its plan and results as they are,
// as the job's runner could still write them, and says that they keep what
// they quoted.
func TestPurgeNotebookLeavesTheResultsOfAJobItCannotFinish(t *testing.T) {
	records, err := OpenRecords(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-live-jev-unfinished-0123456789"
	job := strings.Repeat("a", 64)
	writeSecretJob(t, records, job, secret, 3)
	failRecordWrites(t, records, "jobs/"+job+".json")
	_, err = records.PurgeNotebook(t.Context(), "keys", redactingText(secret), keepFinished)
	for _, want := range []string{"2 judgment records could not be redacted and may still quote the content", "3 judgment records were not checked and may still quote the content"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the purge said %v, not %q", err, want)
		}
	}
	if left := holding(t, records, secret); len(left) != 5 {
		t.Fatal("the purge redacted records of a job it could not finish:", left)
	}
}

// A purge whose transactions keep failing stops soon, as one whose database
// stalls stops at its deadline, and says that the records it did not reach
// may still quote the content.
func TestPurgeNotebookStopsSoonWhenItsTransactionsFail(t *testing.T) {
	const secret = "sk-live-jev-stalled-0123456789"
	for _, stall := range []bool{false, true} {
		t.Run(fmt.Sprint("stalled ", stall), func(t *testing.T) {
			db := pgtest.Org(t)
			records, err := OpenRecords(db)
			if err != nil {
				t.Fatal(err)
			}
			for i := range 6 {
				writeSecretJob(t, records, strings.Repeat(fmt.Sprint(i), 64), secret, 1)
			}
			var stop func()
			if stall {
				_, stop = pgtest.HoldWrites(t, db, "jev_records")
			} else {
				stop = pgtest.FailTable(t, db, "jev_records")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			began := time.Now()
			_, err = records.PurgeNotebook(ctx, "keys", redactingText(secret), keepFinished)
			if took := time.Since(began); err == nil || !strings.Contains(err.Error(), "judgment records were not checked and may still quote the content") || took > 5*time.Second {
				t.Fatalf("the purge took %v: %v", took, err)
			}
			stop()
		})
	}
}

// A transaction that failed decides nothing: what fn refused in it is not
// counted as a record that cannot be redacted.
func TestPurgeNotebookCountsNoRefusalOfAFailedTransaction(t *testing.T) {
	records, err := OpenRecords(pgtest.Org(t))
	if err != nil {
		t.Fatal(err)
	}
	job := strings.Repeat("a", 64)
	writeSecretJob(t, records, job, "secret", 2)
	if err = records.Write(fmt.Sprintf("results/%s-%08d.json", job, 0), map[string]any{"job": job, "refuse": true}); err != nil {
		t.Fatal(err)
	}
	failRecordWrites(t, records, fmt.Sprintf("results/%s-%08d.json", job, 1))
	refusing := func(raw []byte) ([]byte, bool, error) {
		if bytes.Contains(raw, []byte(`"refuse"`)) {
			return nil, false, errors.New("refused")
		}
		return redactingText("secret")(raw)
	}
	_, err = records.PurgeNotebook(t.Context(), "keys", refusing, keepFinished)
	if err == nil || strings.Contains(err.Error(), "cannot be redacted") {
		t.Fatal("a failed transaction's refusals were counted:", err)
	}
}
