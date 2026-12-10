package sources

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"forgetmenote/internal/workspace"
	"github.com/Wrightworks-Studios/forgetmenote-core/notefmt"
	"github.com/Wrightworks-Studios/forgetmenote-core/sourcefmt"
)

// SuppliedExtraction labels a source note whose text its uploader supplied.
// It is a fifth extraction state beside the server's extracted, partial,
// no-text and failed.
const SuppliedExtraction = "client-supplied"

// PrepareSupplied makes the capture of an original with the uploader's own
// extraction. No server extraction runs, whatever the format: the supplied
// text replaces it, and the record says it is the client's and unverified.
// The original is required and stored as uploaded.
func PrepareSupplied(filename, originalURL string, data []byte, extractor string, text sourcefmt.SuppliedText) (workspace.SourceCapture, error) {
	var out workspace.SourceCapture
	if len(data) == 0 {
		return out, rejection("text needs the original it was extracted from: send the file as data")
	}
	if len(data) > workspace.MaxSourceBytes() {
		return out, rejection("source exceeds FMN_LIMIT_SOURCE_BYTES")
	}
	if !notefmt.SourceURL(originalURL) {
		return out, rejection("invalid original URL")
	}
	extractor = strings.TrimSpace(extractor)
	if extractor == "" || !utf8.ValidString(extractor) || utf8.RuneCountInString(extractor) > 200 || strings.IndexFunc(extractor, unicode.IsControl) >= 0 {
		return out, rejection("name the agent and model that extracted the text in extractor: one line of at most 200 characters")
	}
	// The format follows the server's own rule: a PDF by its bytes, anything
	// else by its name, and no PDF name without PDF bytes. The supplied text
	// needs no extractor, so a build without one still stores its originals.
	format := notefmt.SourceFormatForName(filename)
	if bytes.HasPrefix(data, []byte("%PDF-")) {
		format = notefmt.SourceFormatForMIME("application/pdf")
	} else if format.MIME == "application/pdf" {
		format = notefmt.SourceFormat{}
	}
	if format.MIME == "" {
		return out, rejection("unsupported or invalid source format; use a supported original file (see source_formats)")
	}
	markdown, readable, err := sourcefmt.RenderSupplied(extractor, text, extractionLimits())
	if err != nil {
		return out, refused(err)
	}
	if !readable {
		return out, rejection("the supplied text has no text in any section; omit text to store the original alone")
	}
	id := make([]byte, 16)
	rand.Read(id)
	out.Original = data
	out.Title = filepath.Base(filename)
	if out.Title == "." || out.Title == "/" || out.Title == "" {
		out.Title = "Archived source"
	}
	if len(out.Title) > 300 {
		out.Title = string([]rune(out.Title)[:min(utf8.RuneCountInString(out.Title), 75)])
	}
	out.Text = markdown
	out.Record = notefmt.SourceRecord{
		ID: hex.EncodeToString(id), URL: originalURL, Method: "uploaded", CapturedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SHA256: workspace.ContentHash(data), MIME: format.MIME, Extractor: extractor, Extraction: SuppliedExtraction,
		Warning:    "Text supplied by the uploading client and not verified by the server against the original. Check quotations and figures against the original.",
		TextSHA256: workspace.ContentHash([]byte(markdown)),
	}
	return out, nil
}

// OriginalOnly is the extraction of a source the server stored without
// reading, because a connected agent extracts its format.
const OriginalOnly = "original-only"

// AwaitingText says whether an archived source lacks usable text: the server
// stored its original only, its extraction failed, found no text, or is
// incomplete (a PDF's pages without a text layer among them), so a connected
// agent should supply it.
func AwaitingText(record notefmt.SourceRecord) bool {
	switch record.Extraction {
	case OriginalOnly, "no-text", "failed", "partial":
		return true
	}
	return record.TextSHA256 == workspace.ContentHash(nil)
}

// ExtractedBy says who extracts a format's text: "server", or "agent" when the
// connected agent should read the original itself and upload its own text
// with it. For a format the server reads, agentPart names what of it is still
// the agent's.
func ExtractedBy(format notefmt.SourceFormat) (by, agentPart string) {
	switch {
	case strings.HasPrefix(format.MIME, "image/"), strings.HasPrefix(format.MIME, "audio/"), strings.HasPrefix(format.MIME, "video/"):
		return "agent", ""
	case format.Extensions[0] == ".pages", format.Extensions[0] == ".key":
		return "agent", ""
	case format.MIME == "application/pdf":
		return "server", "scanned or image-only pages: when a PDF has them, upload your own text of the whole document"
	}
	return "server", ""
}
