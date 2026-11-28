package catalog

import (
	"errors"
	"reflect"
	"testing"

	"forgetmenote/internal/pg/pgtest"
	"forgetmenote/internal/workspace"
)

func TestAISettingsPersistWithConflictAndFailedSaveProtection(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	settings, managed := c.AISettings()
	if managed || settings.Embeddings {
		t.Fatal("new instance enabled AI")
	}
	if _, err = c.SetAISettings("stranger", settings); !errors.Is(err, workspace.ErrForbidden) {
		t.Fatal(err)
	}
	settings.Embeddings = true
	saved, err := c.SetAISettings(Bootstrap, settings)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.SetAISettings(Bootstrap, settings); !errors.Is(err, workspace.ErrConflict) {
		t.Fatal(err)
	}
	c.Close()
	c, err = Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got, ok := c.AISettings(); !ok || !reflect.DeepEqual(got, saved) {
		t.Fatalf("policy lost after reopen: %+v", got)
	}
	// A failed catalog write must not change the in-memory policy either.
	pgtest.FailWrites(t, c.db, "catalog")
	saved.Embeddings = false
	if _, err = c.SetAISettings(Bootstrap, saved); err == nil {
		t.Fatal("save unexpectedly succeeded")
	}
	if got, _ := c.AISettings(); !got.Embeddings || got.Revision != saved.Revision {
		t.Fatal("failed save changed policy")
	}
}

func TestAISettingsRejectInvalidPersistedPolicy(t *testing.T) {
	dir := t.TempDir()
	storeCatalog(t, testDB(t, dir), `{"version":10,"data":{"users":{},"projects":{},"ai":{"revision":1,"embeddings":true,"model":"","dimensions":0}}}`)
	c, err := Open(dir, nil, testDB(t, dir))
	if err == nil {
		c.Close()
		t.Fatal("invalid persisted AI policy was accepted")
	}
}

func TestConnectionGrantPreservesAdoptedAIPolicyAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := c.AISettings()
	settings.Embeddings = true
	saved, err := c.SetAISettings(Bootstrap, settings)
	if err != nil {
		c.Close()
		t.Fatal(err)
	}
	_, err = c.SetConnectionAccess(Bootstrap, ConnectionGrant{Connection: "warehouse"})
	c.Close()
	if err != nil {
		t.Fatal(err)
	}
	c, err = Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got, managed := c.AISettings(); !managed || !reflect.DeepEqual(got, saved) {
		t.Fatalf("AI policy changed after granting connection access: %+v", got)
	}
	if grant, err := c.ConnectionAccess(Bootstrap, "warehouse"); err != nil || grant.Revision != 1 {
		t.Fatalf("connection grant lost: %+v, %v", grant, err)
	}
}

// A policy an earlier release stored with hosted source OCR and descriptions
// on loads without them, and they do not turn on the chat's reading of
// uploaded images: that needs a fresh, explicit opt-in.
func TestEarlierHostedSourcePolicyDoesNotTurnOnUploadReading(t *testing.T) {
	dir := t.TempDir()
	storeCatalog(t, testDB(t, dir), `{"version":10,"data":{"users":{},"projects":{},"ai":{"revision":3,"model":"text-embedding-3-small","dimensions":1536,"writing":true,"sourceOCR":true,"sourceDescriptions":true,"sourceTranscription":true}}}`)
	c, err := Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, managed := c.AISettings()
	if !managed || got.Revision != 3 || !got.Writing || got.UploadReading {
		t.Fatalf("policy: %+v managed=%v", got, managed)
	}
}

