package decision

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"forgetmenote/internal/pg/pgtest"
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
