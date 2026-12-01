package web

import (
	_ "embed"
	"forgetmenote/internal/purgehttp"
	"forgetmenote/internal/workspace"
	"io"
	"net/http"
	"strconv"
)

// Include the bridge in the document itself. An opaque frame can run inline
// scripts even when the browser blocks its requests for script resources.
//
//go:embed ui/views/fmn-view.js
var viewBridge string

//go:embed ui/views/artifact.css
var artifactDefaults string

//go:embed ui/views/editor-preview.js
var editorPreview string

// A view block runs in a frame whose document has an opaque origin: it cannot
// read the app's cookies or storage, call its API, submit forms or reach the
// network. Its only channel is the bridge that fmn-view.js opens to the app
// page, which answers a fixed list of read calls with the reader's session.
func (s *Server) viewPolicy() string {
	return "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' " + s.origin + "/static/views/; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"
}

func (s *Server) viewHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", s.viewPolicy())
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func (s *Server) writeView(w http.ResponseWriter, source string) {
	s.viewHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><script>`+viewBridge+`</script></head><body>`+"\n")
	io.WriteString(w, source)
	io.WriteString(w, "\n</body></html>\n")
}

// view serves one view block of a note revision, numbered in document order.
func (s *Server) view(w http.ResponseWriter, r *http.Request) {
	s.viewHeaders(w)
	q := r.URL.Query()
	path := q.Get("path")
	if !workspace.IsNote(path) {
		http.Error(w, "Views live in notes", 400)
		return
	}
	if workspace.IsArtifact(path) && (workspace.IsTrash(path) || s.catalog.Kind(projectID(r.Context())) == "repository") {
		fail(w, workspace.ErrForbidden)
		return
	}
	store := projectStore(r.Context())
	doc, err := purgehttp.PinnedRead(r.Context(), store, path, q.Get("revision"), func(revision string) (workspace.Document, error) { return store.Read(r.Context(), path, revision) })
	if err != nil {
		fail(w, err)
		return
	}
	if workspace.IsArtifact(path) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		at := workspace.HTMLHeadOffset(doc.Content)
		w.Write(doc.Content[:at])
		io.WriteString(w, `<style>`+artifactDefaults+`</style><script data-artifact>`+viewBridge+`</script>`)
		w.Write(doc.Content[at:])
		return
	}
	block, err := strconv.Atoi(q.Get("block"))
	if err != nil || block < 0 {
		http.NotFound(w, r)
		return
	}
	blocks := workspace.ViewBlocks(doc.Content)
	if block >= len(blocks) {
		http.NotFound(w, r)
		return
	}
	s.writeView(w, blocks[block])
}

// viewPreview serves a draft's view block, posted by the app page into the
// frame, under the same policy as a saved one.
func (s *Server) viewPreview(w http.ResponseWriter, r *http.Request) {
	s.viewHeaders(w)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid preview", 400)
		return
	}
	s.writeView(w, r.PostForm.Get("source"))
}

// artifactEditorPreview serves only the empty preview shell. Draft content
// arrives through postMessage and never enters an HTTP request.
func (s *Server) artifactEditorPreview(w http.ResponseWriter, r *http.Request) {
	s.viewHeaders(w)
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:; frame-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>HTML editor preview</title><style>html,body,iframe{margin:0;width:100%;height:100%;border:0;display:block}</style><style id="defaults" media="not all">`+artifactDefaults+`</style><script>`+editorPreview+`</script><body></body>`)
}
