package workspace

import (
	"bytes"
	"path"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// IsArtifact identifies notebook documents. Archived originals and attachments
// under assets have separate delivery and authorization rules.
func IsArtifact(p string) bool {
	return strings.HasSuffix(p, ".html") && !strings.HasPrefix(p, "assets/") && !strings.HasPrefix(p, "comments/")
}

func IsNote(p string) bool { return strings.HasSuffix(p, ".md") || IsArtifact(p) }

type artifactText struct {
	title, description, text, id, container string
	containerStart, containerEnd            int
	containerError                          string
	idStart, idEnd                          int
}

// Read static text without running the document. Token offsets let a duplicate
// replace its identity without serializing or otherwise changing the HTML.
func readArtifact(raw []byte) (artifactText, error) {
	return scanArtifact(raw, nil)
}

func scanArtifact(raw []byte, link func(html.Token, int, int, int)) (artifactText, error) {
	var out artifactText
	var title, body strings.Builder
	var skip string
	var skipDepth int
	var separator rune
	// Keep inline words together and separate rows and paragraphs, so a
	// visible table becomes citable text with its labels and values intact.
	boundary := func(tag string) {
		switch tag {
		case "address", "article", "aside", "blockquote", "br", "caption", "dd", "details", "div", "dl", "dt", "fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hr", "li", "main", "nav", "ol", "p", "pre", "section", "summary", "table", "tr", "ul":
			separator = '\n'
		case "td", "th":
			if separator == 0 {
				separator = ' '
			}
		}
	}
	inTitle := false
	tokens := html.NewTokenizer(bytes.NewReader(raw))
	offset := 0
	for {
		kind := tokens.Next()
		start := offset
		offset += len(tokens.Raw())
		switch kind {
		case html.ErrorToken:
			out.title = strings.Join(strings.Fields(title.String()), " ")
			out.text = body.String()
			return out, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			t := tokens.Token()
			if skip != "" {
				if t.Data == skip {
					skipDepth++
				}
				continue
			}
			boundary(t.Data)
			switch t.Data {
			case "script", "style", "template", "noscript":
				skip, skipDepth = t.Data, 1
			case "a", "fmn-embed", "link":
				if link == nil {
					continue
				}
				if t.Data == "link" && !slices.ContainsFunc(t.Attr, func(a html.Attribute) bool {
					return a.Key == "rel" && strings.EqualFold(a.Val, "fmn-data")
				}) {
					continue
				}
				attr := "href"
				if t.Data == "fmn-embed" {
					attr = "src"
				}
				for i, a := range t.Attr {
					if a.Key == attr {
						link(t, i, start, offset)
						break
					}
				}
			case "title":
				inTitle = true
			case "meta":
				var name, value string
				for _, attr := range t.Attr {
					switch attr.Key {
					case "name":
						name = attr.Val
					case "content":
						value = attr.Val
					}
				}
				switch strings.ToLower(name) {
				case containerField:
					if out.containerEnd != 0 || value != "draft" && value != "archive" {
						out.containerError = "use one fmn-container meta tag with draft or archive"
					}
					out.container, out.containerStart, out.containerEnd = value, start, offset
				case "description":
					out.description = value
				case "fmn-id":
					if out.id != "" || !ValidNoteID(value) {
						return out, invalidInput("invalid or duplicate artifact fmn-id")
					}
					out.id, out.idStart, out.idEnd = value, start, offset
				}
			}
		case html.EndTagToken:
			name, _ := tokens.TagName()
			if skip != "" {
				if string(name) == skip {
					skipDepth--
					if skipDepth == 0 {
						skip = ""
					}
				}
				continue
			}
			boundary(string(name))
			if string(name) == "title" {
				inTitle = false
			}
		case html.TextToken:
			if skip != "" {
				continue
			}
			if inTitle {
				title.Write(tokens.Text())
				continue
			}
			for _, r := range string(tokens.Text()) {
				if unicode.IsSpace(r) {
					if separator == 0 {
						separator = ' '
					}
					continue
				}
				if separator != 0 && body.Len() != 0 {
					body.WriteRune(separator)
				}
				separator = 0
				body.WriteRune(r)
			}
		}
	}
}

func artifactEntry(p string, content []byte) Entry {
	a, err := readArtifact(content)
	entry := Entry{Path: p, Title: shortenPreview(a.title, 160), Metadata: &Metadata{ID: a.id, Title: a.title, Kind: "artifact", Container: a.container, ContainerError: a.containerError}}
	if err != nil {
		entry.MetadataError = err.Error()
	}
	if a.description == "" {
		a.description = a.text
	}
	entry.Excerpt = shortenPreview(a.description, 240)
	return entry
}

func artifactSearchText(a artifactText) string {
	return strings.Join([]string{a.title, a.description, a.text}, "\n")
}

func DocumentMetadata(p string, raw []byte) (Metadata, error) {
	if IsArtifact(p) {
		a, err := readArtifact(raw)
		return Metadata{ID: a.id, Title: a.title, Kind: "artifact", Container: a.container, ContainerError: a.containerError}, err
	}
	return ParseMetadata(raw)
}

func documentID(p string, raw []byte) (string, error) {
	if IsArtifact(p) {
		a, err := readArtifact(raw)
		return a.id, err
	}
	return NoteID(raw)
}

func withDocumentID(p string, raw []byte, id string) ([]byte, error) {
	if !IsArtifact(p) {
		return WithNoteID(raw, id)
	}
	a, err := readArtifact(raw)
	if err != nil {
		return nil, err
	}
	if a.id == "" {
		return raw, nil
	}
	return bytes.Join([][]byte{raw[:a.idStart], []byte(`<meta name="fmn-id" content="` + id + `">`), raw[a.idEnd:]}, nil), nil
}

func noteExtension(p string) string { return path.Ext(p) }

// ArtifactLinks lists notebook navigation, embed and data-note destinations in source order.
func ArtifactLinks(raw []byte) []string {
	var links []string
	scanArtifact(raw, func(t html.Token, i, _, _ int) { links = append(links, t.Attr[i].Val) })
	return links
}

// ArtifactPassageText is the visible text of a pinned HTML document. Both
// passage splitting and citation display use offsets in this text.
func ArtifactPassageText(content []byte) string {
	a, _ := readArtifact(content)
	return strings.TrimSpace(a.title + "\n\n" + a.text)
}

func SearchableNoteText(p, content string) string {
	if !IsArtifact(p) {
		return SearchableText(content)
	}
	a, _ := readArtifact([]byte(content))
	return artifactSearchText(a)
}

func rewriteArtifactLinks(raw []byte, oldNote, newNote, from, to string) []byte {
	var out bytes.Buffer
	last := 0
	scanArtifact(raw, func(t html.Token, i, start, end int) {
		value := movedHref(t.Attr[i].Val, oldNote, newNote, from, to)
		if value == t.Attr[i].Val {
			return
		}
		out.Write(raw[last:start])
		t.Attr[i].Val = value
		out.WriteString(t.String())
		last = end
	})
	if last == 0 {
		return raw
	}
	out.Write(raw[last:])
	return out.Bytes()
}

// HTMLHeadOffset locates the start of the head while preserving the doctype,
// root and head attributes. Documents with an implicit head work too.
func HTMLHeadOffset(source []byte) int {
	tokens := html.NewTokenizer(bytes.NewReader(source))
	pos := 0
	for {
		kind := tokens.Next()
		switch kind {
		case html.DoctypeToken, html.CommentToken:
		case html.TextToken:
			if len(bytes.TrimSpace(tokens.Raw())) != 0 {
				return pos
			}
		case html.StartTagToken:
			name, _ := tokens.TagName()
			if string(name) == "head" {
				return pos + len(tokens.Raw())
			}
			if string(name) != "html" {
				return pos
			}
		default:
			return pos
		}
		pos += len(tokens.Raw())
	}
}

func documentContainer(p string, raw []byte) (string, error) {
	if !IsArtifact(p) {
		return ParseContainer(raw)
	}
	a, err := readArtifact(raw)
	if a.containerError != "" {
		return "", invalidInput(a.containerError)
	}
	return a.container, err
}

func WithDocumentContainer(p string, raw []byte, container string) ([]byte, error) {
	if !IsArtifact(p) {
		return WithContainer(raw, container)
	}
	if container != "" && container != "draft" && container != "archive" {
		return nil, invalidInput("choose Notes, Drafts, or Archives")
	}
	a, err := readArtifact(raw)
	if err != nil {
		return nil, err
	}
	if a.containerError != "" {
		return nil, invalidInput(a.containerError)
	}
	start, end := a.containerStart, a.containerEnd
	if end == 0 {
		start = HTMLHeadOffset(raw)
		end = start
	}
	var tag []byte
	if container != "" {
		tag = []byte(`<meta name="fmn-container" content="` + container + `">`)
	}
	return bytes.Join([][]byte{raw[:start], tag, raw[end:]}, nil), nil
}

func DocumentRangeExcerpts(p string, raw []byte, ranges [][2]int, query string) []string {
	if !IsArtifact(p) {
		return MarkdownRangeExcerpts(raw, ranges, query)
	}
	result := make([]string, len(ranges))
	for i, bounds := range ranges {
		result[i] = plainSearchExcerpt(string(raw[bounds[0]:bounds[1]]), query)
	}
	return result
}

func DocumentExcerpt(p string, raw []byte, query string) string {
	if !IsArtifact(p) {
		return SearchExcerpt(raw, query)
	}
	return plainSearchExcerpt(SearchableNoteText(p, string(raw)), query)
}
