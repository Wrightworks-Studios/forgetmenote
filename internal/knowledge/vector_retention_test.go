package knowledge

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"forgetmenote/internal/notestore"
)

// BenchmarkVectorRetention measures which stored vectors a notebook keeps as
// its notes change: 60 notes of eight sections, edited one section of six
// notes at a time over 30 rounds and embedded after each, then five notes
// moved to the Trash and the Trash emptied. It reports the stored vectors,
// those of current passages, those only historical versions hold (which
// history search by meaning uses) and those no search can reach.
func BenchmarkVectorRetention(b *testing.B) {
	for range b.N {
		b.StopTimer()
		ctx := context.Background()
		s := newNotebook(b, nil)
		section := func(note, part, round int) string {
			return fmt.Sprintf("## Part %d\n\nNote %d, part %d, wording %d: %s\n\n", part, note, part, round, strings.Repeat("a paragraph of ordinary prose about the subject at hand ", 8))
		}
		parts := make([][]string, 60)
		body := func(note int) []byte {
			return []byte(fmt.Sprintf("# Note %d\n\n", note) + strings.Join(parts[note], ""))
		}
		var initial []notestore.FileChange
		for note := range parts {
			for part := range 8 {
				parts[note] = append(parts[note], section(note, part, 0))
			}
			initial = append(initial, notestore.FileChange{Path: fmt.Sprintf("note-%02d.md", note), Content: body(note)})
		}
		commitFixture(b, s, "Synthetic notes", initial...)
		e, err := Open(database(b, s), s)
		if err != nil {
			b.Fatal(err)
		}
		config := testConfig()
		config.PassageRunes = 1400
		if _, err = e.Configure(ctx, config, false); err != nil {
			b.Fatal(err)
		}
		fillIndex(b, e, "")
		for round := 1; round <= 30; round++ {
			var edits []notestore.FileChange
			for n := range 6 {
				note, part := (round*7+n*11)%60, (round+n)%8
				parts[note][part] = section(note, part, round)
				edits = append(edits, notestore.FileChange{Path: fmt.Sprintf("note-%02d.md", note), Content: body(note)})
			}
			commitFixture(b, s, fmt.Sprintf("Round %d", round), edits...)
			fillIndex(b, e, "")
		}
		status, err := s.Status(ctx)
		if err != nil {
			b.Fatal(err)
		}
		var trashed []string
		for note := range 5 {
			trashed = append(trashed, fmt.Sprintf("note-%02d.md", 50+note))
		}
		if _, err = s.TrashNotes(ctx, trashed, status.Revision, "owner"); err != nil {
			b.Fatal(err)
		}
		listing, err := s.ListTrash(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if _, err = s.EmptyTrash(ctx, listing.Revision, listing.Confirmation); err != nil {
			b.Fatal(err)
		}
		fillIndex(b, e, "")
		scanHistory(b, e)
		e.mu.Lock()
		current := map[string]bool{}
		for _, p := range e.passages {
			current[p.Hash] = true
		}
		reachable := map[string]bool{}
		versions, _, err := e.searchableHistory(ctx, true, nil)
		if err != nil {
			b.Fatal(err)
		}
		passages, err := e.historyPassagesFor(ctx, versions, nil)
		if err != nil {
			b.Fatal(err)
		}
		for _, p := range passages {
			reachable[p.Hash] = true
		}
		e.mu.Unlock()
		stored := storedVectors(b, e)
		historical, orphaned := 0, 0
		for hash := range stored {
			switch {
			case current[hash]:
			case reachable[hash]:
				historical++
			default:
				orphaned++
			}
		}
		b.ReportMetric(float64(len(stored)), "stored-vectors")
		b.ReportMetric(float64(len(current)), "current-passages")
		b.ReportMetric(float64(historical), "history-only-vectors")
		b.ReportMetric(float64(orphaned), "unreachable-vectors")
		b.StartTimer()
	}
}
