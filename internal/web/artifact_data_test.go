package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"forgetmenote/internal/catalog"
	"forgetmenote/internal/connectors"
	"forgetmenote/internal/workspace"
)

// A dashboard names a versioned operation, but the person opening it owns the
// grant. No connector permissions travel with the dashboard's share link.
func TestArtifactDatasetReadsAsViewer(t *testing.T) {
	app, store := fixture(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("days") != "30" {
			t.Errorf("bound query: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"value":7}`))
	}))
	defer upstream.Close()
	manager, err := connectors.New(connectors.Config{Version: 1, Connections: []connectors.Connection{{ID: "metrics", Kind: "http", Endpoint: upstream.URL, Operations: []connectors.Operation{
		{Name: "read", Method: "GET", Path: "/", ReadOnly: true, Query: map[string]string{"days": "{days}"}, InputSchema: json.RawMessage(`{"type":"object","properties":{"days":{"type":"integer"}},"required":["days"]}`)},
		{Name: "change", Method: "POST", Path: "/"},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	app.dataConnections = manager
	source := `<title>Summary</title>
<script type="application/json" data-fmn-dataset>{"name":"delivery","connection":"metrics","operation":"read","arguments":{"days":{"$filter":"days"}},"filters":{"days":[7,30]}}</script>
<script type="application/json" data-fmn-dataset>{"name":"fixed","connection":"metrics","operation":"read","arguments":{"days":30}}</script>
<script type="application/json" data-fmn-dataset>{"name":"change","connection":"metrics","operation":"change","arguments":{}}</script>`
	note, err := store.Save(t.Context(), "summary.html", []byte(source), "", "owner")
	if err != nil {
		t.Fatal(err)
	}
	reader := addLocal(t, app, recoverySession(t, app), "artifact-reader")
	session := passwordSession(t, app, "artifact-reader")
	if err = app.catalog.Member(catalog.Bootstrap, "default", reader, "read"); err != nil {
		t.Fatal(err)
	}
	grant, err := app.catalog.SetConnectionAccess(catalog.Bootstrap, catalog.ConnectionGrant{Connection: "metrics", Users: map[string][]string{reader: {"read", "change"}}})
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string, filters map[string]any, want int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"path": "summary.html", "revision": note.Revision, "name": name, "filters": filters, "embedFilters": map[string]any{"days": 30, "title": "Monthly"}})
		if name == "change" {
			body, _ = json.Marshal(map[string]any{"path": "summary.html", "revision": note.Revision, "name": name})
		}
		req := httptest.NewRequest("POST", app.origin+"/p/default/api/view/data", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", app.origin)
		req.AddCookie(session)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("dataset %s: got %d, want %d: %s", name, w.Code, want, w.Body.String())
		}
		if want == 200 && (!strings.Contains(w.Body.String(), `"value":7`) || !strings.Contains(w.Body.String(), `"complete":true`)) {
			t.Fatal(w.Body.String())
		}
	}
	if _, err := store.Save(t.Context(), "summary.html", []byte("<title>Edited</title>"), note.Revision, "owner"); err != nil {
		t.Fatal(err)
	}
	read("delivery", nil, 200)
	read("fixed", nil, 200)
	read("delivery", map[string]any{"title": "Weekly"}, 400)
	read("delivery", map[string]any{"days": 90}, 400)
	read("undeclared", nil, 400)
	read("change", nil, 403)
	grant.Users = map[string][]string{}
	if _, err := app.catalog.SetConnectionAccess(catalog.Bootstrap, grant); err != nil {
		t.Fatal(err)
	}
	read("delivery", nil, 403)
	if calls.Load() != 2 {
		t.Fatalf("upstream calls: %d", calls.Load())
	}
}

func TestArtifactRefactorThroughMCP(t *testing.T) {
	app, _ := fixture(t)
	client := actionClient(t, app, catalog.Bootstrap, "notes:read notes:write")
	for _, term := range []string{"<fmn-embed", "show-link", "Open in new tab", "fmn.filters()", "fmn.data.read"} {
		if !strings.Contains(client.InitializeResult().Instructions, term) {
			t.Errorf("MCP artifact instructions omit %q", term)
		}
	}
	const path = "report.html"
	const chart = "<title>Volume</title><p>Completed orders</p>"
	raw := actionCall(t, client, "save_note", map[string]any{"project": "default", "path": path, "content": chart, "revision": ""}, false)
	var saved noteOutput
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Content != chart || saved.Metadata.Kind != "artifact" {
		t.Fatalf("saved artifact: %s %v", raw, err)
	}
	edits := []map[string]any{{"path": path, "revision": saved.Revision, "hash": workspace.ContentHash([]byte(chart)), "content": `<title>Report</title><fmn-embed src="chart.html"></fmn-embed>`}, {"path": "chart.html", "revision": "", "hash": "", "content": chart}}
	group := map[string]any{"id": "extract-chart", "summary": "Extract reusable chart", "edits": edits}
	actionCall(t, client, "submit_change_group", map[string]any{"project": "default", "mode": "apply", "group": group}, false)
	evidence := actionCall(t, client, "get_note_sources", map[string]any{"project": "default", "path": "chart.html"}, false)
	var refs struct{ Backlinks []struct{ Note string } }
	if err := json.Unmarshal(evidence, &refs); err != nil || len(refs.Backlinks) != 1 || refs.Backlinks[0].Note != path {
		t.Fatalf("shared chart's callers: %s %v", evidence, err)
	}
	group["id"] = "stale-copy"
	actionCall(t, client, "submit_change_group", map[string]any{"project": "default", "mode": "apply", "group": group}, true)
}
