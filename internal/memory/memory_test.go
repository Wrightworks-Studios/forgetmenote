package memory_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"forgetmenote/internal/memory"
)

var day = time.Date(2026, 3, 2, 15, 4, 5, 0, time.UTC)

func item(t *testing.T, o memory.Observation, userDirected bool, today time.Time) memory.Item {
	t.Helper()
	it, err := o.Item(userDirected, today)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// The bytes a memory file holds are the format: these fixtures pin them.
const remembered = `# Memory

Items your agents remember. Edit or remove any item; an item you write or change is yours, and agents never rewrite it.

## Facts
- The orders table is refreshed hourly
  ` + "`md6f04ab · fact · from: agent, 2026-03-02 · checked: 2026-03-02 · recheck: 2026-06`" + `

## Preferences
- Wants weekly figures grouped by ISO week
  ` + "`m7bd71df · preference · from: agent, 2026-03-02 · checked: 2026-03-02 · recheck: 2028-03`" + `

## Releases
- Release from next with a merge commit
  ` + "`mb7d967f · decision · from: you, 2026-03-02 · checked: 2026-03-02 · recheck: 2026-09 · via: slack · anchor: docs/releasing.md · branches`" + `
`

func TestAddFilesItemsUnderTheirTopics(t *testing.T) {
	fact := item(t, memory.Observation{Text: "The orders table is refreshed hourly", Kind: "fact"}, false, day)
	preference := item(t, memory.Observation{Text: " Wants weekly figures grouped by ISO week ", Kind: "preference"}, false, day)
	decision := item(t, memory.Observation{Text: "Release from next with a merge commit", Kind: "decision", Topic: "## Releases", Anchor: "docs/releasing.md · branches"}, true, day)
	decision.Via = "slack"
	content, added := memory.Add("", memory.Header(""), []memory.Item{fact, preference, decision, fact}, nil, day)
	if content != remembered {
		t.Fatalf("memory file:\n%s\nwant:\n%s", content, remembered)
	}
	want := []memory.Added{{ID: "md6f04ab"}, {ID: "m7bd71df"}, {ID: "mb7d967f"}, {ID: "md6f04ab", Duplicate: true}}
	if !slices.Equal(added, want) {
		t.Fatalf("added %+v, want %+v", added, want)
	}
	if again, added := memory.Add(content, "", []memory.Item{preference}, nil, day.AddDate(1, 0, 0)); again != content || !added[0].Duplicate {
		t.Fatalf("remembering an item again changed the file or was not a duplicate: %+v", added)
	}
}

func TestAddReplacesAgentItemsAndOnlyDisputesTheUsersOwn(t *testing.T) {
	content := remembered + "\n## Facts\n- Hand-written: deploys happen on Tuesdays\n"
	later := day.AddDate(0, 0, 2)
	nightly := item(t, memory.Observation{Text: "The orders table is refreshed nightly at 02:00 UTC", Kind: "fact"}, false, later)
	weekly := item(t, memory.Observation{Text: "Deploys happen on Thursdays", Kind: "fact"}, false, later)
	updated, added := memory.Add(content, "", []memory.Item{nightly, weekly}, map[string]string{nightly.ID: "md6f04ab", weekly.ID: memory.ItemID("Hand-written: deploys happen on Tuesdays")}, later)
	want := strings.Replace(remembered, "- The orders table is refreshed hourly\n  `md6f04ab · fact · from: agent, 2026-03-02 · checked: 2026-03-02 · recheck: 2026-06`",
		"- The orders table is refreshed nightly at 02:00 UTC\n  `ma2596c0 · fact · from: agent, 2026-03-04 · checked: 2026-03-04 · recheck: 2026-06`\n"+
			"- Deploys happen on Thursdays\n  `"+weekly.ID+" · fact · from: agent, 2026-03-04 · checked: 2026-03-04 · recheck: 2026-06 · disputes: "+memory.ItemID("Hand-written: deploys happen on Tuesdays")+"`", 1) +
		"\n## Facts\n- Hand-written: deploys happen on Tuesdays\n" +
		"\n## Retired\n- The orders table is refreshed hourly\n  `md6f04ab · retired: 2026-03-04 · replaced by: ma2596c0 · reason: replaced by a newer observation`\n"
	if updated != want {
		t.Fatalf("memory file:\n%s\nwant:\n%s", updated, want)
	}
	if added[0].Replaced != "md6f04ab" || added[1].Disputes != memory.ItemID("Hand-written: deploys happen on Tuesdays") || added[1].Replaced != "" {
		t.Fatalf("added %+v", added)
	}
	if _, again := memory.Add(updated, "", []memory.Item{item(t, memory.Observation{Text: "The orders table is refreshed hourly", Kind: "fact"}, false, later)}, nil, later); !again[0].Duplicate {
		t.Fatal("a retired item was remembered again")
	}
}

func TestConfirmRenewsReplacesAndRetiresOnlyAgentItems(t *testing.T) {
	content := remembered + "- Hand-written item\n"
	doc := memory.Parse(content)
	fact, _ := doc.Active("md6f04ab")
	preference, _ := doc.Active("m7bd71df")
	decision, _ := doc.Active("mb7d967f")
	hand, _ := doc.Active(memory.ItemID("Hand-written item"))
	later := day.AddDate(0, 4, 0)

	renewed, c, err := memory.Confirm(content, fact, "holds", memory.Item{}, "", later)
	if err != nil || c != (memory.Confirmation{Outcome: "renewed", ID: "md6f04ab"}) || renewed != strings.Replace(content, "checked: 2026-03-02 · recheck: 2026-06", "checked: 2026-07-02 · recheck: 2026-10", 1) {
		t.Fatalf("holds: %v %+v\n%s", err, c, renewed)
	}
	for _, pinned := range []memory.Item{hand, decision} {
		for _, result := range []string{"holds", "wrong"} {
			if pinned.Kind == "decision" && result == "holds" {
				continue // A user-directed agent item is renewed like any other.
			}
			if same, c, err := memory.Confirm(content, pinned, result, memory.Item{}, "", later); err != nil || same != content || c.Outcome != "pinned" {
				t.Fatalf("%s on %s: %v %+v", result, pinned.ID, err, c)
			}
		}
	}

	retired, c, err := memory.Confirm(content, preference, "wrong", memory.Item{}, "the user corrected it", later)
	wantRetired := strings.Replace(content, "- Wants weekly figures grouped by ISO week\n  `m7bd71df · preference · from: agent, 2026-03-02 · checked: 2026-03-02 · recheck: 2028-03`\n", "", 1) +
		"\n## Retired\n- Wants weekly figures grouped by ISO week\n  `m7bd71df · retired: 2026-07-02 · reason: the user corrected it`\n"
	if err != nil || c != (memory.Confirmation{Outcome: "retired", ID: "m7bd71df"}) || retired != wantRetired {
		t.Fatalf("wrong: %v %+v\n%q\nwant\n%q", err, c, retired, wantRetired)
	}

	replacement := item(t, fact.Successor("The orders table is refreshed nightly"), false, later)
	superseded, c, err := memory.Confirm(content, fact, "changed", replacement, "", later)
	wantSuperseded := strings.Replace(content, "- The orders table is refreshed hourly\n  `md6f04ab · fact · from: agent, 2026-03-02 · checked: 2026-03-02 · recheck: 2026-06`",
		"- The orders table is refreshed nightly\n  `"+replacement.ID+" · fact · from: agent, 2026-07-02 · checked: 2026-07-02 · recheck: 2026-10`", 1) +
		"\n## Retired\n- The orders table is refreshed hourly\n  `md6f04ab · retired: 2026-07-02 · replaced by: " + replacement.ID + " · reason: confirmed changed`\n"
	if err != nil || c != (memory.Confirmation{Outcome: "superseded", ID: replacement.ID}) || superseded != wantSuperseded {
		t.Fatalf("changed: %v %+v\n%q\nwant\n%q", err, c, superseded, wantSuperseded)
	}

	successor := hand.Successor("Hand-written item, corrected")
	if successor.Kind != "fact" || successor.Topic != "Releases" {
		t.Fatalf("a hand-written item's successor is %+v", successor)
	}
	disputing := item(t, successor, false, later)
	disputed, c, err := memory.Confirm(content, hand, "changed", disputing, "", later)
	if err != nil || c != (memory.Confirmation{Outcome: "disputed", ID: disputing.ID}) || !strings.Contains(disputed, "- Hand-written item\n- Hand-written item, corrected\n  `"+disputing.ID+" · fact · from: agent, 2026-07-02 · checked: 2026-07-02 · recheck: 2026-10 · disputes: "+hand.ID+"`") {
		t.Fatalf("changed on a pinned item: %v %+v\n%s", err, c, disputed)
	}

	if _, _, err := memory.Confirm(content, fact, "maybe", memory.Item{}, "", later); !errors.Is(err, memory.ErrResult) {
		t.Fatalf("unknown result: %v", err)
	}
	if _, _, err := memory.Confirm(content, fact, "wrong", memory.Item{}, "see `notes`", later); !errors.Is(err, memory.ErrReason) {
		t.Fatalf("reason with a backtick: %v", err)
	}
}

func TestParseKeepsEditedAndHandWrittenItemsPinned(t *testing.T) {
	content := strings.ReplaceAll(strings.Replace(remembered, "refreshed hourly", "refreshed every hour", 1), "\n", "\r\n") + "* Starred item\r\n- \r\n"
	doc := memory.Parse(content)
	edited, ok := doc.Active("md6f04ab")
	if !ok || !edited.Pinned || edited.Text != "The orders table is refreshed every hour" || edited.Kind != "fact" || edited.From != "agent" {
		t.Fatalf("edited agent item: %+v", edited)
	}
	if preference, _ := doc.Active("m7bd71df"); preference.Pinned || preference.Topic != "Preferences" || preference.Recheck != "2028-03" {
		t.Fatalf("agent item: %+v", preference)
	}
	decision, _ := doc.Active("mb7d967f")
	if !decision.Pinned || decision.From != "you" || decision.Via != "slack" || decision.Anchor != "docs/releasing.md · branches" {
		t.Fatalf("user-directed item: %+v", decision)
	}
	starred, ok := doc.Active(memory.ItemID("Starred item"))
	if !ok || !starred.Pinned || starred.Kind != "" || starred.Topic != "Releases" {
		t.Fatalf("hand-written item: %+v", starred)
	}
	if got := doc.Topic("releases", 5); len(got) != 2 || got[0].ID != starred.ID || got[1].ID != "mb7d967f" {
		t.Fatalf("topic, most recent first: %+v", got)
	}
}

func TestListMarksStaleAndDisputedItemsAndRecentChanges(t *testing.T) {
	content := `# Memory

## Facts
- Old fact
  ` + "`m1111111 · fact · from: agent, 2026-01-01 · checked: 2026-01-01 · recheck: 2026-04`" + `
- Fresh fact
  ` + "`m2222222 · fact · from: agent, 2026-03-30 · checked: 2026-03-30 · recheck: 2026-06 · disputes: m3333333`" + `
- Hand-written fact

## Retired
- Long ago
  ` + "`m4444444 · retired: 2026-02-01 · replaced by: m1111111`" + `
- Recently wrong
  ` + "`m5555555 · retired: 2026-03-20 · reason: checked the notes`" + `
- Recently replaced
  ` + "`m6666666 · retired: 2026-04-01 · replaced by: m2222222 · reason: confirmed changed`" + `
- Replaced by a retired item
  ` + "`m7777777 · retired: 2026-04-02 · replaced by: m5555555`" + `
`
	items, changed := memory.List(content, time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC))
	if len(items) != 3 || !items[0].Stale || items[0].Disputed || items[1].Stale || !items[1].Disputed || items[2].Stale || items[2].Disputed {
		t.Fatalf("items: %+v", items)
	}
	want := []memory.Change{
		{Old: "Recently replaced", New: "Fresh fact", ID: "m2222222", Date: "2026-04-01", Reason: "confirmed changed"},
		{Old: "Replaced by a retired item", ID: "m5555555", Date: "2026-04-02"},
	}
	slices.Reverse(want)
	if !slices.Equal(changed, want) {
		t.Fatalf("changed %+v, want %+v", changed, want)
	}
	if items, changed := memory.List("", day); items == nil || len(items) != 0 || changed != nil {
		t.Fatalf("an empty file lists %#v and %#v", items, changed)
	}
}

