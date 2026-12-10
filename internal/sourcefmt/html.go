package sourcefmt

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"forgetmenote/internal/notefmt"
	"golang.org/x/net/html"
)

// HTMLText extracts a page's title and then the text of its body as inert Markdown
// with headings. Scripts, styles, navigation, forms and hidden elements are
// left out, and nothing linked is fetched.
func HTMLText(ctx context.Context, data []byte, limits Limits) (string, string, error) {
	if !utf8.Valid(data) {
		return "", "", errors.New("HTML text must be UTF-8; original encoding is not supported")
	}
	// Reject excessive node work before allocating a DOM, including empty markup.
	tokenizer := html.NewTokenizer(contextReader{ctx, bytes.NewReader(data)})
	tokenizer.SetMaxBuf(limits.TextBytes)
	for tokens := 0; ; tokens++ {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if tokens > 100000 {
			return "", "", errors.New("HTML exceeds 100000 tokens")
		}
		if tokenizer.Next() == html.ErrorToken {
			err := tokenizer.Err()
			if errors.Is(err, html.ErrBufferExceeded) {
				return "", "", errors.New("HTML token exceeds FMN_LIMIT_SOURCE_TEXT_BYTES")
			}
			if err != io.EOF {
				return "", "", err
			}
			break
		}
	}
	tree, err := html.Parse(contextReader{ctx, bytes.NewReader(data)})
	if err != nil {
		return "", "", errors.New("HTML could not be parsed")
	}
	var text, title strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if ctx.Err() != nil || text.Len() > limits.TextBytes {
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "svg", "template", "nav", "footer", "iframe", "form":
				return
			}
			for _, a := range n.Attr {
				if a.Key == "hidden" || a.Key == "aria-hidden" && a.Val == "true" {
					return
				}
			}
			if n.Data == "title" {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.TextNode {
						title.WriteString(c.Data)
					}
				}
				return
			}
			if n.Data == "head" {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Data == "title" {
						walk(c)
					}
				}
				return
			}
			if strings.Contains("|p|div|article|section|main|li|tr|blockquote|", "|"+n.Data+"|") {
				text.WriteString("\n\n")
			}
			if len(n.Data) == 2 && n.Data[0] == 'h' && n.Data[1] >= '1' && n.Data[1] <= '6' {
				text.WriteString("\n\n" + strings.Repeat("#", min(6, int(n.Data[1]-'0')+1)) + " ")
			}
			if n.Data == "br" {
				text.WriteString("\n\n")
			}
		}
		if n.Type == html.TextNode {
			v := strings.Join(strings.Fields(n.Data), " ")
			if v != "" {
				text.WriteString(notefmt.EscapeSourceText(v) + " ")
			}
		}
		if text.Len() > limits.TextBytes {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode && len(n.Data) == 2 && n.Data[0] == 'h' {
			text.WriteString("\n\n")
		}
	}
	walk(tree)
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if text.Len() > limits.TextBytes {
		return "", "", errors.New("extracted source text exceeds FMN_LIMIT_SOURCE_TEXT_BYTES")
	}
	return strings.Join(strings.Fields(title.String()), " "), strings.TrimSpace(text.String()) + "\n", nil
}