// The policy holds each notebook's consistency mode under the same revision
// as its other fields. A notebook it does not name is off, Reviews off turns
// every notebook off, and automatic checks cover shared notebooks only.
func TestAISettingsHoldEachNotebookConsistencyMode(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"story", "game"} {
		if err = c.Create(Bootstrap, id, id); err != nil {
			t.Fatal(err)
		}
	}
	settings, _ := c.AISettings()
	if mode := settings.ConsistencyMode("default"); mode != ConsistencyOff {
		t.Fatalf("an unmanaged policy checks consistency: %s", mode)
	}
	settings.Reviews = true
	settings.Consistency = map[string]string{"story": ConsistencyManual, "game": ConsistencyAutomatic, "default": ConsistencyOff, "removed": ConsistencyManual}
	saved, err := c.SetAISettings(Bootstrap, settings)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Consistency) != 2 || saved.ConsistencyMode("story") != ConsistencyManual || saved.ConsistencyMode("game") != ConsistencyAutomatic || saved.ConsistencyMode("default") != ConsistencyOff || saved.ConsistencyMode("removed") != ConsistencyOff {
		t.Fatalf("saved modes: %+v", saved.Consistency)
	}
	// The policy a caller reads is its own copy.
	got, _ := c.AISettings()
	got.Consistency["default"] = ConsistencyAutomatic
	if again, _ := c.AISettings(); again.ConsistencyMode("default") != ConsistencyOff {
		t.Fatal("changing a read policy changed the catalog")
	}
	stale := settings
	if _, err = c.SetAISettings(Bootstrap, stale); !errors.Is(err, workspace.ErrConflict) {
		t.Fatalf("a stale revision saved modes: %v", err)
	}
	for _, invalid := range []map[string]string{{"story": "sometimes"}, {"story": ""}} {
		next := saved
		next.Consistency = invalid
		if _, err = c.SetAISettings(Bootstrap, next); !errors.Is(err, ErrLocalInput) {
			t.Fatalf("invalid modes %v saved: %v", invalid, err)
		}
	}
	if _, err = c.Account("alice"); err != nil {
		t.Fatal(err)
	}
	inbox, err := c.EnsureInbox("alice")
	if err != nil {
		t.Fatal(err)
	}
	next := saved
	next.Consistency = map[string]string{inbox.ID: ConsistencyAutomatic}
	if _, err = c.SetAISettings(Bootstrap, next); !errors.Is(err, ErrLocalInput) {
		t.Fatalf("automatic checks of a private notebook saved: %v", err)
	}
	off := saved
	off.Reviews = false
	if off.ConsistencyMode("story") != ConsistencyOff {
		t.Fatal("consistency checks outlived notebook reviews")
	}
	c.Close()
	c, err = Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got, _ := c.AISettings(); !reflect.DeepEqual(got, saved) {
		t.Fatalf("modes lost after reopen: %+v", got)
	}
}

func TestAISettingsRejectInvalidPersistedConsistencyMode(t *testing.T) {
	dir := t.TempDir()
	storeCatalog(t, testDB(t, dir), `{"version":10,"data":{"users":{},"projects":{},"ai":{"revision":1,"reviews":true,"consistency":{"default":"always"}}}}`)
	c, err := Open(dir, nil, testDB(t, dir))
	if err == nil {
		c.Close()
		t.Fatal("an invalid persisted consistency mode was accepted")
	}
}

// A save that leaves out the consistency modes, as a client of the release
// before them does, keeps the stored ones; an empty set turns every notebook
// off.
func TestAISettingsKeepConsistencyModesASaveLeavesOut(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir, nil, testDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	settings, _ := c.AISettings()
	settings.Reviews, settings.Consistency = true, map[string]string{"default": ConsistencyManual}
	saved, err := c.SetAISettings(Bootstrap, settings)
	if err != nil {
		t.Fatal(err)
	}
	saved.Citations, saved.Consistency = true, nil
	if saved, err = c.SetAISettings(Bootstrap, saved); err != nil || !saved.Citations || saved.ConsistencyMode("default") != ConsistencyManual {
		t.Fatalf("a save without modes: %+v %v", saved, err)
	}
	if got, _ := c.AISettings(); got.ConsistencyMode("default") != ConsistencyManual {
		t.Fatalf("a save without modes changed the stored ones: %+v", got.Consistency)
	}
	saved.Consistency = map[string]string{}
	if saved, err = c.SetAISettings(Bootstrap, saved); err != nil || saved.ConsistencyMode("default") != ConsistencyOff {
		t.Fatalf("an empty set of modes: %+v %v", saved, err)
	}
	if got, _ := c.AISettings(); len(got.Consistency) != 0 {
		t.Fatalf("an empty set of modes kept %v", got.Consistency)
	}
}
