package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"forgetmenote/internal/auth"
	"forgetmenote/internal/automation"
	"forgetmenote/internal/backups"
	"forgetmenote/internal/catalog"
	"forgetmenote/internal/chat"
	"forgetmenote/internal/connectors"
	"forgetmenote/internal/decision"
	"forgetmenote/internal/filestate"
	"forgetmenote/internal/knowledge"
	"forgetmenote/internal/pg"
	"forgetmenote/internal/quicknotes"

	"github.com/jackc/pgx/v5"
)

// leftoverArea describes the files one state area of the file-based release
// leaves in the data directory after import-files copied them into the
// database, which no release reads again.
type leftoverArea struct {
	// holds names what holds the area's state in the database now.
	holds string
	// walk lists directories only this area kept: each of their files is
	// reported, and one the import did not read stays unless spare says it
	// holds no state.
	walk []string
	// skip lists directories under walk that the current release keeps.
	skip []string
	// extra lists more files to report beside those the import read.
	extra func(src *filestate.Source, read []string) []string
	// held reports which of the files the import read the database holds
	// exactly as they have them; nil keeps them all.
	held func(ctx context.Context, tx pgx.Tx, db, scratch *pg.DB, read []string) (map[string]bool, error)
	// spare explains why rel, a file the import did not read, holds nothing
	// the database lacks: a lock, a temporary a crash left or a migration
	// baseline. It is given what held reported. "" keeps rel.
	spare func(rel string, held map[string]bool) string
	// proven says that spare files go only once the database shows that it
	// imported this directory (catalog.ImportedFrom).
	proven bool
	// prune lists the directories, as path.Match patterns, removed once
	// removing their files empties them.
	prune []string
}

const (
	lockOrTemporary = "a lock or an unfinished write's temporary of the file-based release, which holds no state"
	keptUnread      = "no import reads it, so it is not state the database holds; it stays"
	notHeld         = "the database does not hold its records as this file has them: they changed in the database after the import, or the file was written after the import or never imported; it stays"
)

// leftoverAreas lists the areas of stateAreas the cleanup covers, by name.
// Source jobs and repository sources are not among them: their files are blob
// objects that a data directory serving as the blob store still holds, beside
// each gateway's caches.
var leftoverAreas = map[string]leftoverArea{
	"catalog": {
		holds:  "the catalog document with its catalog_activity and catalog_logos rows",
		held:   catalog.HeldFiles,
		proven: true,
		extra: func(src *filestate.Source, _ []string) []string {
			entries, _ := src.Entries(".")
			var names []string
			for _, e := range entries {
				if e.Type().IsRegular() && (e.Name() == "catalog.v1.json" || strings.HasPrefix(e.Name(), "catalog.pre-") && strings.HasSuffix(e.Name(), ".json")) {
					names = append(names, e.Name())
				}
			}
			return names
		},
		spare: func(rel string, _ map[string]bool) string {
			return "a migration baseline that the file-based release kept of an older catalog version; storage rollback is retired and no release reads it"
		},
	},
	"knowledge": {
		holds: "the notebook's knowledge documents and knowledge_vectors rows",
		held:  knowledge.HeldFiles,
		walk:  []string{"owner-state"},
		extra: func(src *filestate.Source, read []string) []string {
			var names []string
			for _, rel := range read {
				if legacy, ok := strings.CutSuffix(rel, "/cache/semantic.bin"); ok {
					if info, err := src.Lstat(legacy + "/cache/semantic.json"); err == nil && info.Mode().IsRegular() {
						names = append(names, legacy+"/cache/semantic.json")
					}
				}
			}
			return names
		},
		spare: func(rel string, held map[string]bool) string {
			if legacy, ok := strings.CutSuffix(rel, "/cache/semantic.json"); ok && held[legacy+"/cache/semantic.bin"] {
				return "older semantic vectors that the file-based release never read beside semantic.bin, whose vectors the database holds"
			}
			return ""
		},
		prune: []string{"projects/*/proposal-archive", "owner-state", "owner-state/*", "owner-state/*/cache", "owner-state/*/proposal-archive"},
	},
	"sign-in": {holds: "the oauth document", held: auth.HeldFiles},
	"chat": {
		holds: "chat_conversations rows",
		held:  chat.HeldFiles,
		walk:  []string{"chat"},
		spare: func(rel string, _ map[string]bool) string {
			if rel == "chat/.lock" || strings.HasPrefix(path.Base(rel), ".chat-") {
				return lockOrTemporary
			}
			return ""
		},
		prune: []string{"chat", "chat/users", "chat/users/*", "chat/users/*/conversations", "chat/users/*/conversations/*"},
	},
	"automations": {
		holds: "automation_records rows and the automation definitions document",
		held:  automation.HeldFiles,
		walk:  []string{"automations"},
		skip:  []string{"automations/python"},
		spare: func(rel string, _ map[string]bool) string {
			if strings.HasPrefix(path.Base(rel), ".pending-") {
				return lockOrTemporary
			}
			return ""
		},
		prune: []string{"automations/config"},
	},
	"quicknotes": {
		holds: "captures and capture_settings rows",
		held:  quicknotes.HeldFiles,
		walk:  []string{"quicknotes"},
		spare: func(rel string, _ map[string]bool) string {
			if rel == "quicknotes/quicknotes.lock" || strings.HasPrefix(path.Base(rel), ".quicknotes-") {
				return lockOrTemporary
			}
			return ""
		},
		prune: []string{"quicknotes", "quicknotes/*"},
	},
	"jev": {
		holds: "jev_usage and jev_records rows",
		held:  decision.HeldFiles,
		walk:  []string{"jev"},
		spare: func(rel string, _ map[string]bool) string {
			if rel == "jev/usage.lock" || strings.HasPrefix(path.Base(rel), ".usage-") || strings.HasPrefix(path.Base(rel), ".jev-") {
				return lockOrTemporary
			}
			return ""
		},
		prune: []string{"jev", "jev/*"},
	},
	"managed backups": {holds: "the backups document", held: backups.HeldFiles, walk: []string{"managed-backups"}, prune: []string{"managed-backups"}},
}

