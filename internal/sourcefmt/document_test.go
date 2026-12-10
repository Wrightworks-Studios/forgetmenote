package sourcefmt

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestNativeDocumentPackagesRejectTraversalAndDTD(t *testing.T) {
	for _, parts := range []map[string]string{
		{"../outside": "unsafe"},
		{"content.xml": `<!DOCTYPE document [<!ENTITY external SYSTEM "file:///etc/passwd">]><document>&external;</document>`},
	} {
		for _, ext := range []string{".pptx", ".odt", ".ods", ".odp"} {
			if _, _, _, err := StructuredText(context.Background(), ext, packageBytes(t, parts), testLimits); err == nil {
				t.Fatal("unsafe package accepted", ext)
			}
		}
	}
	if _, _, _, err := StructuredText(context.Background(), ".docx", packageBytes(t, referenceDOCX()), testLimits); err == nil || err.Error() != "unsupported native source format" {
		t.Fatal("a Word document read as structured sections", err)
	}
}

func TestOpenDocumentRepetitionsAreBoundedBeforeConversion(t *testing.T) {
	ordinary := packageBytes(t, map[string]string{"content.xml": `<office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0"><office:body><office:spreadsheet><table:table xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0"><table:table-column table:number-columns-repeated="3"/><table:table-row table:number-rows-repeated="2"><table:table-cell table:number-columns-repeated="3"/></table:table-row></table:table></office:spreadsheet></office:body></office:document-content>`})
	if _, _, _, err := StructuredText(context.Background(), ".ods", ordinary, testLimits); err != nil {
		t.Fatal("ordinary repeated rows and columns were rejected", err)
	}
	for _, row := range []string{
		`<table:table-row table:number-rows-repeated="100000000"><table:table-cell/></table:table-row>`,
		`<table:table-row><table:table-cell table:number-columns-repeated="100000000"/></table:table-row>`,
		`<table:table-row table:number-rows-repeated="1000"><table:table-cell table:number-columns-repeated="128"/></table:table-row>`,
	} {
		raw := packageBytes(t, map[string]string{"content.xml": `<table:table xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0">` + row + `</table:table>`})
		if _, _, _, err := StructuredText(context.Background(), ".ods", raw, testLimits); err == nil {
			t.Fatal("unbounded repeated cells reached the converter")
		}
	}
}

// The extractors' Markdown is the text of a source note: section headings
// that citations anchor to, and every source word inert.
func TestExtractorsWriteSourceNoteSections(t *testing.T) {
	ctx := context.Background()
	docx, err := DOCXText(ctx, packageBytes(t, referenceDOCX()), testLimits)
	want := "## Amber observatory\n\nMeasured Ægir at 14 grams.\n\n## Table 1\n\n### Rows 1–2\n\n| Row | A | B |\n| --- | --- | --- |\n| 1 | Sample | Mass |\n| 2 | Amber | 14 g |\n\n"
	if err != nil || docx != want {
		t.Fatalf("DOCX %q %v", docx, err)
	}
	xlsx, err := XLSXText(ctx, packageBytes(t, referenceXLSX()), testLimits)
	want = "## Sheet 1 — Observations\n\n### Rows 1–4\n\n| Row | A | B | C |\n| --- | --- | --- | --- |\n| 1 | Amber sample |  | 14 |\n| 2 | Rich text | 14 (cached formula result) |  |\n| 4 | Cobalt | =1+2 (no saved result) | TRUE |\n\n" +
		"## Sheet 2 — Supplement (hidden)\n\n### Rows 1–1\n\n| Row | A |\n| --- | --- |\n| 1 | Supplementary evidence |\n\n"
	if err != nil || xlsx != want {
		t.Fatalf("XLSX %q %v", xlsx, err)
	}
	title, epub, err := EPUBText(ctx, packageBytes(t, referenceEPUB()), testLimits)
	want = "## Chapter 1 — First observation\n\n### Amber \n\n\n\nFirst chapter evidence.\n\n\n## Chapter 2 — Later evidence\n\n### Cobalt \n\n\n\nSecond chapter evidence.\n\n\n"
	if err != nil || title != "Observatory field book" || epub != want {
		t.Fatalf("EPUB %q %q %v", title, epub, err)
	}
	ns := `xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0"`
	odt := packageBytes(t, map[string]string{"content.xml": `<office:document-content ` + ns + `><office:body><office:text><text:h text:outline-level="1">Amber title</text:h><text:p>Cobalt <text:span>paragraph</text:span> [link](javascript:evil)</text:p><table:table><table:table-row><table:table-cell/></table:table-row></table:table></office:text></office:body></office:document-content>`})
	markdown, extractor, state, err := StructuredText(ctx, ".odt", odt, testLimits)
	want = "## Section 1\n\n### Amber title\n\nCobalt paragraph \\[link\\](javascript:evil)\n\nTable text could not be extracted. See the original file.\n\n"
	if err != nil || markdown != want || extractor != "ForgetMeNote native OpenDocument XML v1" || state != "partial" {
		t.Fatalf("ODT %q %q %q %v", markdown, extractor, state, err)
	}
}

