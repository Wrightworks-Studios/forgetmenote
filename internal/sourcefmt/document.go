package sourcefmt

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"forgetmenote/internal/notefmt"
)

type documentBlock struct {
	Kind  string     `json:"kind"`
	Text  string     `json:"text,omitempty"`
	Level int        `json:"level,omitempty"`
	Rows  [][]string `json:"rows,omitempty"`
}

type documentResult struct {
	Extractor string            `json:"extractor"`
	Partial   bool              `json:"partial"`
	Unit      string            `json:"unit"`
	Sections  []documentSection `json:"sections"`
}

type documentSection struct {
	Number int             `json:"number"`
	Title  string          `json:"title,omitempty"`
	Blocks []documentBlock `json:"blocks"`
}

func validateDocumentXML(ctx context.Context, raw []byte, limits Limits) error {
	const tableNS = "urn:oasis:names:tc:opendocument:xmlns:table:1.0"
	type tableBudget struct{ rows, cells, columns, rowRepeat, declaredColumns int }
	var tables []tableBudget
	decoder := xml.NewDecoder(contextReader{ctx, bytes.NewReader(raw)})
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("invalid document XML")
		}
		switch token := token.(type) {
		case xml.Directive:
			return errors.New("document XML directives are not supported")
		case xml.StartElement:
			if token.Name.Space != tableNS {
				continue
			}
			// ODF can encode billions of cells in a tiny ZIP entry. Bound the
			// logical expansion before native parsers expand rows or allocate cells.
			rowRepeat, colRepeat := 1, 1
			for _, attr := range token.Attr {
				if attr.Name.Space != tableNS {
					continue
				}
				limit := 0
				switch attr.Name.Local {
				case "number-rows-repeated", "number-rows-spanned":
					limit = limits.tableRows()
				case "number-columns-repeated", "number-columns-spanned":
					limit = limits.tableColumns()
				}
				if limit == 0 {
					continue
				}
				n, err := strconv.Atoi(attr.Value)
				if err != nil || n < 1 || n > limit {
					return errors.New("OpenDocument table repetition or span exceeds extraction budget")
				}
				if attr.Name.Local == "number-rows-repeated" {
					rowRepeat = n
				} else if attr.Name.Local == "number-columns-repeated" {
					colRepeat = n
				}
			}
			if token.Name.Local == "table" {
				tables = append(tables, tableBudget{})
			} else if len(tables) > 0 {
				table := &tables[len(tables)-1]
				switch token.Name.Local {
				case "table-row":
					table.rows += rowRepeat
					table.rowRepeat, table.columns = rowRepeat, 0
				case "table-cell", "covered-table-cell":
					table.columns += colRepeat
					table.cells += colRepeat * table.rowRepeat
				case "table-column":
					table.declaredColumns += colRepeat
				}
				if table.rows > limits.tableRows() || table.columns > limits.tableColumns() || table.declaredColumns > limits.tableColumns() || table.cells > limits.tableCells() {
					return errors.New("OpenDocument table exceeds extraction budget")
				}
			}
		case xml.EndElement:
			if token.Name.Space == tableNS && token.Name.Local == "table" && len(tables) > 0 {
				tables = tables[:len(tables)-1]
			}
		}
	}
}

// sectionLabels name the units a converter or an agent numbers its sections
// in; the label heads each section and makes its citation anchor.
var sectionLabels = map[string]string{"page": "Page", "slide": "Slide", "section": "Section", "segment": "Segment", "sheet": "Sheet"}

func renderDocumentResult(result documentResult, limits Limits) (string, string, string, error) {
	if len(result.Sections) == 0 || len(result.Sections) > 500 || result.Extractor == "" || len(result.Extractor) > 1024 || strings.ContainsAny(result.Extractor, "\x00\r\n") {
		return "", "", "", errors.New("invalid document conversion result")
	}
	if _, ok := sectionLabels[result.Unit]; !ok {
		return "", "", "", errors.New("invalid document section unit")
	}
	for i, page := range result.Sections {
		// Preserve physical numbering, including empty pages and slides.
		if page.Number != i+1 {
			return "", "", "", errors.New("invalid document section sequence")
		}
		if !validSectionTitle(page.Title) {
			return "", "", "", errors.New("invalid document section title")
		}
	}
	markdown, readable, partial, err := renderSections(result, limits)
	if err != nil {
		return "", "", "", err
	}
	state := "extracted"
	if partial || result.Partial {
		state = "partial"
	} else if !readable {
		state = "no-text"
	}
	return markdown, result.Extractor, state, nil
}

