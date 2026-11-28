package catalog

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"forgetmenote/internal/workspace"
)

// ErrManagedAI tells every transport that notebook configuration cannot
// override the adopted instance policy.
var ErrManagedAI = errors.New("AI features are managed in Administration → AI features")

// AISettings is the instance policy. Notebook indexes retain only derived
// configuration and progress; credentials remain in operator-mounted files.
type AISettings struct {
	Revision          uint64 `json:"revision"`
	Embeddings        bool   `json:"embeddings"`
	Model             string `json:"model"`
	Dimensions        int    `json:"dimensions"`
	MapClassification bool   `json:"mapClassification"`
	Rerank            bool   `json:"rerank"`
	Citations         bool   `json:"citations"`
	Reviews           bool   `json:"reviews"`
	Writing           bool   `json:"writing"`
	// UploadReading lets the instance's chat model read an image archived
	// in the browser and store its text with the source. It is its own
	// opt-in: AI writing does not imply it, and the hosted OCR and
	// description switches of earlier releases do not carry over to it.
	UploadReading bool `json:"uploadReading"`
	// Consistency is each notebook's consistency checking mode by notebook
	// ID, manual or automatic. A notebook it does not name is off, and so is
	// every notebook while Reviews is off. A save without it keeps the stored
	// modes; an empty one clears them.
	Consistency map[string]string `json:"consistency,omitempty"`
	// Policy an earlier release stored for hosted source OCR, descriptions
	// and transcription, which were removed, is ignored when it is read.
}

// A notebook's consistency checking mode: off makes no check, manual checks
// only when someone asks, and automatic also checks committed changes.
const (
	ConsistencyOff       = "off"
	ConsistencyManual    = "manual"
	ConsistencyAutomatic = "automatic"
)

// ConsistencyMode is the mode the policy gives a notebook.
func (settings AISettings) ConsistencyMode(project string) string {
	if mode := settings.Consistency[project]; settings.Reviews && (mode == ConsistencyManual || mode == ConsistencyAutomatic) {
		return mode
	}
	return ConsistencyOff
}

func (c *Catalog) AISettings() (AISettings, bool) {
	c.lock()
	defer c.mu.Unlock()
	if c.version < 0 {
		return AISettings{}, true
	}
	if c.state.AI == nil {
		return AISettings{Model: "text-embedding-3-small", Dimensions: 1536}, false
	}
	settings := *c.state.AI
	settings.Consistency = maps.Clone(settings.Consistency)
	return settings, true
}

// Ordinary notebooks are the shared ones that instance-wide background indexing
// and automatic reviews cover. A private Inbox, assistant, memory or task-queue
// notebook keeps its own consent boundary, and repository snapshots are indexed
// by their source manager rather than the editable-note engine.
func (p Project) Ordinary() bool { return !p.protected() && p.Kind != "repository" }

// OrdinaryNotebook reports whether project exists and is ordinary.
func (c *Catalog) OrdinaryNotebook(project string) bool {
	c.lock()
	defer c.mu.Unlock()
	p, ok := c.state.Projects[project]
	return ok && c.version >= 0 && p.Ordinary()
}

func (c *Catalog) BackgroundIndexAllowed(store *workspace.Store) bool {
	c.lock()
	defer c.mu.Unlock()
	for id, candidate := range c.stores {
		if candidate == store {
			return c.version >= 0 && c.state.Projects[id].Ordinary()
		}
	}
	return false
}

func (settings AISettings) validate() error {
	if len(settings.Model) > 200 || strings.TrimSpace(settings.Model) != settings.Model || settings.Embeddings && (settings.Model == "" || settings.Dimensions < 1 || settings.Dimensions > 4096) {
		return fmt.Errorf("%w: choose an embedding model and 1–4096 dimensions", ErrLocalInput)
	}
	for project, mode := range settings.Consistency {
		if !projectID.MatchString(project) || mode != ConsistencyManual && mode != ConsistencyAutomatic {
			return fmt.Errorf("%w: a notebook's consistency checks are off, manual or automatic", ErrLocalInput)
		}
	}
	return nil
}

// normalizeConsistency keeps the modes of the catalog's notebooks other than
// off, the default, and refuses automatic checks of a notebook they do not
// cover. Callers hold mu.
func (c *Catalog) normalizeConsistency(modes map[string]string) (map[string]string, error) {
	kept := map[string]string{}
	for project, mode := range modes {
		if mode == ConsistencyOff {
			continue
		}
		if mode != ConsistencyManual && mode != ConsistencyAutomatic {
			return nil, fmt.Errorf("%w: a notebook's consistency checks are off, manual or automatic", ErrLocalInput)
		}
		p, ok := c.state.Projects[project]
		if !ok {
			continue
		}
		if mode == ConsistencyAutomatic && !p.Ordinary() {
			return nil, fmt.Errorf("%w: automatic consistency checks cover shared notebooks only, not %s", ErrLocalInput, p.Name)
		}
		kept[project] = mode
	}
	if len(kept) == 0 {
		return nil, nil
	}
	return kept, nil
}

func (c *Catalog) SetAISettings(actor string, settings AISettings) (AISettings, error) {
	c.lock()
	defer c.mu.Unlock()
	if !c.admin(actor) {
		return AISettings{}, workspace.ErrForbidden
	}
	var revision uint64
	if c.state.AI != nil {
		revision = c.state.AI.Revision
	}
	if revision != settings.Revision {
		return AISettings{}, workspace.ErrConflict
	}
	settings.Model = strings.TrimSpace(settings.Model)
	// A save that leaves the modes out, as a client of the release before
	// them does, keeps the stored ones; an empty set turns every notebook off.
	if settings.Consistency == nil && c.state.AI != nil {
		settings.Consistency = c.state.AI.Consistency
	}
	modes, err := c.normalizeConsistency(settings.Consistency)
	if err != nil {
		return AISettings{}, err
	}
	settings.Consistency = modes
	if err := settings.validate(); err != nil {
		return AISettings{}, err
	}
	settings.Revision++
	stored := settings
	stored.Consistency = maps.Clone(modes)
	err = c.change(actor, "ai.settings", "instance", nil, func() error {
		c.state.AI = &stored
		return nil
	})
	return settings, err
}
