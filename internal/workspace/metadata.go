package workspace

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Wrightworks-Studios/forgetmenote-core/notefmt"
)

type Metadata struct {
	ID             string                `json:"id,omitempty"`
	Container      string                `json:"container,omitempty"`
	ContainerError string                `json:"containerError,omitempty"`
	Source         *notefmt.SourceRecord `json:"source,omitempty"`
	Cover          *string               `json:"cover,omitempty"`
	Order          *float64              `json:"order,omitempty"`
	Title          string                `json:"title"`
	Kind           string                `json:"kind"`
	Status         string                `json:"status"`
	Tags           []string              `json:"tags"`
}

// metadataFields reads a note's edited properties with the front matter lines
// each spans, for the editors that replace them and keep every other line.
func metadataFields(content []byte) (Metadata, map[string]notefmt.Span, []string, []byte, string, error) {
	properties, spans, err := notefmt.ParseProperties(content)
	if err != nil {
		return metadataOf(properties), spans, nil, content, "\n", err
	}
	lines, body, newline, err := notefmt.FrontMatter(content)
	return metadataOf(properties), spans, lines, body, newline, err
}

func metadataOf(p notefmt.Properties) Metadata {
	return Metadata{Cover: p.Cover, Order: p.Order, Title: p.Title, Kind: p.Kind, Status: p.Status, Tags: p.Tags}
}

func ParseMetadata(content []byte) (Metadata, error) {
	properties, _, err := notefmt.ParseProperties(content)
	m := metadataOf(properties)
	var idErr error
	m.ID, idErr = NoteID(content)
	m.Source = notefmt.ParseSource(content)
	var containerErr error
	m.Container, containerErr = ParseContainer(content)
	if containerErr != nil {
		m.ContainerError = containerErr.Error()
	}
	return m, errors.Join(err, containerErr, idErr)
}

// Published metadata cache values are immutable. Return private nested values
// so transport and AI callers cannot alter later reads by editing their result.
func cloneEntry(entry Entry) Entry {
	if entry.Metadata != nil {
		metadata := *entry.Metadata
		metadata.Tags = slices.Clone(metadata.Tags)
		if metadata.Cover != nil {
			value := *metadata.Cover
			metadata.Cover = &value
		}
		if metadata.Order != nil {
			value := *metadata.Order
			metadata.Order = &value
		}
		if metadata.Source != nil {
			value := *metadata.Source
			metadata.Source = &value
		}
		entry.Metadata = &metadata
	}
	return entry
}

func rewriteCover(source []byte, from, to string) []byte {
	m, ranges, lines, body, newline, err := metadataFields(source)
	if err != nil || m.Cover == nil || !notefmt.ValidCoverPath(*m.Cover) {
		return source
	}
	next := movedPath(*m.Cover, from, to)
	if next == *m.Cover {
		return source
	}
	raw, _ := json.Marshal(next)
	lines[ranges["cover"].Start] = "cover: " + string(raw) + newline
	return []byte("---" + newline + strings.Join(lines, "") + "---" + newline + string(body))
}