func validSectionTitle(title string) bool {
	return utf8.ValidString(title) && !strings.ContainsAny(title, "\x00\r\n") && utf8.RuneCountInString(title) <= 200
}

// renderSections writes validated, physically numbered sections as Markdown:
// a heading per section that its citation anchor follows, then its blocks.
// It reports whether any block had text and whether a table lost its text.
func renderSections(result documentResult, limits Limits) (markdown string, readable, partial bool, err error) {
	label := sectionLabels[result.Unit]
	out := NewText(limits.TextBytes)
	for _, page := range result.Sections {
		title := ""
		if page.Title != "" {
			title = " — " + notefmt.EscapeSourceText(page.Title)
		}
		if _, err := fmt.Fprintf(out, "## %s %d%s\n\n", label, page.Number, title); err != nil {
			return "", false, false, err
		}
		for _, block := range page.Blocks {
			if block.Kind == "table" && !tableHasText(block.Rows) {
				partial = true
				block = documentBlock{Kind: "text", Text: "Table text could not be extracted. See the original file."}
			}
			value, err := documentMarkdown(block, limits)
			if err != nil {
				return "", false, false, err
			}
			if strings.TrimSpace(value) != "" {
				readable = true
				if _, err := out.Write([]byte(value + "\n\n")); err != nil {
					return "", false, false, err
				}
			}
		}
	}
	return out.String(), readable, partial, nil
}

func tableHasText(rows [][]string) bool {
	for _, row := range rows {
		for _, cell := range row {
			if strings.TrimSpace(cell) != "" {
				return true
			}
		}
	}
	return false
}

// Only the converter's structural labels become markup. Source words and table
// cells stay literal, including apparent links, HTML, and Markdown instructions.
func documentMarkdown(block documentBlock, limits Limits) (string, error) {
	if !utf8.ValidString(block.Text) || strings.ContainsRune(block.Text, 0) {
		return "", errors.New("invalid document text")
	}
	block.Text = strings.ReplaceAll(strings.ReplaceAll(block.Text, "\r\n", "\n"), "\r", "\n")
	text := notefmt.EscapeSourceText(strings.TrimSpace(block.Text))
	if block.Kind != "table" && text == "" {
		return "", nil
	}
	switch block.Kind {
	case "heading":
		return strings.Repeat("#", min(6, max(3, block.Level+2))) + " " + strings.Join(strings.Fields(text), " "), nil
	case "list":
		return "- " + strings.ReplaceAll(text, "\n", "\n  "), nil
	case "code":
		return "    " + strings.ReplaceAll(block.Text, "\n", "\n    "), nil
	case "text":
		return text, nil
	case "table":
		if len(block.Rows) == 0 || len(block.Rows[0]) == 0 {
			return "", nil
		}
		table := NewText(limits.TextBytes)
		columns := len(block.Rows[0])
		if columns > limits.tableColumns() || len(block.Rows) > limits.tableRows() || columns*len(block.Rows) > limits.tableCells() {
			return "", errors.New("document table exceeds extraction budget")
		}
		for i, row := range block.Rows {
			if len(row) != columns {
				return "", errors.New("invalid document table")
			}
			cells := make([]string, columns)
			for j, cell := range row {
				if !utf8.ValidString(cell) || strings.ContainsRune(cell, 0) {
					return "", errors.New("invalid document cell")
				}
				cells[j] = tableCell(cell)
			}
			if _, err := fmt.Fprintf(table, "| %s |\n", strings.Join(cells, " | ")); err != nil {
				return "", err
			}
			if i == 0 {
				if _, err := fmt.Fprintf(table, "|%s\n", strings.Repeat(" --- |", columns)); err != nil {
					return "", err
				}
			}
		}
		return table.String(), nil
	default:
		return "", errors.New("unknown document block type")
	}
}