func TestObservationsTheFormatCannotHoldAreRefused(t *testing.T) {
	for _, o := range []memory.Observation{
		{Text: "x", Kind: "opinion"},
		{Text: "", Kind: "fact"},
		{Text: "two\nlines", Kind: "fact"},
		{Text: strings.Repeat("é", 501), Kind: "fact"},
		{Text: "x", Kind: "fact", Topic: "retired"},
		{Text: "x", Kind: "fact", Topic: strings.Repeat("t", 81)},
		{Text: "x", Kind: "fact", Anchor: "notes/`a`.md"},
		{Text: "x", Kind: "fact", Anchor: strings.Repeat("a", 301)},
	} {
		want := memory.ErrLine
		if o.Kind == "opinion" {
			want = memory.ErrKind
		}
		if _, err := o.Item(false, day); !errors.Is(err, want) {
			t.Errorf("%+v: %v, want %v", o, err, want)
		}
	}
	it := item(t, memory.Observation{Text: strings.Repeat("é", 500), Kind: "commitment", Topic: " ### Promises "}, true, day)
	if it.Topic != "Promises" || it.From != "you" || it.Date != "2026-03-02" || it.Recheck != "2026-04" || it.ID != memory.ItemID(strings.Repeat("é", 500)) {
		t.Fatalf("item: %+v", it)
	}
	if !memory.ValidReason(strings.Repeat("r", 300)) || memory.ValidReason(strings.Repeat("r", 301)) || memory.ValidReason("a\tb") {
		t.Fatal("reason limits")
	}
}

func TestHeaderNamesTheProjectThatOwnsTheFile(t *testing.T) {
	if owner, ok := memory.Owner(memory.Header("example.com/team/repo")); !ok || owner != "example.com/team/repo" {
		t.Fatalf("owner %q %v", owner, ok)
	}
	if _, ok := memory.Owner(memory.Header("")); ok {
		t.Fatal("core memory has no project")
	}
	if id := memory.ItemID("The orders table is refreshed hourly"); id != "md6f04ab" {
		t.Fatalf("item IDs changed: %s", id)
	}
}
