// Package sourcefmt turns untrusted documents into the text of a ForgetMeNote
// source note: inert Markdown whose only markup is the structure the extractor
// adds, such as numbered sections that citations anchor to. It parses Word,
// Excel, PowerPoint, OpenDocument, EPUB, HTML and plain or delimited text in
// memory, bounding every expansion. Hosts run whatever needs a program, such as
// a PDF's text layer, and store the result.
package sourcefmt

import (
	"bytes"
	"context"
	"errors"
	"io"
)

// Limits bound one extraction's work and output; hosts set them from their own
// configuration. Error messages name the server's settings for them:
// FMN_LIMIT_SOURCE_TEXT_BYTES, FMN_LIMIT_IMPORT_BYTES and FMN_LIMIT_IMPORT_OBJECTS.
type Limits struct {
	// TextBytes bounds extracted text. A document part may hold twice as much,
	// and a table TextBytes/40 cells, rows or columns.
	TextBytes int
	// PackageBytes bounds what a ZIP package declares and what is read from it.
	PackageBytes int
	// PackageFiles bounds a ZIP package's entries.
	PackageFiles int
}

// Each logical cell retains strings and row/grid metadata, even when empty.
func (l Limits) tableCells() int   { return l.TextBytes / 40 }
func (l Limits) tableRows() int    { return l.tableCells() }
func (l Limits) tableColumns() int { return l.tableCells() }
func (l Limits) partBytes() int    { return l.TextBytes * 2 }

// Text collects extracted text up to a limit of bytes. A write that would take
// it past the limit fails and writes nothing.
type Text struct {
	buf   bytes.Buffer
	limit int
}

// NewText is an empty Text that holds at most limit bytes.
func NewText(limit int) *Text { return &Text{limit: limit} }

func (t *Text) Write(p []byte) (int, error) {
	if t.buf.Len()+len(p) > t.limit {
		return 0, errors.New("extraction exceeds FMN_LIMIT_SOURCE_TEXT_BYTES")
	}
	return t.buf.Write(p)
}

func (t *Text) String() string { return t.buf.String() }

// ContextReader reads r until ctx is done and then fails with ctx's error, so
// a parser stops consuming its bounded input when its caller cancels.
func ContextReader(ctx context.Context, r io.Reader) io.Reader { return contextReader{ctx, r} }

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if r.ctx != nil {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
	}
	return r.reader.Read(p)
}
