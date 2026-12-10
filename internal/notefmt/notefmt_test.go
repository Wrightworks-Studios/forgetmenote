package notefmt

import (
	"errors"
	"strings"
	"testing"
)

func TestFrontMatterKeepsLineEndingsAndBody(t *testing.T) {
	for _, test := range []struct {
		content, newline, body string
		lines                  []string
	}{
		{"---\ntitle: A\n---\n# A\n", "\n", "# A\n", []string{"title: A\n"}},
		{"---\r\ntitle: A\r\ntags: [x]\r\n---\r\nBody", "\r\n", "Body", []string{"title: A\r\n", "tags: [x]\r\n"}},
		{"# No front matter\n", "\n", "# No front matter\n", nil},
		{"---\n---\n", "\n", "", []string{}},
	} {
		lines, body, newline, err := FrontMatter([]byte(test.content))
		if err != nil || string(body) != test.body || newline != test.newline || strings.Join(lines, "|") != strings.Join(test.lines, "|") || (lines == nil) != (test.lines == nil) {
			t.Errorf("%q: %q %q %q %v", test.content, lines, body, newline, err)
		}
	}
	for _, content := range []string{"---\ntitle: A\n# A\n", "---\n" + strings.Repeat("x: y\n", 20000) + "---\n"} {
		lines, body, _, err := FrontMatter([]byte(content))
		if !errors.Is(err, ErrInvalid) || err.Error() != "front matter needs a closing --- line within 64 KiB" || lines != nil || string(body) != content {
			t.Errorf("unclosed front matter: %v", err)
		}
		if string(MarkdownBody([]byte(content))) != content {
			t.Error("a malformed note lost its body")
		}
	}
	if string(MarkdownBody([]byte("---\ntitle: A\n---\nBody\n"))) != "Body\n" {
		t.Error("body kept its front matter")
	}
}

