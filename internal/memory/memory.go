// Package memory is the agent memory format: memory.md, a Markdown note of
// items filed under topic headings, and how items are added, confirmed and
// retired in it. It holds no storage, permissions or search; the host reads and
// writes the note, decides who may, and refuses credentials before an item is
// made, since the format cannot tell them from other text.
package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Each item is a bullet, followed by a metadata line when an agent wrote it. The
// ID is derived from the text the agent wrote, so a later edit by the owner is
// detectable: an edited or hand-written bullet is pinned and is never rewritten,
// retired or replaced. A replaced item moves to the Retired section, so
// remembering it again is a duplicate.
const (
	Path    = "memory.md"
	Retired = "Retired" // the topic of replaced and wrong items, kept last
	// A full recall lists the changes of this many recent days.
	changedDays = 30
)

var topics = map[string]string{"decision": "Decisions", "fact": "Facts", "preference": "Preferences", "commitment": "Commitments", "lesson": "Lessons"}

// Months until an item needs a recheck; environment facts drift fastest.
var recheckMonths = map[string]int{"preference": 24, "decision": 6, "lesson": 6, "fact": 3, "commitment": 1}

var (
	itemMeta    = regexp.MustCompile("^  `(m[0-9a-f]{7}) · ([a-z]+) · from: (you|agent), ([0-9]{4}-[0-9]{2}-[0-9]{2}) · checked: ([0-9]{4}-[0-9]{2}-[0-9]{2}) · recheck: ([0-9]{4}-[0-9]{2})(?: · via: ([a-z]+))?(?: · disputes: (m[0-9a-f]{7}))?(?: · anchor: ([^`]+))?`\\s*$")
	retiredMeta = regexp.MustCompile("^  `(m[0-9a-f]{7}) · retired: ([0-9]{4}-[0-9]{2}-[0-9]{2})(?: · replaced by: (m[0-9a-f]{7}))?(?: · reason: ([^`]+))?`\\s*$")
)

// The format refuses an observation or confirmation it cannot hold with one of
// these errors. Their messages are written for the agent that sent it.
var (
	ErrKind   = errors.New("Kind must be decision, fact, preference, commitment or lesson")
	ErrLine   = errors.New("Text, topic and anchor must each be one line: text up to 500 characters, topic up to 80 and not Retired, anchor up to 300 without backticks")
	ErrResult = errors.New("Result must be holds, changed or wrong")
	ErrReason = errors.New("Reason must be one line up to 300 characters, without backticks")
)

// An Observation is what an agent asks to remember.
type Observation struct {
	Text   string `json:"text" jsonschema:"One durable observation on a single line, at most 500 characters"`
	Kind   string `json:"kind" jsonschema:"decision, fact, preference, commitment or lesson; preference is what the user wants from you, whether stated or inferred"`
	Topic  string `json:"topic,omitempty" jsonschema:"Heading to file it under; defaults to the kind, for example Decisions"`
	Anchor string `json:"anchor,omitempty" jsonschema:"Optional source the item depends on, for example path@commit or a note path"`
}

// An Item is one current memory item.
type Item struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Kind     string `json:"kind,omitempty"`
	Topic    string `json:"topic,omitempty"`
	From     string `json:"from"`
	Date     string `json:"date,omitempty"`
	Checked  string `json:"checked,omitempty"`
	Recheck  string `json:"recheck,omitempty"`
	Via      string `json:"via,omitempty"` // the messaging client an agent remembered it in, such as slack
	Disputes string `json:"disputes,omitempty"`
	Anchor   string `json:"anchor,omitempty"`
	Pinned   bool   `json:"pinned"`
	Stale    bool   `json:"stale,omitempty"`
	Disputed bool   `json:"disputed,omitempty"`
	Rank     int    `json:"rank,omitempty"` // position in a host's search results; the format never sets it
}

// A Change is an item under Retired: the text it had, and the item that replaced
// it, if any.
type Change struct {
	Old    string `json:"old"`
	New    string `json:"new,omitempty"`
	ID     string `json:"id,omitempty"`
	Date   string `json:"date"`
	Reason string `json:"reason,omitempty"`
}

