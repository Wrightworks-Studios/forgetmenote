package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"forgetmenote/internal/webcore"
	"forgetmenote/internal/workspace"
	"golang.org/x/net/html"
)

// An artifact owns its operation, fixed arguments and finite filter choices.
// A reader can choose among those values. The frame never supplies a data call.
type artifactDataset struct {
	Name       string           `json:"name"`
	Connection string           `json:"connection"`
	Operation  string           `json:"operation"`
	SchemaHash string           `json:"schemaHash,omitempty"`
	Arguments  map[string]any   `json:"arguments"`
	Filters    map[string][]any `json:"filters,omitempty"`
}

// Declarations live in inert JSON scripts in the versioned HTML document.
func artifactDatasetNamed(source []byte, name string) (artifactDataset, error) {
	var found artifactDataset
	t := html.NewTokenizer(bytes.NewReader(source))
	count := 0
	for {
		kind := t.Next()
		if kind == html.ErrorToken {
			break
		}
		if kind != html.StartTagToken {
			continue
		}
		tag := t.Token()
		if tag.Data != "script" {
			continue
		}
		var typ string
		dataset := false
		for _, a := range tag.Attr {
			switch a.Key {
			case "type":
				typ = a.Val
			case "data-fmn-dataset":
				dataset = true
			}
		}
		if typ != "application/json" || !dataset {
			continue
		}
		if t.Next() != html.TextToken || len(t.Raw()) > 64<<10 {
			return found, errors.New("invalid artifact datasets")
		}
		count++
		var d artifactDataset
		if count > 32 || json.Unmarshal(t.Text(), &d) != nil || d.Name == "" || d.Connection == "" || d.Operation == "" {
			return found, errors.New("invalid artifact dataset")
		}
		if d.Name == name {
			if found.Name != "" {
				return found, errors.New("duplicate dataset name")
			}
			found = d
		}
	}
	if found.Name == "" {
		return found, errors.New("unknown dataset")
	}
	return found, nil
}

// A {"$filter":"days"} value is replaced as a whole JSON value. SQL text,
// operation names and object keys are never interpolated.
func (d artifactDataset) bind(filters map[string]any) (map[string]any, error) {
	values := map[string]any{}
	for name, choices := range d.Filters {
		if len(choices) == 0 || len(choices) > 100 {
			return nil, errors.New("invalid dataset filter choices")
		}
		for _, v := range choices {
			switch v.(type) {
			case string, float64, bool:
			default:
				return nil, errors.New("filters require scalar choices")
			}
		}
		value, ok := filters[name]
		if !ok {
			value = choices[0]
		}
		switch value.(type) {
		case string, float64, bool:
		default:
			return nil, errors.New("invalid filter value")
		}
		if !slices.Contains(choices, value) {
			return nil, errors.New("filter value is outside the declared choices")
		}
		values[name] = value
	}
	for name := range filters {
		if _, ok := values[name]; !ok {
			return nil, errors.New("unknown dataset filter")
		}
	}
	var bind func(any, int) (any, error)
	bind = func(value any, depth int) (any, error) {
		if depth > 32 {
			return nil, errors.New("dataset arguments are too deeply nested")
		}
		switch v := value.(type) {
		case map[string]any:
			if key, ok := v["$filter"]; ok {
				name, ok := key.(string)
				val, exists := values[name]
				if !ok || !exists || len(v) != 1 {
					return nil, errors.New("invalid dataset filter reference")
				}
				return val, nil
			}
			for k, x := range v {
				out, err := bind(x, depth+1)
				if err != nil {
					return nil, err
				}
				v[k] = out
			}
		case []any:
			for i, x := range v {
				out, err := bind(x, depth+1)
				if err != nil {
					return nil, err
				}
				v[i] = out
			}
		}
		return value, nil
	}
	if _, ok := d.Arguments["$filter"]; ok {
		return nil, errors.New("dataset arguments must be an object")
	}
	if sql, ok := d.Arguments["sql"]; ok {
		if _, fixed := sql.(string); !fixed {
			return nil, errors.New("dataset SQL must be fixed text")
		}
	}
	if d.Arguments == nil {
		d.Arguments = map[string]any{}
	}
	_, err := bind(d.Arguments, 0)
	return d.Arguments, err
}

func (s *Server) artifactData(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path, Revision, Name  string
		Filters, EmbedFilters map[string]any
	}
	if !decode(w, r, &in) {
		return
	}
	if !workspace.IsArtifact(in.Path) || workspace.IsTrash(in.Path) || in.Revision == "" || in.Name == "" {
		fail(w, webcore.Invalid("choose a saved artifact and named dataset"))
		return
	}
	ctx := r.Context()
	if s.catalog.Kind(projectID(ctx)) == "repository" {
		fail(w, workspace.ErrForbidden)
		return
	}
	store, err := s.toolStore(ctx, projectID(ctx), "read")
	if err != nil {
		fail(w, err)
		return
	}
	read := func() (workspace.Document, error) { return store.KnowledgeRead(ctx, in.Path, in.Revision) }
	doc, err := read()
	if err != nil {
		fail(w, err)
		return
	}
	d, err := artifactDatasetNamed(doc.Content, in.Name)
	if err != nil {
		fail(w, webcore.Invalid(err.Error()))
		return
	}
	filters := make(map[string]any, len(d.Filters))
	for name := range d.Filters {
		if value, ok := in.EmbedFilters[name]; ok {
			filters[name] = value
		}
	}
	for name, value := range in.Filters {
		filters[name] = value
	}
	args, err := d.bind(filters)
	if err != nil {
		fail(w, webcore.Invalid(err.Error()))
		return
	}
	if s.dataConnections == nil || !s.modules.Enabled("data-connections") {
		fail(w, workspace.ErrForbidden)
		return
	}
	info, ok := s.dataConnections.Info(d.Connection)
	if !ok || info.CodeOnly {
		fail(w, workspace.ErrForbidden)
		return
	}
	op, ok := s.dataConnections.ConfiguredOperation(d.Connection, d.Operation)
	if !ok || !op.ReadOnly {
		fail(w, workspace.ErrForbidden)
		return
	}
	result, err := s.dataExecute(ctx, dataCall{Project: projectID(ctx), Connection: d.Connection, Operation: d.Operation, Arguments: args, SchemaHash: d.SchemaHash})
	if err == nil {
		if _, err = s.toolStore(ctx, projectID(ctx), "read"); err == nil {
			_, err = read()
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respond(w, result, err)
}
