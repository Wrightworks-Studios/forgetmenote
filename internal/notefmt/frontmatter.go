// Package notefmt reads and writes what a ForgetMeNote note says about itself:
// its front matter, the flat properties ForgetMeNote edits there, and the
// record of a source note. It holds the catalog of source formats and the
// escaping that keeps a source's extracted text inert Markdown.
package notefmt

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
)

// ErrInvalid classifies front matter its author must correct before it can be
// read or edited. Each refusal keeps its own message.
var ErrInvalid = errors.New("invalid note front matter")

type invalid string

func (e invalid) Error() string      { return string(e) }
func (invalid) Is(target error) bool { return target == ErrInvalid }

// FrontMatter splits a note into its front matter lines, each with its line
// ending, and its body. A note without front matter is all body. newline is
// the opening line's ending, "\n" or "\r\n".
//
// Properties deliberately support flat text fields and string tag lists, not a
// second general-purpose YAML editor. Unknown fields retain their original bytes.
func FrontMatter(content []byte) (lines []string, body []byte, newline string, err error) {
	newline = "\n"
	if bytes.HasPrefix(content, []byte("---\r\n")) {
		newline = "\r\n"
	} else if !bytes.HasPrefix(content, []byte("---\n")) {
		return nil, content, newline, nil
	}
	// Only the header needs line storage. Splitting a whole large note here
	// copies and indexes its body again for every metadata/identity read.
	lines = []string{}
	offset := len("---") + len(newline)
	for offset < len(content) {
		line := content[offset:]
		if end := bytes.IndexByte(line, '\n'); end >= 0 {
			line = line[:end+1]
		}
		offset += len(line)
		if bytes.Equal(bytes.TrimRight(line, "\r\n"), []byte("---")) {
			return lines, content[offset:], newline, nil
		}
		if offset > 65536 {
			break
		}
		lines = append(lines, string(line))
	}
	return nil, content, newline, invalid("front matter needs a closing --- line within 64 KiB")
}

// HasField reports whether a note's front matter names field, in any quoting.
// Reserved fields must still trigger validation in malformed or oversized
// headers, so it scans their actual extent without allocating a copy of the
// note body.
func HasField(content []byte, field string) bool {
	if !bytes.HasPrefix(content, []byte("---\n")) && !bytes.HasPrefix(content, []byte("---\r\n")) {
		return false
	}
	_, remaining, _ := bytes.Cut(content, []byte("\n"))
	for len(remaining) > 0 {
		var line []byte
		line, remaining, _ = bytes.Cut(remaining, []byte("\n"))
		if bytes.Equal(bytes.TrimSuffix(line, []byte("\r")), []byte("---")) {
			break
		}
		key, _, ok := bytes.Cut(line, []byte(":"))
		if ok {
			value, err := Scalar(string(key))
			if err == nil && value == field {
				return true
			}
		}
	}
	return false
}

// Scalar reads one flat YAML value: plain, single- or double-quoted, with an
// optional trailing comment. Anything more complex is refused.
func Scalar(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") {
		return "", nil
	}
	if raw[0] == '"' {
		// Find the closing quote without treating a quoted # as a comment.
		end := 1
		for end < len(raw) {
			if raw[end] == '\\' {
				end += 2
				continue
			}
			if raw[end] == '"' {
				break
			}
			end++
		}
		if end >= len(raw) {
			return "", invalid("unclosed quoted value")
		}
		rest := strings.TrimSpace(raw[end+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", invalid("unexpected text after value")
		}
		return strconv.Unquote(raw[:end+1])
	}
	if raw[0] == '\'' {
		var value strings.Builder
		for i := 1; i < len(raw); i++ {
			if raw[i] != '\'' {
				value.WriteByte(raw[i])
				continue
			}
			if i+1 < len(raw) && raw[i+1] == '\'' {
				value.WriteByte('\'')
				i++
				continue
			}
			rest := strings.TrimSpace(raw[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				break
			}
			return value.String(), nil
		}
		return "", invalid("unclosed quoted value")
	}
	if i := strings.Index(raw, " #"); i >= 0 {
		raw = strings.TrimSpace(raw[:i])
	}
	if strings.ContainsAny(raw, "\r\n") || strings.ContainsAny(raw[:1], "[{|>&*!%@`}") || strings.Contains(raw, ": ") {
		return "", invalid("use a simple text value or edit this field in Markdown")
	}
	return raw, nil
}

// MarkdownBody is a note without its front matter, or the whole note when its
// front matter is malformed.
func MarkdownBody(content []byte) []byte {
	_, body, _, err := FrontMatter(content)
	if err != nil {
		return content
	}
	return body
}
