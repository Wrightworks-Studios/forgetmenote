package notefmt

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// SourceRecord describes a capture, not a certification of the source's claims.
// Its flat frontmatter remains readable without ForgetMeNote.
type SourceRecord struct {
	ID         string `json:"id"`
	URL        string `json:"url"`
	FinalURL   string `json:"finalURL"`
	CapturedAt string `json:"capturedAt"`
	ImportedBy string `json:"importedBy"`
	Method     string `json:"method"`
	Original   string `json:"original"`
	SHA256     string `json:"sha256"`
	MIME       string `json:"mime"`
	Extractor  string `json:"extractor"`
	Extraction string `json:"extraction"`
	Warning    string `json:"warning"`
	TextSHA256 string `json:"textSHA256"`
}

// sourceKeys are the record's front matter fields, each prefixed source_, in
// the order a source note writes them.
var sourceKeys = []string{"id", "url", "final_url", "captured_at", "imported_by", "method", "original", "sha256", "mime", "extractor", "extraction", "warning", "text_sha256"}

func sourceFields(r *SourceRecord) map[string]*string {
	return map[string]*string{"id": &r.ID, "url": &r.URL, "final_url": &r.FinalURL, "captured_at": &r.CapturedAt, "imported_by": &r.ImportedBy, "method": &r.Method, "original": &r.Original, "sha256": &r.SHA256, "mime": &r.MIME, "extractor": &r.Extractor, "extraction": &r.Extraction, "warning": &r.Warning, "text_sha256": &r.TextSHA256}
}

// ParseSource reads a source note's record, or nil when the note is not a
// source note or its record is malformed.
func ParseSource(content []byte) *SourceRecord {
	lines, _, _, err := FrontMatter(content)
	if err != nil {
		return nil
	}
	r := new(SourceRecord)
	fields := sourceFields(r)
	seen := map[string]bool{}
	for _, line := range lines {
		key, value, ok := strings.Cut(strings.TrimRight(line, "\r\n"), ":")
		if !ok || !strings.HasPrefix(key, "source_") {
			continue
		}
		key = strings.TrimPrefix(key, "source_")
		target, ok := fields[key]
		if !ok {
			continue
		}
		if seen[key] {
			return nil
		}
		seen[key] = true
		v, e := Scalar(value)
		if e != nil {
			return nil
		}
		*target = v
	}
	if len(r.ID) != 32 || len(r.SHA256) != 64 || !SourceOriginalPath(r.Original) {
		return nil
	}
	if _, err = hex.DecodeString(r.ID); err != nil {
		return nil
	}
	if _, err = hex.DecodeString(r.SHA256); err != nil {
		return nil
	}
	return r
}

// SourceNote writes a source note: front matter with the title, the
// archived-source kind, unreviewed status, container (its fmn-container, or ""
// for Notes) and the record, then a heading, a link to the original and the
// extracted text. text must already be inert Markdown, as the extractors write
// it with EscapeSourceText.
func SourceNote(title, container string, record SourceRecord, text string) []byte {
	var content strings.Builder
	fmt.Fprintf(&content, "---\ntitle: %s\nkind: archived-source\nstatus: unreviewed\n", strconv.Quote(title))
	if container != "" {
		fmt.Fprintf(&content, "fmn-container: %s\n", container)
	}
	fields := sourceFields(&record)
	for _, key := range sourceKeys {
		fmt.Fprintf(&content, "source_%s: %s\n", key, strconv.Quote(*fields[key]))
	}
	// External text has already been converted to inert Markdown by the capture layer.
	fmt.Fprintf(&content, "---\n\n# %s\n\n[Original file](/%s)\n\n", EscapeSourceText(title), record.Original)
	content.WriteString("## Extracted content\n\n")
	content.WriteString(text)
	return []byte(content.String())
}

// SourceURL reports whether value can be a source's URL: empty, or a public
// HTTP or HTTPS address without credentials of at most 4096 bytes on one line.
func SourceURL(value string) bool {
	if value == "" {
		return true
	}
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil && len(value) <= 4096 && !strings.ContainsAny(value, "\r\n")
}

// EscapeSourceText keeps extracted text from becoming executable markup or
// invented citations. Headings/page anchors are added by the extractor, not
// remote HTML.
func EscapeSourceText(value string) string {
	var b strings.Builder
	for _, r := range value {
		if strings.ContainsRune("\\`*_[]<>#|~", r) {
			b.WriteByte('\\')
		}
		if r != 0 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SourceOriginalPath reports whether value can be where a source's original
// is kept: a clean path under assets/ with a supported format's extension.
func SourceOriginalPath(value string) bool {
	if !strings.HasPrefix(value, "assets/") || path.Clean(value) != value || strings.ContainsAny(value, "\\\x00\r\n?#%") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return SourceFormatForName(value).MIME != ""
}