func TestHTMLTextIsInert(t *testing.T) {
	title, text, err := HTMLText(context.Background(), []byte(`<title>Grammar</title><h1>Evidence</h1><p>Rare amber root.</p><script>secret()</script><p hidden>hidden</p><p>[evil](javascript:alert(1)) &lt;img src=x&gt;</p>`), testLimits)
	if err != nil || title != "Grammar" || text != "## Evidence \n\n\n\nRare amber root. \n\n\\[evil\\](javascript:alert(1)) \\<img src=x\\>\n" {
		t.Fatalf("%q %q %v", title, text, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := HTMLText(ctx, []byte("<p>a</p>"), testLimits); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if _, _, err := HTMLText(context.Background(), []byte("<!--"+strings.Repeat("x", 100)), Limits{TextBytes: 64}); err == nil || err.Error() != "HTML token exceeds FMN_LIMIT_SOURCE_TEXT_BYTES" {
		t.Fatalf("oversized token: %v", err)
	}
}

// Text can outgrow the limit in escaping or conversion after each format's
// own reader accepted it.
func TestConvertedTextStaysWithinItsLimit(t *testing.T) {
	limits := Limits{TextBytes: 64}
	_, _, _, err := renderDocumentResult(documentResult{Extractor: "test", Unit: "page", Sections: []documentSection{{Number: 1, Blocks: []documentBlock{{Kind: "text", Text: strings.Repeat("x", 128)}}}}}, limits)
	if err == nil || err.Error() != "extraction exceeds FMN_LIMIT_SOURCE_TEXT_BYTES" {
		t.Fatalf("converted text: %v", err)
	}
	text := NewText(4)
	if n, err := text.Write([]byte("abcde")); n != 0 || err == nil || text.String() != "" {
		t.Fatal("a write past the limit was kept")
	}
	if _, err := text.Write([]byte("abcd")); err != nil || text.String() != "abcd" {
		t.Fatal("a write within the limit failed", err)
	}
}

func TestSuppliedTextKeepsEveryWordLiteral(t *testing.T) {
	text := SuppliedText{Unit: "slide", Sections: []SuppliedSection{{Number: 1, Title: "Opening *bold*", Text: "# Not a heading <b>"}, {Number: 2}}}
	markdown, readable, err := RenderSupplied("Agent v1", text, testLimits)
	if err != nil || !readable || markdown != "## Slide 1 — Opening \\*bold\\*\n\n\\# Not a heading \\<b\\>\n\n## Slide 2\n\n" {
		t.Fatalf("%q %t %v", markdown, readable, err)
	}
	if _, readable, err := RenderSupplied("Agent v1", SuppliedText{Unit: "page", Sections: []SuppliedSection{{Number: 1, Text: " "}}}, testLimits); err != nil || readable {
		t.Fatal("blank text read as readable", err)
	}
	for message, text := range map[string]SuppliedText{
		"text.unit must be page, slide, sheet, segment or section":          {Unit: "chapter", Sections: []SuppliedSection{{Number: 1}}},
		"text needs at least one section":                                   {Unit: "page"},
		"number sections from 1 with none skipped: section 1 is numbered 2": {Unit: "page", Sections: []SuppliedSection{{Number: 2}}},
		"section 1's title must be one line of at most 200 characters":      {Unit: "page", Sections: []SuppliedSection{{Number: 1, Title: "a\nb"}}},
		"section 1's text must be UTF-8 without NUL characters":             {Unit: "page", Sections: []SuppliedSection{{Number: 1, Text: "\x00"}}},
		"supplied text exceeds FMN_LIMIT_SOURCE_TEXT_BYTES":                 {Unit: "page", Sections: []SuppliedSection{{Number: 1, Text: strings.Repeat("x", 65)}}},
	} {
		if _, _, err := RenderSupplied("Agent v1", text, Limits{TextBytes: 64}); err == nil || err.Error() != message {
			t.Errorf("%s: %v", message, err)
		}
	}
}