// Added is what Add did with one item.
type Added struct {
	ID        string `json:"id"`
	Duplicate bool   `json:"duplicate,omitempty"`
	Replaced  string `json:"replaced,omitempty"`
	Disputes  string `json:"disputes,omitempty"`
	Similar   string `json:"similar,omitempty"` // a current item this new one nearly repeats, when a host compares meanings
}

// A Confirmation is what Confirm recorded: renewed, pinned, retired, superseded
// or disputed, and the item that now stands for the confirmed one.
type Confirmation struct {
	Outcome string
	ID      string
}

// Item makes the item an observation records on today, written by the user when
// userDirected and otherwise by an agent. It refuses an unknown kind with ErrKind
// and text, a topic or an anchor the format cannot hold with ErrLine.
func (o Observation) Item(userDirected bool, today time.Time) (Item, error) {
	from := "agent"
	if userDirected {
		from = "you"
	}
	item := Item{Text: strings.TrimSpace(o.Text), Kind: o.Kind, Topic: strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(o.Topic), "#")), Anchor: strings.TrimSpace(o.Anchor), From: from}
	topic, ok := topics[item.Kind]
	switch {
	case !ok:
		return item, ErrKind
	case !Line(item.Text, 500) || !Line(item.Topic, 80) || !Line(item.Anchor, 300) || item.Text == "" || strings.Contains(item.Anchor, "`") || strings.EqualFold(item.Topic, Retired):
		return item, ErrLine
	}
	if item.Topic == "" {
		item.Topic = topic
	}
	item.ID = ItemID(item.Text)
	item.renew(today)
	item.Date = item.Checked
	return item, nil
}

// Successor is the observation that replaces item with text: one of the same
// kind under the same topic. A hand-written item has no kind, so its successor
// is a fact.
func (item Item) Successor(text string) Observation {
	kind := item.Kind
	if topics[kind] == "" {
		kind = "fact"
	}
	return Observation{Text: text, Kind: kind, Topic: item.Topic}
}

func (item *Item) renew(today time.Time) {
	months := recheckMonths[item.Kind]
	if months == 0 {
		months = recheckMonths["fact"]
	}
	item.Checked, item.Recheck = today.Format(time.DateOnly), today.AddDate(0, months, 0).Format("2006-01")
}

// Line reports whether value is valid UTF-8 of at most limit characters with no
// line break or other control character.
func Line(value string, limit int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit && !strings.ContainsFunc(value, unicode.IsControl)
}

// ValidReason reports whether reason fits a retired item's metadata line.
func ValidReason(reason string) bool {
	return Line(reason, 300) && !strings.Contains(reason, "`")
}

// ItemID is the ID of an item with text as an agent wrote it.
func ItemID(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "m" + hex.EncodeToString(sum[:4])[:7]
}

// Header starts a new memory file: core memory, or the memory of the project
// with key.
func Header(key string) string {
	title := "# Memory"
	if key != "" {
		title += ": " + key
	}
	return title + "\n\nItems your agents remember. Edit or remove any item; an item you write or change is yours, and agents never rewrite it.\n"
}

// Owner returns the project key a memory file's title names, if it names one.
func Owner(content string) (string, bool) {
	first, _, _ := strings.Cut(content, "\n")
	return strings.CutPrefix(strings.TrimSpace(first), "# Memory: ")
}

// List returns a memory file's current items, each marked stale once now reaches
// its recheck month and disputed when it disputes or is disputed by another, and
// the items retired in the last 30 days with an ID, newest first.
func List(content string, now time.Time) ([]Item, []Change) {
	items, changed := []Item{}, []Change(nil)
	parsed := Parse(content)
	month, since := now.Format("2006-01"), now.AddDate(0, 0, -changedDays).Format(time.DateOnly)
	disputed := map[string]bool{}
	for _, e := range parsed.entries {
		if e.retired == nil && e.item.Disputes != "" {
			disputed[e.item.ID], disputed[e.item.Disputes] = true, true
		}
	}
	for _, e := range parsed.entries {
		if e.retired != nil {
			if change := *e.retired; change.ID != "" && change.Date >= since {
				if replacement, ok := parsed.Active(change.ID); ok {
					change.New = replacement.Text
				}
				changed = append(changed, change)
			}
			continue
		}
		item := e.item
		item.Stale, item.Disputed = item.Recheck != "" && month >= item.Recheck, disputed[item.ID]
		items = append(items, item)
	}
	slices.Reverse(changed)
	return items, changed
}

