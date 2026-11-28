package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"forgetmenote/internal/pg"
)

// leftoverLine is one line of admin storage leftovers.
type leftoverLine struct {
	Path    string `json:"path"`
	Area    string `json:"area"`
	Bytes   int64  `json:"bytes"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Summary *struct {
		Remove  int    `json:"remove"`
		Bytes   int64  `json:"bytes"`
		Kept    int    `json:"kept"`
		Proof   string `json:"proof"`
		Applied bool   `json:"applied"`
	} `json:"summary"`
}

func leftoverLines(t *testing.T, out *bytes.Buffer) (map[string]leftoverLine, leftoverLine) {
	t.Helper()
	lines := map[string]leftoverLine{}
	var summary leftoverLine
	scanner := bufio.NewScanner(bytes.NewReader(out.Bytes()))
	for scanner.Scan() {
		var line leftoverLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("line %q: %v", scanner.Text(), err)
		}
		if line.Summary != nil {
			summary = line
			continue
		}
		lines[line.Path] = line
	}
	if summary.Summary == nil {
		t.Fatalf("no summary line in %q", out.String())
	}
	return lines, summary
}

// dataFiles lists every regular file under data by its slash path.
func dataFiles(t *testing.T, data string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(data, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(data, path)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

func writeDataFiles(t *testing.T, data string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(data, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// importedInstance is a data directory that import-files brought into its
// database, as a Postgres release then served it: the file-based release's
// files are still there, beside what the current release keeps.
func importedInstance(t *testing.T) string {
	t.Helper()
	data, _ := importedInstanceDB(t)
	return data
}

// importedInstanceDB is importedInstance with its database.
func importedInstanceDB(t *testing.T) (string, *pg.DB) {
	t.Helper()
	db := instanceDatabase(t, databaseURLFile(t, true))
	data := t.TempDir()
	t.Setenv("DATA_DIR", data)
	releaseAFiles(t, data)
	// What the file-based release left that it never read: migration
	// baselines of older catalog versions, semantic.json beside semantic.bin
	// and temporaries of writes a crash stopped.
	writeDataFiles(t, data, map[string]string{
		"catalog.pre-storage.json":          `{"version":8}`,
		"catalog.v1.json":                   `{}`,
		"projects/work/cache/semantic.json": `{}`,
		"chat/users/99f38206187c39b91ae7324caa868d59f5fcf3f90d9387c64343484bded4506c/conversations/358a699991d9e4e22ec3a8827b9b8c56/.chat-1": "partial",
		"jev/jobs/.jev-1":        "partial",
		"automations/.pending-1": "partial",
	})
	if err := runImportFiles(nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	return data, db
}

// The files the current release keeps in its data directory, which no
// cleanup touches.
var currentFiles = map[string]string{
	"catalog.lock":                     "",
	"admin.token":                      strings.Repeat("a", 40),
	"custom.css":                       "body{}",
	"exports/work.git/HEAD":            "ref: refs/heads/main\n",
	"blocks/0123":                      "block",
	"projects/work/note-map.json":      "{}",
	"projects/work/cache/history.json": "{}",
	"projects/fresh/note-map.json":     "{}",
	"automations/python/ready":         "",
	"cache/source-jobs/x/scratch":      "",
	"purge-receipts/r.json":            "{}",
}

// The cleanup removes exactly the files import-files copied into the
// database, and the file-based release's locks, temporaries and migration
// baselines beside them, once the database shows that it imported this
// directory. It keeps what the current release reads, the blob files of
// source jobs and repository sources, and files no import read. A dry run,
// the default, removes nothing.
func TestStorageLeftoversRemovesWhatTheImportCopied(t *testing.T) {
	data := importedInstance(t)
	leftovers := dataFiles(t, data)
	writeDataFiles(t, data, currentFiles)
	writeDataFiles(t, data, map[string]string{"managed-backups/notes.txt": "the operator's own file"})
	before := dataFiles(t, data)

	var out bytes.Buffer
	if err := runStorageAdmin([]string{"leftovers"}, &out); err != nil {
		t.Fatal(err)
	}
	lines, summary := leftoverLines(t, &out)
	if after := dataFiles(t, data); !slices.Equal(after, before) {
		t.Fatalf("a dry run changed the data directory:\n%v\n%v", before, after)
	}
	var removable []string
	for _, rel := range leftovers {
		// The fixture's catalog records no notebook on an owner, so no import
		// read owner-state/.
		if strings.HasPrefix(rel, "source-jobs/") || strings.HasPrefix(rel, "repository-sources/") || strings.HasPrefix(rel, "owner-state/") || rel == "catalog.lock" {
			continue
		}
		removable = append(removable, rel)
		line, ok := lines[rel]
		if !ok || line.Status != "would remove" || line.Reason == "" || line.Area == "" {
			t.Errorf("%s: %+v", rel, line)
		}
		info, _ := os.Stat(filepath.Join(data, rel))
		if info == nil || line.Bytes != info.Size() {
			t.Errorf("%s reported %d bytes", rel, line.Bytes)
		}
	}
	for rel, line := range lines {
		if !slices.Contains(removable, rel) && line.Status != "kept" {
			t.Errorf("%s would be removed: %+v", rel, line)
		}
	}
	for _, rel := range []string{"managed-backups/notes.txt", "owner-state/field/knowledge.json", "owner-state/field/cache/semantic.json"} {
		if kept := lines[rel]; kept.Status != "kept" {
			t.Errorf("a file no import read: %+v", kept)
		}
	}
	if s := summary.Summary; s.Remove != len(removable) || s.Kept != 3 || s.Applied || !strings.Contains(s.Proof, "receipt 8") {
		t.Fatalf("summary %+v for %d removable files", s, len(removable))
	}

	out.Reset()
	if err := runStorageAdmin([]string{"leftovers", "-apply"}, &out); err != nil {
		t.Fatal(err)
	}
	lines, summary = leftoverLines(t, &out)
	if !summary.Summary.Applied || summary.Summary.Remove != len(removable) {
		t.Fatalf("summary %+v", summary.Summary)
	}
	for _, rel := range removable {
		if lines[rel].Status != "removed" {
			t.Errorf("%s: %+v", rel, lines[rel])
		}
		if _, err := os.Lstat(filepath.Join(data, rel)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there: %v", rel, err)
		}
	}
	for rel, content := range currentFiles {
		if raw, err := os.ReadFile(filepath.Join(data, rel)); err != nil || string(raw) != content {
			t.Errorf("%s of the current release changed: %q, %v", rel, raw, err)
		}
	}
	for _, rel := range leftovers {
		if strings.HasPrefix(rel, "source-jobs/") || strings.HasPrefix(rel, "repository-sources/") {
			if _, err := os.Stat(filepath.Join(data, rel)); err != nil {
				t.Errorf("blob file %s: %v", rel, err)
			}
		}
	}
	for _, dir := range []string{"chat", "jev", "quicknotes", "personal-connections", "automations/config", "projects/work/proposal-archive"} {
		if _, err := os.Stat(filepath.Join(data, dir)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the emptied directory %s stays: %v", dir, err)
		}
	}
	for _, dir := range []string{"managed-backups", "owner-state/field/cache", "automations", "projects/work/cache"} {
		if _, err := os.Stat(filepath.Join(data, dir)); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}

	// The database still holds everything: an export writes it back.
	var exported bytes.Buffer
	if err := runExportFiles([]string{"-output", filepath.Join(t.TempDir(), "export")}, &exported); err != nil {
		t.Fatal(err)
	}
	for _, area := range readReport(t, &exported).Exported {
		if area.Files == 0 {
			t.Errorf("the export lost the %s area: %+v", area.Area, area)
		}
	}
	// Nothing is left to remove.
	out.Reset()
	if err := runStorageAdmin([]string{"leftovers", "-apply"}, &out); err != nil {
		t.Fatal(err)
	}
	if _, summary = leftoverLines(t, &out); summary.Summary.Remove != 0 {
		t.Fatalf("a second cleanup: %+v", summary.Summary)
	}
}

// Catalog files that this database did not import, as when a gateway
// started on a data directory nobody imported, or a file-based release
// changed the catalog after the import, stay, and so do the migration
// baselines beside them, which go only once the database shows that it
// imported the directory.
func TestStorageLeftoversKeepsFilesTheDatabaseDidNotImport(t *testing.T) {
	data := importedInstance(t)
	writeDataFiles(t, data, map[string]string{"catalog.lock": ""})
	raw, err := os.ReadFile(filepath.Join(data, "activity.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// The newest receipt as another instance, or a later run of the file-based
	// release, wrote it.
	changed := bytes.Replace(raw, []byte(`"id":8,"time":"2026`), []byte(`"id":8,"time":"2025`), 1)
	if bytes.Equal(changed, raw) {
		t.Fatal("the fixture's newest receipt moved")
	}
	if err = os.WriteFile(filepath.Join(data, "activity.jsonl"), changed, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = runStorageAdmin([]string{"leftovers", "-apply"}, &out); err != nil {
		t.Fatal(err)
	}
	lines, summary := leftoverLines(t, &out)
	for _, rel := range []string{"activity.jsonl", "catalog.json", "catalog.pre-storage.json", "catalog.v1.json"} {
		if _, err := os.Stat(filepath.Join(data, rel)); err != nil || lines[rel].Status != "kept" {
			t.Errorf("%s: %+v %v", rel, lines[rel], err)
		}
	}
	if reason := lines["catalog.v1.json"].Reason; !strings.Contains(reason, "receipt 8") || !strings.Contains(summary.Summary.Proof, "not shown") {
		t.Errorf("baseline kept for %q; proof %q", reason, summary.Summary.Proof)
	}
}

// Removing waits for the instance to stop, so no process of any release uses
// the data directory meanwhile; a dry run reads beside a serving gateway.
func TestStorageLeftoversApplyWaitsForTheInstanceToStop(t *testing.T) {
	data := importedInstance(t)
	lock, err := os.OpenFile(filepath.Join(data, "catalog.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	before := dataFiles(t, data)
	if err = runStorageAdmin([]string{"leftovers", "-apply"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("files were removed under a running process: %v", err)
	}
	var out bytes.Buffer
	if err = runStorageAdmin([]string{"leftovers"}, &out); err != nil {
		t.Fatal(err)
	}
	if _, summary := leftoverLines(t, &out); summary.Summary.Remove == 0 {
		t.Fatalf("a dry run beside a serving gateway found nothing: %+v", summary.Summary)
	}
	if after := dataFiles(t, data); !slices.Equal(after, before) {
		t.Fatal("the data directory changed")
	}
}

// An area whose files the import would refuse today keeps them all, and the
// other areas are still cleaned.
func TestStorageLeftoversKeepsAnAreaTheImportRefuses(t *testing.T) {
	data := importedInstance(t)
	writeDataFiles(t, data, map[string]string{"jev/unexpected.txt": "?"})
	var out bytes.Buffer
	if err := runStorageAdmin([]string{"leftovers", "-apply"}, &out); err != nil {
		t.Fatal(err)
	}
	lines, _ := leftoverLines(t, &out)
	for _, rel := range []string{"jev/usage.json", "jev/jobs/026ab639c21df8aa80e5789370a9db1b8b524b776fd8a0c2ba71efb377ecc7d9.json", "jev/unexpected.txt"} {
		if _, err := os.Stat(filepath.Join(data, rel)); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		if line := lines[rel]; line.Status != "kept" || !strings.Contains(line.Reason, "not judgment state") {
			t.Errorf("%s: %+v", rel, line)
		}
	}
	if _, err := os.Stat(filepath.Join(data, "oauth.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("another area was not cleaned: %v", err)
	}
}

// A notebook the file-based release kept on an owner has its knowledge under
// owner-state/ID; once imported, the files and their emptied directories go.
func TestStorageLeftoversRemovesAnOwnersKnowledge(t *testing.T) {
	instanceDatabase(t, databaseURLFile(t, true))
	data := t.TempDir()
	t.Setenv("DATA_DIR", data)
	releaseAFiles(t, data)
	raw, err := os.ReadFile(filepath.Join(data, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err = json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	state := envelope["data"].(map[string]any)
	state["projects"].(map[string]any)["field"] = map[string]any{"id": "field", "name": "Field", "members": map[string]string{"@local-admin": "owner"}}
	state["remoteProjects"] = map[string]string{"field": "http://127.0.0.1:9"}
	if raw, err = json.Marshal(envelope); err != nil {
		t.Fatal(err)
	}
	writeDataFiles(t, data, map[string]string{"catalog.json": string(raw)})
	if err = runImportFiles(nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = runStorageAdmin([]string{"leftovers", "-apply"}, &out); err != nil {
		t.Fatal(err)
	}
	lines, _ := leftoverLines(t, &out)
	for _, rel := range []string{"owner-state/field/knowledge.json", "owner-state/field/cache/semantic.json"} {
		if lines[rel].Status != "removed" {
			t.Errorf("%s: %+v", rel, lines[rel])
		}
	}
	if _, err = os.Stat(filepath.Join(data, "owner-state")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("owner-state stays: %v", err)
	}
}

// A file goes only when the database holds its records exactly as the file
// has them. A record the database lacks, as one a file-based release wrote
// after the import when it ran on the directory again, keeps its file, and
// so does one the database changed since, although no catalog receipt
// changed either way.
func TestStorageLeftoversKeepsFilesTheDatabaseDoesNotHoldUnchanged(t *testing.T) {
	data, db := importedInstanceDB(t)
	ctx := t.Context()
	const (
		account      = "99f38206187c39b91ae7324caa868d59f5fcf3f90d9387c64343484bded4506c"
		conversation = "e6b5e3fec57da0f316343d4939d1098e"
		capturer     = "cdb6bec550cfc4564d4ddb8f08598636"
		capture      = "172b1ff28d583f117f6cafee7c987a0f"
		job          = "jobs/026ab639c21df8aa80e5789370a9db1b8b524b776fd8a0c2ba71efb377ecc7d9.json"
	)
	for _, statement := range []string{
		`DELETE FROM chat_conversations WHERE org = $1 AND id = '` + conversation + `'`,
		`DELETE FROM captures WHERE org = $1 AND id = '` + capture + `'`,
		`UPDATE jev_records SET body = body || '{"edited":true}' WHERE org = $1 AND name = '` + job + `'`,
	} {
		if tag, err := db.Pool.Exec(ctx, statement, db.Org); err != nil || tag.RowsAffected() != 1 {
			t.Fatal(statement, tag, err)
		}
	}
	var out bytes.Buffer
	if err := runStorageAdmin([]string{"leftovers", "-apply"}, &out); err != nil {
		t.Fatal(err)
	}
	lines, _ := leftoverLines(t, &out)
	kept := []string{
		"chat/users/" + account + "/conversations/" + conversation + "/state.json",
		"chat/users/" + account + "/conversations/" + conversation + "/recovery.json",
		"quicknotes/" + capturer + "/" + capture + ".json",
		"jev/" + job,
	}
	for _, rel := range kept {
		if _, err := os.Stat(filepath.Join(data, rel)); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		if line := lines[rel]; line.Status != "kept" || !strings.Contains(line.Reason, "does not hold") {
			t.Errorf("%s: %+v", rel, line)
		}
	}
	for _, rel := range []string{
		"chat/users/" + account + "/conversations/358a699991d9e4e22ec3a8827b9b8c56/state.json",
		"quicknotes/" + capturer + "/settings.json",
		"jev/usage.json",
		"oauth.json",
	} {
		if lines[rel].Status != "removed" {
			t.Errorf("%s: %+v", rel, lines[rel])
		}
	}
}
