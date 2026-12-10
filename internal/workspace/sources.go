package workspace

import (
	"forgetmenote/internal/capacity"
	"github.com/Wrightworks-Studios/forgetmenote-core/notefmt"
	"strconv"
	"strings"
)

func MaxSourceBytes() int { return capacity.SourceBytes.Limit() }
func MaxSourceText() int  { return capacity.SourceTextBytes.Limit() }

type SourceCapture struct {
	OperationID string               `json:"operationId,omitempty"`
	Record      notefmt.SourceRecord `json:"record"`
	Title       string               `json:"title"`
	Original    []byte               `json:"original"`
	Text        string               `json:"text"`
}

type SourceVerification struct {
	OriginalStatus string `json:"originalStatus"`
	TextStatus     string `json:"textStatus"`
	OriginalState  string `json:"originalState"`
	TextState      string `json:"textState"`
	Revision       string `json:"revision"`
}

func rewriteSourceOriginal(content []byte, from, to string) []byte {
	record := notefmt.ParseSource(content)
	if record == nil {
		return content
	}
	moved := movedPath(record.Original, from, to)
	if moved == record.Original {
		return content
	}
	lines, body, newline, err := notefmt.FrontMatter(content)
	if err != nil {
		return content
	}
	for i, line := range lines {
		if strings.HasPrefix(line, "source_original:") {
			lines[i] = "source_original: " + strconv.Quote(moved) + newline
		}
	}
	return []byte("---" + newline + strings.Join(lines, "") + "---" + newline + string(body))
}