type entry struct {
	item    Item
	retired *Change // entries under the Retired heading
	line    int     // index of the bullet
	lines   int     // 2 with a metadata line
}

// A Doc is a parsed memory file.
type Doc struct{ entries []entry }

// Parse reads every bullet of a memory file. A bullet without a valid metadata
// line, or whose text no longer matches its ID, is the user's and pinned.
func Parse(content string) *Doc {
	lines, doc, topic := strings.Split(content, "\n"), &Doc{}, ""
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			topic = strings.TrimSpace(heading)
			continue
		}
		text, ok := strings.CutPrefix(line, "- ")
		if !ok {
			text, ok = strings.CutPrefix(line, "* ")
		}
		if text = strings.TrimSpace(text); !ok || text == "" {
			continue
		}
		e := entry{line: i, lines: 1, item: Item{ID: ItemID(text), Text: text, Topic: topic, From: "you", Pinned: true}}
		next := ""
		if i+1 < len(lines) {
			next = strings.TrimSuffix(lines[i+1], "\r")
		}
		if strings.EqualFold(topic, Retired) {
			e.retired = &Change{Old: text}
			if m := retiredMeta.FindStringSubmatch(next); m != nil {
				e.item.ID, e.retired.Date, e.retired.ID, e.retired.Reason, e.lines = m[1], m[2], m[3], m[4], 2
			}
		} else if m := itemMeta.FindStringSubmatch(next); m != nil {
			it := &e.item
			it.ID, it.Kind, it.From, it.Date, it.Checked, it.Recheck, it.Via, it.Disputes, it.Anchor = m[1], m[2], m[3], m[4], m[5], m[6], m[7], m[8], m[9]
			it.Pinned, e.lines = it.From == "you" || it.ID != ItemID(text), 2
		}
		doc.entries = append(doc.entries, e)
		i += e.lines - 1
	}
	return doc
}

func (d *Doc) find(id string) (entry, bool) {
	for _, e := range d.entries {
		if e.item.ID == id {
			return e, true
		}
	}
	return entry{}, false
}

// Find returns the item with the ID, retired ones included.
func (d *Doc) Find(id string) (Item, bool) {
	e, ok := d.find(id)
	return e.item, ok
}

// Active returns the current item with the ID.
func (d *Doc) Active(id string) (Item, bool) {
	e, ok := d.find(id)
	return e.item, ok && e.retired == nil
}

// Topic returns at most limit current items under a heading, most recent first.
func (d *Doc) Topic(name string, limit int) []Item {
	out := []Item{}
	for _, e := range slices.Backward(d.entries) {
		if e.retired == nil && strings.EqualFold(e.item.Topic, name) && len(out) < limit {
			out = append(out, e.item)
		}
	}
	return out
}

// Add files each new item at the end of its topic section, or in place of the
// agent item replaces names for its ID, and leaves every other line as it was;
// the replaced item moves to Retired. A pinned item is never replaced: the new
// item disputes it instead. An item already in the file, retired or not, is a
// duplicate. Empty content starts from header.
func Add(content, header string, items []Item, replaces map[string]string, today time.Time) (string, []Added) {
	if content == "" {
		content = header
	}
	out := make([]Added, 0, len(items))
	for _, item := range items {
		doc := Parse(content)
		if _, known := doc.find(item.ID); known {
			out = append(out, Added{ID: item.ID, Duplicate: true})
			continue
		}
		result := Added{ID: item.ID}
		target, ok := doc.Active(replaces[item.ID])
		switch {
		case ok && target.Pinned:
			item.Disputes, result.Disputes = target.ID, target.ID
			content = insertLines(content, item.Topic, itemLines(item))
		case ok:
			result.Replaced = target.ID
			e, _ := doc.find(target.ID)
			content = replaceEntry(content, e, itemLines(item))
			content = insertLines(content, Retired, retiredLines(target, item.ID, "replaced by a newer observation", today))
		default:
			content = insertLines(content, item.Topic, itemLines(item))
		}
		out = append(out, result)
	}
	return content, out
}

