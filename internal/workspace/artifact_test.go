package workspace

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestArtifactNoteLifecycle(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	const path = "charts/delivery.html"
	const html = "<!doctype html><title>Market delivery</title><p>Visible measure</p><script>let privateImplementation = 1</script>"
	first, err := store.Save(ctx, path, []byte(html), "", "test")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := store.Read(ctx, path, first.Revision)
	if err != nil || string(doc.Content) != html {
		t.Fatalf("read %q, %v", doc.Content, err)
	}
	hits, err := store.Find(ctx, "visible measure", "", "", "")
	if err != nil || len(hits) != 1 || hits[0].Title != "Market delivery" {
		t.Fatalf("find visible text: %+v, %v", hits, err)
	}
	hits, err = store.Find(ctx, "privateImplementation", "", "", "")
	if err != nil || len(hits) != 0 {
		t.Fatalf("find hidden code: %+v, %v", hits, err)
	}
	if _, err = store.Save(ctx, path, []byte(html+"\n"), first.Revision, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Save(ctx, path, []byte(html+" "), first.Revision, "test"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
}

func TestReusableArtifactMoveAndRestore(t *testing.T) {
	s := backupTestStore(t)
	ctx := t.Context()
	const chart = "components/trend.html"
	const source = `<!doctype html><meta name="fmn-id" content="f0000000000000000000000000000001"><title>Trend</title>`
	chartDoc, err := s.Save(ctx, chart, []byte(source), "", "owner")
	if err != nil {
		t.Fatal(err)
	}
	const dashboard = `<fmn-embed src="components/trend.html"></fmn-embed><script>const example="components/trend.html"</script>`
	note, err := s.Save(ctx, "home.html", []byte(dashboard), "", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Move(ctx, chart, "charts/trend.html", note.Revision, "owner"); err != nil {
		t.Fatal(err)
	}
	home, err := s.Read(ctx, "home.html", "")
	if err != nil || string(home.Content) != strings.Replace(dashboard, "components/trend.html", "charts/trend.html", 1) {
		t.Fatalf("rewritten dashboard: %s %v", home.Content, err)
	}
	archived, err := s.TrashNotes(ctx, []string{"charts/trend.html"}, home.Revision, "owner")
	if err != nil {
		t.Fatal(err)
	}
	restored := restore(t, s)
	listing, err := restored.ListTrash(ctx)
	if err != nil || len(listing.Entries) != 1 {
		t.Fatal(listing, err)
	}
	if _, err = restored.RestoreTrash(ctx, archived.Entries[0].ID, "", listing.Revision, "owner"); err != nil {
		t.Fatal(err)
	}
	for _, at := range []struct{ path, revision string }{{"charts/trend.html", ""}, {chart, chartDoc.Revision}} {
		got, err := restored.Read(ctx, at.path, at.revision)
		if err != nil || string(got.Content) != source {
			t.Fatalf("restored %s: %s %v", at.path, got.Content, err)
		}
	}
}

func TestDataNoteMovePreservesDashboardBinding(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const dataPath = "metrics/snapshot.md"
	const dashboard = `<link rel="fmn-data" data-name="metrics" href="metrics/snapshot.md"><link rel="stylesheet" href="metrics/snapshot.md">`
	orgSave(t, s, dataPath, "# Snapshot")
	note, err := s.Save(ctx, "desk.html", []byte(dashboard), "", "editor")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Move(ctx, dataPath, "reports/approved.md", note.Revision, "editor"); err != nil {
		t.Fatal(err)
	}
	d, err := s.Read(ctx, "desk.html", "")
	if err != nil || string(d.Content) != strings.Replace(dashboard, dataPath, "reports/approved.md", 1) {
		t.Fatalf("dashboard binding after move: %s, %v", d.Content, err)
	}
}
