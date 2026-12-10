package sourcefmt

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// SuppliedText is a connected agent's own extraction of the original it
// uploads: physically numbered sections of plain text. The server labels the
// sections as its converters do, so citations and anchors work alike, and
// keeps every supplied word literal.
type SuppliedText struct {
	Unit     string            `json:"unit" jsonschema:"What the sections number: page (a PDF page or an image frame), slide, sheet, segment (a stretch of a recording) or section."`
	Sections []SuppliedSection `json:"sections" jsonschema:"Every section in order, numbered from 1 with none skipped; a section without text keeps its number with empty text."`
}

type SuppliedSection struct {
	Number int    `json:"number" jsonschema:"The section's physical number, from 1."`
	Title  string `json:"title,omitempty" jsonschema:"Optional one-line title of at most 200 characters, such as a slide title or a segment's time range."`
	Text   string `json:"text" jsonschema:"The section's text as read from the original. It is stored literally: Markdown, links and HTML show as typed."`
}

const maxSuppliedSections = 10000

// RenderSupplied writes an uploader's own extraction as a source note's text,
// labelling its sections as the extractors do, so citations and anchors work
// alike. extractor names who extracted it. readable reports whether any
// section has text.
func RenderSupplied(extractor string, text SuppliedText, limits Limits) (markdown string, readable bool, err error) {
	result, err := suppliedResult(extractor, text, limits)
	if err != nil {
		return "", false, err
	}
	markdown, readable, _, err = renderSections(result, limits)
	return markdown, readable, err
}

// suppliedResult checks the supplied sections, which are untrusted input,
// and gives them the shape the server's converters produce.
func suppliedResult(extractor string, text SuppliedText, limits Limits) (documentResult, error) {
	if _, ok := sectionLabels[text.Unit]; !ok {
		return documentResult{}, errors.New("text.unit must be page, slide, sheet, segment or section")
	}
	if len(text.Sections) == 0 {
		return documentResult{}, errors.New("text needs at least one section")
	}
	if len(text.Sections) > maxSuppliedSections {
		return documentResult{}, fmt.Errorf("text has more than %d sections", maxSuppliedSections)
	}
	result := documentResult{Extractor: extractor, Unit: text.Unit, Sections: make([]documentSection, len(text.Sections))}
	size := 0
	for i, section := range text.Sections {
		if section.Number != i+1 {
			return documentResult{}, fmt.Errorf("number sections from 1 with none skipped: section %d is numbered %d", i+1, section.Number)
		}
		if !validSectionTitle(section.Title) {
			return documentResult{}, fmt.Errorf("section %d's title must be one line of at most 200 characters", section.Number)
		}
		if !utf8.ValidString(section.Text) || strings.ContainsRune(section.Text, 0) {
			return documentResult{}, fmt.Errorf("section %d's text must be UTF-8 without NUL characters", section.Number)
		}
		// The rendered text is bounded too; this stops a long upload early.
		if size += len(section.Text) + len(section.Title); size > limits.TextBytes {
			return documentResult{}, errors.New("supplied text exceeds FMN_LIMIT_SOURCE_TEXT_BYTES")
		}
		result.Sections[i] = documentSection{Number: section.Number, Title: section.Title, Blocks: []documentBlock{{Kind: "text", Text: section.Text}}}
	}
	return result, nil
}