// Confirm records whether target, a current item of content, still holds:
// holds renews it, wrong retires it with reason, and changed replaces it with
// replacement, the item its Successor makes. The user's pinned items are never
// rewritten: holds and wrong leave them, and a change to one is added as an item
// that disputes it.
func Confirm(content string, target Item, result string, replacement Item, reason string, today time.Time) (string, Confirmation, error) {
	switch {
	case result != "holds" && result != "changed" && result != "wrong":
		return content, Confirmation{}, ErrResult
	case !ValidReason(reason):
		return content, Confirmation{}, ErrReason
	}
	e, _ := Parse(content).find(target.ID)
	switch {
	case result == "holds" && e.lines == 1:
		return content, Confirmation{Outcome: "pinned", ID: target.ID}, nil // Hand-written items have no recheck date.
	case result == "holds":
		target.renew(today)
		return replaceEntry(content, e, itemLines(target)), Confirmation{Outcome: "renewed", ID: target.ID}, nil
	case result == "wrong" && target.Pinned:
		return content, Confirmation{Outcome: "pinned", ID: target.ID}, nil
	case result == "wrong":
		content = replaceEntry(content, e, nil)
		return insertLines(content, Retired, retiredLines(target, "", reason, today)), Confirmation{Outcome: "retired", ID: target.ID}, nil
	}
	item := replacement
	if reason == "" {
		reason = "confirmed changed"
	}
	_, known := Parse(content).find(item.ID)
	switch {
	case target.Pinned && known:
		return content, Confirmation{Outcome: "pinned", ID: target.ID}, nil
	case target.Pinned:
		item.Disputes = target.ID
		return insertLines(content, item.Topic, itemLines(item)), Confirmation{Outcome: "disputed", ID: item.ID}, nil
	case known:
		content = replaceEntry(content, e, nil) // The replacement is already remembered.
	default:
		content = replaceEntry(content, e, itemLines(item))
	}
	return insertLines(content, Retired, retiredLines(target, item.ID, reason, today)), Confirmation{Outcome: "superseded", ID: item.ID}, nil
}

func itemLines(item Item) []string {
	meta := "  `" + item.ID + " · " + item.Kind + " · from: " + item.From + ", " + item.Date + " · checked: " + item.Checked + " · recheck: " + item.Recheck
	// Before disputes and anchor: an anchor may itself contain " · ".
	if item.Via != "" {
		meta += " · via: " + item.Via
	}
	if item.Disputes != "" {
		meta += " · disputes: " + item.Disputes
	}
	if item.Anchor != "" {
		meta += " · anchor: " + item.Anchor
	}
	return []string{"- " + item.Text, meta + "`"}
}

func retiredLines(item Item, replacedBy, reason string, today time.Time) []string {
	meta := "  `" + item.ID + " · retired: " + today.Format(time.DateOnly)
	if replacedBy != "" {
		meta += " · replaced by: " + replacedBy
	}
	if reason != "" {
		meta += " · reason: " + reason
	}
	return []string{"- " + item.Text, meta + "`"}
}

func replaceEntry(content string, e entry, with []string) string {
	lines := strings.Split(content, "\n")
	return strings.Join(slices.Concat(lines[:e.line], with, lines[e.line+e.lines:]), "\n")
}

// insertLines appends lines to a topic section. A new section goes before
// Retired, which stays last.
func insertLines(content, topic string, entry []string) string {
	lines := strings.Split(content, "\n")
	start, retired := -1, -1
	for i, line := range lines {
		heading, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "## ")
		if heading = strings.TrimSpace(heading); ok && start < 0 && strings.EqualFold(heading, topic) {
			start = i
		}
		if ok && retired < 0 && strings.EqualFold(heading, Retired) {
			retired = i
		}
	}
	if start < 0 {
		at, section := len(lines), slices.Concat([]string{"", "## " + topic}, entry)
		if retired >= 0 {
			at = retired
		}
		blank := at
		for blank > 0 && strings.TrimSpace(lines[blank-1]) == "" {
			blank--
		}
		if retired >= 0 && blank == at {
			section = append(section, "") // Keep Retired a separate paragraph.
		}
		return strings.Join(slices.Concat(lines[:blank], section, lines[blank:]), "\n")
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") || strings.HasPrefix(lines[i], "# ") {
			end = i
			break
		}
	}
	for end > start+1 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return strings.Join(slices.Concat(lines[:end], entry, lines[end:]), "\n")
}