func TestScalarRefusesStructure(t *testing.T) {
	for raw, want := range map[string]string{
		"plain":                              "plain",
		"  spaced  # comment":                "spaced",
		`"quoted # not a comment" # comment`: "quoted # not a comment",
		`"escaped \" quote"`:                 `escaped " quote`,
		"'single ''quoted'''":                "single 'quoted'",
		"":                                   "",
		"# only a comment":                   "",
	} {
		if got, err := Scalar(raw); err != nil || got != want {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
	for raw, message := range map[string]string{
		`"unclosed`:       "unclosed quoted value",
		`"a" b`:           "unexpected text after value",
		"'unclosed":       "unclosed quoted value",
		"[a, b]":          "use a simple text value or edit this field in Markdown",
		"*alias":          "use a simple text value or edit this field in Markdown",
		"key: value":      "use a simple text value or edit this field in Markdown",
		"|":               "use a simple text value or edit this field in Markdown",
		"{mapping: true}": "use a simple text value or edit this field in Markdown",
	} {
		if _, err := Scalar(raw); !errors.Is(err, ErrInvalid) || err.Error() != message {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

func TestHasFieldFindsQuotedSpellings(t *testing.T) {
	for content, want := range map[string]bool{
		"---\nfmn-id: x\n---\n":           true,
		"---\r\n\"fmn-id\": x\r\n---\r\n": true,
		"---\n'fmn-id': x\n":              true,
		"---\ntitle: x\n---\nfmn-id: x\n": false,
		"fmn-id: x\n":                     false,
		"---\nfmn-identity: x\n---\n":     false,
	} {
		if HasField([]byte(content), "fmn-id") != want {
			t.Errorf("%q: want %t", content, want)
		}
	}
}

func TestPropertiesAndTheirSpans(t *testing.T) {
	content := "---\ntitle: \"Field notes\"\nauthor: kept\ntags:\n- fire\n- 'old tongue'\nkind: reference # comment\norder: 2.5\ncover: assets/cover.png\n---\nBody\n"
	p, spans, err := ParseProperties([]byte(content))
	if err != nil || p.Title != "Field notes" || p.Kind != "reference" || p.Status != "" || strings.Join(p.Tags, "|") != "fire|old tongue" || *p.Order != 2.5 || *p.Cover != "assets/cover.png" {
		t.Fatalf("%+v %v", p, err)
	}
	if spans["title"] != (Span{0, 1}) || spans["tags"] != (Span{2, 5}) || spans["kind"] != (Span{5, 6}) || spans["cover"] != (Span{7, 8}) || len(spans) != 4 {
		t.Fatalf("spans %v", spans)
	}
	if p, _, err := ParseProperties([]byte("---\ntags: [fire, 'old tongue', \"scholar, law\"]\norder: NaN\n---\n")); err != nil || len(p.Tags) != 3 || p.Tags[2] != "scholar, law" || p.Order != nil {
		t.Fatalf("flow tags %+v %v", p, err)
	}
	if p, _, err := ParseProperties([]byte("# Only a body\n")); err != nil || p.Tags == nil || len(p.Tags) != 0 {
		t.Fatalf("no front matter %+v %v", p, err)
	}
	for content, message := range map[string]string{
		"---\ntags: [unfinished\n---\n":     "tags: unclosed tag list",
		"---\ntags: *alias\n---\n":          "tags: tags must be a list",
		"---\ntags: [a] b\n---\n":           "tags: unexpected text after tags",
		"---\ntitle: |\n  multiline\n---\n": "title: use a simple text value or edit this field in Markdown",
		"---\ntitle: A\n  continued\n---\n": "complex title value; edit it in Markdown",
		"---\ntags: [a]\ntags: [b]\n---\n":  "duplicate tags field; edit it in Markdown",
		"---\ntags:\n- a\n\n- b\n---\n":     "tag lists with interleaved comments or blank lines must be edited in Markdown",
		"---\ntitle: A\n":                   "front matter needs a closing --- line within 64 KiB",
	} {
		if _, _, err := ParseProperties([]byte(content)); !errors.Is(err, ErrInvalid) || err.Error() != message {
			t.Errorf("%q: %v", content, err)
		}
	}
	// A partly read note keeps what it read before the refusal.
	if p, _, err := ParseProperties([]byte("---\ntitle: Kept\nkind: [x]\n---\n")); err == nil || p.Title != "Kept" {
		t.Fatalf("partial %+v %v", p, err)
	}
}

func TestCoverPaths(t *testing.T) {
	for value, want := range map[string]bool{
		"assets/cover.png":     true,
		"assets/a/b.JPEG":      true,
		"assets/cover.svg":     false,
		"cover.png":            false,
		"assets/../cover.png":  false,
		"assets/.hidden/a.png": false,
		"assets/a.png?x=1":     false,
		"assets/" + strings.Repeat("a", 510) + ".png": false,
	} {
		if ValidCoverPath(value) != want {
			t.Errorf("%q: want %t", value, want)
		}
	}
}

func TestSourceNoteRoundTripsItsRecord(t *testing.T) {
	record := SourceRecord{
		ID: strings.Repeat("ab", 16), URL: "https://example.com/a", Method: "uploaded", CapturedAt: "2026-12-10T00:00:00Z",
		Original: "assets/sources/" + strings.Repeat("ab", 16) + "/" + strings.Repeat("0", 64) + ".pdf",
		SHA256:   strings.Repeat("0", 64), MIME: "application/pdf", Extractor: `Poppler "v1"`, Extraction: "extracted",
		Warning: "Check it.\nTwice.", TextSHA256: strings.Repeat("1", 64),
	}
	note := SourceNote("A *bold* [title]", "archive", record, "## Page 1\n\nText\n")
	want := "---\ntitle: \"A *bold* [title]\"\nkind: archived-source\nstatus: unreviewed\nfmn-container: archive\n" +
		"source_id: \"" + record.ID + "\"\nsource_url: \"https://example.com/a\"\nsource_final_url: \"\"\nsource_captured_at: \"2026-12-10T00:00:00Z\"\n" +
		"source_imported_by: \"\"\nsource_method: \"uploaded\"\nsource_original: \"" + record.Original + "\"\nsource_sha256: \"" + record.SHA256 + "\"\n" +
		"source_mime: \"application/pdf\"\nsource_extractor: \"Poppler \\\"v1\\\"\"\nsource_extraction: \"extracted\"\nsource_warning: \"Check it.\\nTwice.\"\n" +
		"source_text_sha256: \"" + record.TextSHA256 + "\"\n---\n\n# A \\*bold\\* \\[title\\]\n\n[Original file](/" + record.Original + ")\n\n## Extracted content\n\n## Page 1\n\nText\n"
	if string(note) != want {
		t.Fatalf("source note:\n%s\nwant:\n%s", note, want)
	}
	got := ParseSource(note)
	if got == nil || *got != record {
		t.Fatalf("record %+v", got)
	}
	if ParseSource(SourceNote("A", "", record, "")) == nil {
		t.Fatal("a note without a container lost its record")
	}
	for name, change := range map[string]func(*SourceRecord){
		"short ID":         func(r *SourceRecord) { r.ID = "ab" },
		"hex ID":           func(r *SourceRecord) { r.ID = strings.Repeat("zz", 16) },
		"checksum":         func(r *SourceRecord) { r.SHA256 = strings.Repeat("g", 64) },
		"original outside": func(r *SourceRecord) { r.Original = "notes/a.pdf" },
		"original format":  func(r *SourceRecord) { r.Original = "assets/sources/a.exe" },
	} {
		changed := record
		change(&changed)
		if ParseSource(SourceNote("A", "", changed, "")) != nil {
			t.Errorf("%s: accepted", name)
		}
	}
	duplicate := strings.Replace(string(note), "source_mime:", "source_mime: \"text/plain\"\nsource_mime:", 1)
	if ParseSource([]byte(duplicate)) != nil {
		t.Error("duplicate field accepted")
	}
}

func TestSourceURLs(t *testing.T) {
	for value, want := range map[string]bool{
		"":                           true,
		"https://example.com/a?b=c":  true,
		"http://example.com":         true,
		"ftp://example.com/a":        false,
		"https://user@example.com/a": false,
		"https:///path":              false,
		"https://example.com/a\nb":   false,
		"https://example.com/" + strings.Repeat("a", 4096): false,
	} {
		if SourceURL(value) != want {
			t.Errorf("%q: want %t", value, want)
		}
	}
}

func TestEscapedSourceTextStaysLiteral(t *testing.T) {
	in := "# Heading [link](javascript:x) <b>*em*</b> `code` _u_ ~s~ a|b \\ \x00end"
	want := "\\# Heading \\[link\\](javascript:x) \\<b\\>\\*em\\*\\</b\\> \\`code\\` \\_u\\_ \\~s\\~ a\\|b \\\\ end"
	if got := EscapeSourceText(in); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestSourceFormatCatalog(t *testing.T) {
	formats := SourceFormats()
	seen := map[string]bool{}
	for _, format := range formats {
		if format.Name == "" || format.MIME == "" || len(format.Extensions) == 0 || format.Description == "" || format.MaxBytes != 0 {
			t.Errorf("incomplete format %+v", format)
		}
		for _, ext := range format.Extensions {
			if seen[ext] || ext != strings.ToLower(ext) || !strings.HasPrefix(ext, ".") {
				t.Errorf("extension %q", ext)
			}
			seen[ext] = true
		}
	}
	if SourceFormatForName("Book.EPUB").MIME != "application/epub+zip" || SourceFormatForName("a.htm").Name != "Webpage" || SourceFormatForName("a.exe").MIME != "" {
		t.Error("lookup by name")
	}
	if SourceFormatForMIME("application/pdf").Extensions[0] != ".pdf" || SourceFormatForMIME("text/x-unknown").Name != "" {
		t.Error("lookup by MIME")
	}
	if !SourceOriginalPath("assets/sources/a/b.docx") || SourceOriginalPath("assets/sources//b.docx") || SourceOriginalPath("assets/.x/b.docx") || SourceOriginalPath("assets/a/b.docx#x") {
		t.Error("original paths")
	}
}