// leftover is one line of the report.
type leftover struct {
	Path     string `json:"path"`
	Area     string `json:"area"`
	Bytes    int64  `json:"bytes"`
	Modified string `json:"modified,omitempty"`
	Status   string `json:"status"`
	Reason   string `json:"reason"`
	remove   bool
	// read marks a file the import read.
	read bool
	// proven marks a file that goes only once the database shows that it
	// imported this directory.
	proven bool
}

// runLeftovers runs admin storage leftovers: it reports, and with -apply
// removes, the file-based release's state files whose records the database
// holds exactly as they have them. Which files those are, the importers
// themselves decide: each area is imported again into a scratch org of a
// transaction that is rolled back, every file it reads is one an import
// reads, and each area's HeldFiles compares the rows the scratch import
// wrote with the instance's own. A record the database lacks or changed
// since keeps its file, and an area the import would refuse today keeps
// every file. Migration baselines, which hold no record, go only once the
// database shows it imported this directory (catalog.ImportedFrom). Nothing
// the current release, a capture, a restore or the backup worker reads is
// among them, and export-files writes the state back from the database for
// a rollback.
func runLeftovers(args []string, stdout io.Writer) error {
	usage := errors.New("usage: forgetmenote admin storage leftovers [-data DIR] [-apply] (-apply needs the instance stopped)")
	flags := flag.NewFlagSet("admin storage leftovers", flag.ContinueOnError)
	data := flags.String("data", env("DATA_DIR", "/data"), "instance data directory")
	apply := flags.Bool("apply", false, "remove the files the report lists as removable; without it nothing changes")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usage
	}
	ctx := context.Background()
	db, dir, config, err := stateDatabase(ctx, flags, *data)
	if err != nil {
		return err
	}
	defer db.Close()
	// Holding catalog.lock keeps every process of any release, a file-based
	// one included, away from the directory while files go. A report only
	// reads files no current gateway reads or writes.
	src, err := filestate.OpenSource(dir)
	if err != nil && !*apply {
		src, err = filestate.Inspect(dir)
	}
	if err != nil {
		return err
	}
	defer src.Close()

	var suffix [8]byte
	rand.Read(suffix[:])
	scratch := &pg.DB{Pool: db.Pool, Org: "leftovers-" + hex.EncodeToString(suffix[:]), Holder: db.Holder}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = scratch.RequireEmpty(ctx, tx); err != nil {
		return err
	}
	var found []leftover
	seen := map[string]bool{}
	add := func(l leftover) {
		if seen[l.Path] {
			return
		}
		seen[l.Path] = true
		if info, err := src.Lstat(l.Path); err == nil {
			l.Bytes, l.Modified = info.Size(), info.ModTime().UTC().Format(time.RFC3339)
		}
		found = append(found, l)
	}
	var pruned []string
	catalogRead := false
	rules := maps.Clone(leftoverAreas)
	rules["personal connections"] = leftoverArea{holds: "personal_credentials rows", held: connectors.PersonalFiles{Config: config.Integrations.Personal}.HeldFiles,
		walk: []string{"personal-connections"}, prune: []string{"personal-connections"}}
	for _, area := range stateAreas(config) {
		rule, ok := rules[area.name]
		if !ok || area.name == "knowledge" && !catalogRead {
			// Knowledge finds its directories in the imported catalog.
			continue
		}
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		_, loadErr := area.load(ctx, scratch, savepoint, src)
		read := src.Taken()
		if loadErr == nil {
			loadErr = savepoint.Commit(ctx)
		} else {
			savepoint.Rollback(ctx)
		}
		if area.name == "catalog" {
			catalogRead = loadErr == nil && slices.Contains(read, "catalog.json")
		}
		var held map[string]bool
		if loadErr == nil {
			if held, err = rule.held(ctx, tx, db, scratch, read); err != nil {
				return fmt.Errorf("compare %s: %w", area.name, err)
			}
		}
		candidates := slices.Clone(read)
		for _, root := range rule.walk {
			candidates = append(candidates, walkFiles(src, root, rule.skip)...)
		}
		if rule.extra != nil && loadErr == nil {
			candidates = append(candidates, rule.extra(src, read)...)
		}
		slices.Sort(candidates)
		for _, rel := range slices.Compact(candidates) {
			l := leftover{Path: rel, Area: area.name, Status: "kept", read: slices.Contains(read, rel)}
			switch {
			case loadErr != nil:
				l.Reason = "the import refuses this area today, so none of its files is removed: " + loadErr.Error()
			case slices.Contains(read, rel) && held[rel]:
				l.remove, l.Reason = true, "the database holds it exactly as this file has it, in "+rule.holds+", which this release reads instead"
			case slices.Contains(read, rel):
				l.Reason = notHeld
			case rule.spare != nil && rule.spare(rel, held) != "":
				l.remove, l.proven, l.Reason = true, rule.proven, rule.spare(rel, held)
			default:
				l.Reason = keptUnread
			}
			add(l)
		}
		pruned = append(pruned, rule.prune...)
	}
	proof := ""
	if slices.ContainsFunc(found, func(l leftover) bool { return l.proven }) {
		var proofErr error
		if !catalogRead {
			proofErr = errors.New("catalog.json is gone or the import refuses it, so nothing shows that this database imported this directory")
		} else if receipt, err := catalog.ImportedFrom(ctx, tx, db, scratch); err != nil {
			proofErr = err
		} else {
			proof = fmt.Sprintf("the database keeps receipt %d of %s, the newest of catalog.json, as the import wrote it", receipt.ID, receipt.Time.UTC().Format(time.RFC3339))
		}
		if proofErr != nil {
			proof = "not shown: " + proofErr.Error()
			for i := range found {
				if found[i].proven {
					found[i].remove, found[i].Reason = false, "it goes only once the database shows that it imported this directory, which is "+proof
				}
			}
		}
	}
	if err = tx.Rollback(ctx); err != nil {
		return err
	}
	// The knowledge area finds its files through catalog.json, so it stays
	// while any of them does.
	if slices.ContainsFunc(found, func(l leftover) bool { return l.Area == "knowledge" && l.read && !l.remove }) {
		for i := range found {
			if found[i].Path == "catalog.json" && found[i].remove {
				found[i].remove, found[i].Reason = false, "the knowledge files that stay are found through it"
			}
		}
	}
	// The catalog goes last, catalog.json at the very end, so a cleanup that
	// stopped part way runs again with its proof.
	slices.SortStableFunc(found, func(a, b leftover) int {
		rank := func(l leftover) int {
			switch {
			case l.Path == "catalog.json":
				return 2
			case l.Area == "catalog":
				return 1
			}
			return 0
		}
		return rank(a) - rank(b)
	})
	out := json.NewEncoder(stdout)
	var removed, kept int
	var bytes int64
	var failed []error
	for i := range found {
		l := &found[i]
		if l.remove && l.Area == "catalog" && len(failed) > 0 {
			l.remove, l.Reason = false, "an earlier removal failed, and a cleanup run again needs the catalog's files"
		}
		if l.remove {
			l.Status = "would remove"
			if *apply {
				if err := src.Remove(l.Path); err != nil {
					l.Status, l.Reason = "removal failed", err.Error()
					failed = append(failed, fmt.Errorf("%s: %w", l.Path, err))
				} else {
					l.Status = "removed"
				}
			}
		}
		if l.Status == "kept" || l.Status == "removal failed" {
			kept++
		} else {
			removed++
			bytes += l.Bytes
		}
		if err := out.Encode(l); err != nil {
			return err
		}
	}
	if *apply {
		pruneEmpty(src, found, pruned)
	}
	summary := map[string]any{"remove": removed, "bytes": bytes, "kept": kept, "proof": proof, "applied": *apply}
	if err := out.Encode(map[string]any{"summary": summary}); err != nil {
		return err
	}
	return errors.Join(failed...)
}

// walkFiles lists the regular files and symbolic links under root, outside
// skip.
func walkFiles(src *filestate.Source, root string, skip []string) []string {
	var files []string
	_ = src.Walk(root, func(rel string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if slices.Contains(skip, rel) {
				return fs.SkipDir
			}
			return nil
		}
		files = append(files, rel)
		return nil
	})
	return files
}

// pruneEmpty removes the directories that patterns match and the removal
// emptied, deepest first; a directory that still holds anything stays.
func pruneEmpty(src *filestate.Source, found []leftover, patterns []string) {
	dirs := map[string]bool{}
	for _, l := range found {
		if l.Status != "removed" {
			continue
		}
		for dir := path.Dir(l.Path); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	ordered := slices.Collect(maps.Keys(dirs))
	slices.SortFunc(ordered, func(a, b string) int { return strings.Count(b, "/") - strings.Count(a, "/") })
	for _, dir := range ordered {
		if slices.ContainsFunc(patterns, func(p string) bool { ok, _ := path.Match(p, dir); return ok }) {
			_ = src.Remove(dir)
		}
	}
}
