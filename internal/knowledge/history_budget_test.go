package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"forgetmenote/internal/notestore"
	"forgetmenote/internal/workspace"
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

// heldHistoryRead makes e's next catalog load wait in its read of the
// versions' text until release is closed; entered closes once it waits.
func heldHistoryRead(e *Engine) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.historyRead = func(ctx context.Context, blobs []string, limit int) (map[string]workspace.SnapshotFile, error) {
		once.Do(func() { close(entered) })
		<-release
		return e.Store.HistoryContents(ctx, blobs, limit)
	}
	return entered, release
}

// reopenedWithHistory is an engine opened on a notebook whose complete
// history catalog another engine wrote, and the version the edit replaced.
func reopenedWithHistory(t *testing.T) (*Engine, workspace.Document) {
	t.Helper()
	e, original := indexFixture(t)
	ctx := context.Background()
	if _, err := e.Store.Save(ctx, "a.md", []byte("# Alpha\nA replacement paragraph.\n"), original.Revision, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.HybridSearch(ctx, historyQuery("observation")); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(database(t, e.Store), e.Store)
	if err != nil {
		t.Fatal(err)
	}
	return reopened, original
}

// Loading a catalog reads the text of up to FMN_LIMIT_HISTORY_BYTES of
// versions from the database; the engine's other work goes on meanwhile.
func TestHistoryLoadDoesNotHoldTheEngine(t *testing.T) {
	e, original := reopenedWithHistory(t)
	ctx := context.Background()
	entered, release := heldHistoryRead(e)
	history := make(chan error, 1)
	var found HybridResult
	go func() {
		var err error
		found, err = e.HybridSearch(ctx, historyQuery("observation"))
		history <- err
	}()
	<-entered
	current := make(chan error, 1)
	go func() {
		_, err := e.HybridSearch(ctx, HybridQuery{SearchQuery: SearchQuery{Text: "replacement"}, Mode: "all"})
		if err == nil {
			_, err = e.Retrieve(ctx, RetrievalQuery{Text: "replacement", LocalOnly: true})
		}
		current <- err
	}()
	select {
	case err := <-current:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("a current search waited for the history catalog's load")
	}
	close(release)
	if err := <-history; err != nil || len(found.Matches) != 1 || found.Matches[0].Revision != original.Revision {
		t.Fatalf("history search after the load: %+v %v", found, err)
	}
}

// A catalog removed while its versions' text was read, as a purge on
// another gateway removes it, is not installed: the load is retried, and the
// next search builds the catalog again.
func TestHistoryLoadDropsACatalogThatChangedMeanwhile(t *testing.T) {
	e, original := reopenedWithHistory(t)
	ctx := context.Background()
	entered, release := heldHistoryRead(e)
	history := make(chan error, 1)
	go func() {
		_, err := e.HybridSearch(ctx, historyQuery("observation"))
		history <- err
	}()
	<-entered
	RemoveDerivedFiles(e.dir)
	close(release)
	if err := <-history; !errors.Is(err, workspace.ErrConflict) {
		t.Fatalf("a catalog removed during its load was used: %v", err)
	}
	e.mu.Lock()
	loaded := e.historyLoaded
	e.mu.Unlock()
	if loaded {
		t.Fatal("the engine kept a catalog that changed during its load")
	}
	e.historyRead = nil
	result, err := e.HybridSearch(ctx, historyQuery("observation"))
	if err != nil || len(result.Matches) != 1 || result.Matches[0].Revision != original.Revision {
		t.Fatalf("the rebuilt catalog: %+v %v", result, err)
	}
}

// While a catalog's text is read, the engine reports history as scanning,
// not as a complete catalog with no versions, and a search that asks for
// history meanwhile waits for that load instead of starting another.
func TestHistoryStatusWhileACatalogLoads(t *testing.T) {
	e, original := reopenedWithHistory(t)
	ctx := context.Background()
	entered, release := heldHistoryRead(e)
	held := e.historyRead
	var reads atomic.Int32
	e.historyRead = func(ctx context.Context, blobs []string, limit int) (map[string]workspace.SnapshotFile, error) {
		reads.Add(1)
		return held(ctx, blobs, limit)
	}
	searches := make(chan HybridResult, 2)
	search := func() {
		result, err := e.HybridSearch(ctx, historyQuery("observation"))
		if err != nil {
			t.Error(err)
		}
		searches <- result
	}
	go search()
	<-entered
	go search()
	pending, err := e.Pending(ctx, 32)
	close(release)
	for range 2 {
		if result := <-searches; len(result.Matches) != 1 || result.Matches[0].Revision != original.Revision {
			t.Errorf("history search: %+v", result)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if h := pending.Status.History; h == nil || h.State != "scanning" {
		t.Fatalf("history while its catalog loads: %+v", h)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("the catalog's text was read %d times", n)
	}
}
