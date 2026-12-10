package notefmt

import (
	"fmt"
	"math"
	pathpkg "path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Properties are the flat front matter fields ForgetMeNote edits.
type Properties struct {
	Cover  *string  `json:"cover,omitempty"`
	Order  *float64 `json:"order,omitempty"`
	Title  string   `json:"title"`
	Kind   string   `json:"kind"`
	Status string   `json:"status"`
	Tags   []string `json:"tags"`
}

// Span is the front matter lines a property occupies, lines[Start:End] of
// FrontMatter's lines.
type Span struct{ Start, End int }

// ParseProperties reads a note's title, kind, status, tags and cover, and its
// wiki order, with the lines each edited property spans, so an editor can
// replace them and keep every other line. On an error it returns the
// properties read so far.
func ParseProperties(content []byte) (Properties, map[string]Span, error) {
	m := Properties{Tags: []string{}}
	ranges := map[string]Span{}
	lines, _, _, err := FrontMatter(content)
	if err != nil {
		return m, ranges, err
	}
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r\n")
		key, value, ok := strings.Cut(line, ":")
		if ok && key == "order" {
			// Wiki navigation order is optional reading guidance: anything but
			// one plain finite number stays in the Markdown and is never an error.
			if v, e := Scalar(value); e == nil && m.Order == nil {
				if n, e := strconv.ParseFloat(v, 64); e == nil && !math.IsInf(n, 0) && !math.IsNaN(n) {
					m.Order = &n
				}
			}
			continue
		}
		if !ok || !(key == "title" || key == "kind" || key == "status" || key == "tags" || key == "cover") {
			continue
		}
		if _, exists := ranges[key]; exists {
			return m, ranges, invalid(fmt.Sprintf("duplicate %s field; edit it in Markdown", key))
		}
		r := Span{i, i + 1}
		if key == "tags" {
			m.Tags, err = tagList(value)
			if strings.TrimSpace(value) == "" {
				for j := i + 1; j < len(lines); j++ {
					trimmed := strings.TrimSpace(lines[j])
					if !strings.HasPrefix(trimmed, "- ") {
						if trimmed == "" || strings.HasPrefix(trimmed, "#") {
							for k := j + 1; k < len(lines); k++ {
								tail := strings.TrimSpace(lines[k])
								if tail == "" || strings.HasPrefix(tail, "#") {
									continue
								}
								if strings.HasPrefix(tail, "- ") {
									return m, ranges, invalid("tag lists with interleaved comments or blank lines must be edited in Markdown")
								}
								break
							}
						}
						break
					}
					var v string
					v, err = Scalar(strings.TrimPrefix(trimmed, "- "))
					if err != nil {
						break
					}
					m.Tags = append(m.Tags, v)
					r.End = j + 1
				}
			}
		} else {
			var v string
			v, err = Scalar(value)
			switch key {
			case "cover":
				m.Cover = &v
			case "title":
				m.Title = v
			case "kind":
				m.Kind = v
			case "status":
				m.Status = v
			}
		}
		if err != nil {
			return m, ranges, fmt.Errorf("%s: %w", key, err)
		}
		if r.End < len(lines) {
			next := lines[r.End]
			trimmed := strings.TrimSpace(next)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") && (strings.HasPrefix(next, " ") || strings.HasPrefix(next, "\t")) {
				return m, ranges, invalid(fmt.Sprintf("complex %s value; edit it in Markdown", key))
			}
		}
		ranges[key] = r
		i = r.End - 1
	}
	return m, ranges, nil
}

func tagList(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}, nil
	}
	if !strings.HasPrefix(raw, "[") {
		return nil, invalid("tags must be a list")
	}
	tags := []string{}
	start := 1
	quote := byte(0)
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		if quote != 0 {
			if quote == '"' && c == '\\' {
				i++
				continue
			}
			if c == quote {
				if quote == '\'' && i+1 < len(raw) && raw[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c != ',' && c != ']' {
			continue
		}
		part := strings.TrimSpace(raw[start:i])
		if part != "" {
			v, err := Scalar(part)
			if err != nil {
				return nil, err
			}
			tags = append(tags, v)
		}
		start = i + 1
		if c == ']' {
			rest := strings.TrimSpace(raw[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return nil, invalid("unexpected text after tags")
			}
			return tags, nil
		}
	}
	return nil, invalid("unclosed tag list")
}

// ValidCoverPath reports whether value can be a note's cover: an image under
// assets/, named from the notebook root whatever the note's folder.
func ValidCoverPath(value string) bool {
	if len(value) > 512 || !utf8.ValidString(value) || !strings.HasPrefix(value, "assets/") || pathpkg.Clean(value) != value || strings.ContainsAny(value, "\\\x00\r\n?#%") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	switch strings.ToLower(pathpkg.Ext(value)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".avif":
		return true
	}
	return false
}
