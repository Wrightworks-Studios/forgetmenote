package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"forgetmenote/internal/notestore"
)

// historyNotebook is a synthetic notebook of notes edits paragraph by
// paragraph, one note per revision, over revisions commits: the shape of a
// long-running writing notebook.
func historyNotebook(tb testing.TB, notes, revisions int) *Engine {
	tb.Helper()
	s := newNotebook(tb, nil)
	paragraph := func(note, n int) string {
		return fmt.Sprintf("Paragraph %d of note %d: %s\n\n", n, note, strings.Repeat("the quick brown fox jumps over the lazy dog ", 12))
	}
	bodies := make([]strings.Builder, notes)
	var initial []notestore.FileChange
	for i := range notes {
		bodies[i].WriteString(fmt.Sprintf("# Note %d\n\n", i))
		for p := range 20 {
			bodies[i].WriteString(paragraph(i, p))
		}
		initial = append(initial, notestore.FileChange{Path: fmt.Sprintf("notes/note-%03d.md", i), Content: []byte(bodies[i].String())})
	}
	commitFixture(tb, s, "Synthetic notes", initial...)
	for r := 1; r < revisions; r++ {
		i := r % notes
		bodies[i].WriteString(paragraph(i, 20+r))
		commitFixture(tb, s, fmt.Sprintf("Edit %d", r), notestore.FileChange{Path: fmt.Sprintf("notes/note-%03d.md", i), Content: []byte(bodies[i].String())})
	}
	e, err := Open(database(tb, s), s)
	if err != nil {
		tb.Fatal(err)
	}
	return e
}

// historyWrites counts the checkpoints of the history catalog and the bytes
// they wrote.
type historyWrites struct{ count, bytes int64 }

func (w *historyWrites) watch(e *Engine) {
	e.historySync = func(dir string) error {
		w.count++
		if info, err := os.Stat(filepath.Join(dir, "history.json")); err == nil {
			w.bytes += info.Size()
		}
		return syncKnowledgeDirectory(dir)
	}
}

// scanHistory runs history scans until the catalog is complete.
func scanHistory(tb testing.TB, e *Engine) {
	tb.Helper()
	for range 100000 {
		status, err := e.PendingScope(context.Background(), 32, "history")
		if err != nil {
			tb.Fatal(err)
		}
		if h := status.Status.History; h != nil && h.State != "scanning" && h.CompletedRevision == h.Revision {
			return
		}
	}
	tb.Fatal("the history scan did not finish")
}

// BenchmarkHistoryCatalog measures the history catalog of a synthetic
// notebook: the size of cache/history.json, how often a full scan rewrote it
// and how many bytes it wrote, and the same for one more revision once the
// scan is complete. FMN_HISTORY_NOTES and FMN_HISTORY_REVISIONS set its
// shape (40 notes, 136 revisions by default).
func BenchmarkHistoryCatalog(b *testing.B) {
	notes, revisions := 40, 136
	fmt.Sscan(os.Getenv("FMN_HISTORY_NOTES"), &notes)
	fmt.Sscan(os.Getenv("FMN_HISTORY_REVISIONS"), &revisions)
	for range b.N {
		b.StopTimer()
		e := historyNotebook(b, notes, revisions)
		var full historyWrites
		full.watch(e)
		b.StartTimer()
		started := time.Now()
		scanHistory(b, e)
		scan := time.Since(started)
		b.StopTimer()
		info, err := os.Stat(filepath.Join(e.dir, "cache", "history.json"))
		if err != nil {
			b.Fatal(err)
		}
		content := 0
		for _, blob := range e.history.Blobs {
			content += len(blob.Content)
		}
		var next historyWrites
		next.watch(e)
		doc, err := e.Store.Read(context.Background(), "notes/note-000.md", "")
		if err != nil {
			b.Fatal(err)
		}
		if _, err = e.Store.Save(context.Background(), "notes/note-000.md", append(doc.Content, "One more paragraph.\n"...), doc.Revision, ""); err != nil {
			b.Fatal(err)
		}
		started = time.Now()
		scanHistory(b, e)
		incremental := time.Since(started)
		reopened, err := Open(database(b, e.Store), e.Store)
		if err != nil {
			b.Fatal(err)
		}
		started = time.Now()
		scanHistory(b, reopened)
		load := time.Since(started)
		b.ReportMetric(float64(info.Size()), "history.json-bytes")
		b.ReportMetric(float64(content), "note-text-bytes")
		b.ReportMetric(float64(len(e.history.Versions)), "versions")
		b.ReportMetric(float64(full.count), "scan-checkpoints")
		b.ReportMetric(float64(full.bytes), "scan-written-bytes")
		b.ReportMetric(scan.Seconds()*1000, "scan-ms")
		b.ReportMetric(float64(next.bytes), "next-revision-written-bytes")
		b.ReportMetric(incremental.Seconds()*1000, "next-revision-ms")
		b.ReportMetric(load.Seconds()*1000, "reopen-ms")
		b.StartTimer()
	}
}

// The history catalog keeps where each historical version is, not its text,
// which the notes store holds: the file stays small, and an engine that
// opens it reads the text from the store and answers exactly as the engine
// that built it.
func TestHistoryCatalogKeepsNoNoteText(t *testing.T) {
	e, original := indexFixture(t)
	ctx := context.Background()
	if _, err := e.Store.Save(ctx, "a.md", []byte("# Alpha\nA replacement paragraph.\n"), original.Revision, ""); err != nil {
		t.Fatal(err)
	}
	built, err := e.HybridSearch(ctx, historyQuery("observation"))
	if err != nil || len(built.Matches) != 1 || built.Matches[0].Revision != original.Revision {
		t.Fatalf("history search: %+v %v", built, err)
	}
	raw, err := os.ReadFile(filepath.Join(e.dir, "cache", "history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "observation") || strings.Contains(string(raw), "replacement paragraph") {
		t.Fatalf("the history catalog copies note text: %s", raw)
	}
	reopened, err := Open(database(t, e.Store), e.Store)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := reopened.HybridSearch(ctx, historyQuery("observation"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(built.Matches)
	b, _ := json.Marshal(loaded.Matches)
	if string(a) != string(b) || loaded.History.Versions != built.History.Versions {
		t.Fatalf("the reopened catalog answers otherwise:\n%s\n%s", b, a)
	}
	if after, _ := os.ReadFile(filepath.Join(e.dir, "cache", "history.json")); string(after) != string(raw) {
		t.Fatal("opening a complete catalog rewrote it")
	}
}

// A long scan checkpoints its progress now and then, not after every batch:
// rewriting the whole catalog every 16 commits made a scan's writes grow
// with the square of the history.
func TestHistoryScanCheckpointsOnlyNowAndThen(t *testing.T) {
	e := historyNotebook(t, 10, 400)
	var writes historyWrites
	writes.watch(e)
	scanHistory(t, e)
	if writes.count > 3 {
		t.Fatalf("a scan of 400 revisions wrote its catalog %d times", writes.count)
	}
	reopened, err := Open(database(t, e.Store), e.Store)
	if err != nil {
		t.Fatal(err)
	}
	status, err := reopened.PendingScope(context.Background(), 32, "history")
	if err != nil || status.Status.History.Versions != len(e.history.Versions) || status.Status.History.CompletedRevision != status.Status.History.Revision {
		t.Fatalf("the final checkpoint was not kept: %+v %v", status.Status.History, err)
	}
}
