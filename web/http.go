package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/levmv/skot/internal/publichttp"
	"github.com/levmv/skot/internal/webtext"
	"golang.org/x/net/html"
)

// ErrURLNotAllowed identifies a URL rejected by the public-web destination policy.
var ErrURLNotAllowed = publichttp.ErrURLNotAllowed

var directHTTPClient = publichttp.HTTPOrHTTPS.NewClient()

func (client *Client) fetchHTTP(ctx context.Context, request FetchRequest) (FetchResponse, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, request.URL, nil)
	if err != nil {
		return FetchResponse{}, err
	}
	httpRequest.Header.Set("Accept", "text/html, text/plain, application/json;q=0.8")
	httpRequest.Header.Set("User-Agent", "Skot/1 web-fetch")
	response, err := client.http.Do(httpRequest)
	if err != nil {
		return FetchResponse{}, fmt.Errorf("request URL: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64*1024))
		return FetchResponse{}, &HTTPError{StatusCode: response.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return FetchResponse{}, fmt.Errorf("read page: %w", err)
	}
	truncated := len(raw) > maxResponseBytes
	if truncated {
		raw = raw[:maxResponseBytes]
	}
	text, title, err := extractContent(raw, strings.ToLower(response.Header.Get("Content-Type")))
	if err != nil {
		return FetchResponse{}, err
	}
	finalURL := request.URL
	if response.Request != nil && response.Request.URL != nil {
		finalURL = response.Request.URL.String()
	}
	return FetchResponse{URL: finalURL, Title: title, Text: text, Truncated: truncated}, nil
}

func extractContent(raw []byte, contentType string) (text, title string, err error) {
	prefix := strings.ToLower(string(raw[:min(len(raw), 256)]))
	switch {
	case strings.Contains(contentType, "text/html") || strings.Contains(prefix, "<html"):
		document, parseErr := html.Parse(strings.NewReader(string(raw)))
		if parseErr != nil {
			return "", "", fmt.Errorf("parse HTML: %w", parseErr)
		}
		if titleNode := findElement(document, func(node *html.Node) bool { return node.Data == "title" }); titleNode != nil {
			title = webtext.Compact(nodeText(titleNode), maxResponseBytes)
		}
		contentRoot := findContentRoot(document)
		var blocks []string
		var walk func(*html.Node)
		walk = func(node *html.Node) {
			if node.Type == html.ElementNode {
				if skipElement(node.Data) {
					return
				}
				if isContentBlock(node.Data) {
					if value := webtext.Compact(nodeText(node), maxResponseBytes); value != "" {
						if len(blocks) == 0 || blocks[len(blocks)-1] != value {
							blocks = append(blocks, value)
						}
					}
					return
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				walk(child)
			}
		}
		walk(contentRoot)
		if len(blocks) == 0 {
			return webtext.Compact(nodeText(contentRoot), maxResponseBytes), title, nil
		}
		return strings.Join(blocks, "\n\n"), title, nil
	case strings.Contains(contentType, "text/") || strings.Contains(contentType, "json") || contentType == "":
		return strings.TrimSpace(string(raw)), "", nil
	default:
		return "", "", fmt.Errorf("unsupported content type %q", contentType)
	}
}

func findContentRoot(document *html.Node) *html.Node {
	if main := findElement(document, func(node *html.Node) bool {
		return node.Data == "main" || hasAttribute(node, "role", "main")
	}); main != nil {
		return main
	}
	if article := findUniqueElement(document, func(node *html.Node) bool { return node.Data == "article" }); article != nil {
		return article
	}
	if body := findElement(document, func(node *html.Node) bool { return node.Data == "body" }); body != nil {
		return body
	}
	return document
}

func findElement(root *html.Node, matches func(*html.Node) bool) *html.Node {
	if root.Type == html.ElementNode && matches(root) {
		return root
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if found := findElement(child, matches); found != nil {
			return found
		}
	}
	return nil
}

func findUniqueElement(root *html.Node, matches func(*html.Node) bool) *html.Node {
	var found *html.Node
	var multiple bool
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if multiple {
			return
		}
		if node.Type == html.ElementNode && matches(node) {
			if found != nil {
				multiple = true
				return
			}
			found = node
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	if multiple {
		return nil
	}
	return found
}

func hasAttribute(node *html.Node, key, value string) bool {
	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, key) && strings.EqualFold(strings.TrimSpace(attribute.Val), value) {
			return true
		}
	}
	return false
}

func skipElement(tag string) bool {
	switch tag {
	case "script", "style", "noscript", "svg", "canvas", "nav", "footer", "header", "aside", "form", "dialog", "menu", "template", "iframe":
		return true
	default:
		return false
	}
}

func isContentBlock(tag string) bool {
	switch tag {
	case "p", "li", "pre", "blockquote", "h1", "h2", "h3", "h4", "h5", "h6", "td", "th", "dt", "dd", "figcaption":
		return true
	default:
		return false
	}
}

func nodeText(node *html.Node) string {
	var out strings.Builder
	var walk func(*html.Node)
	walk = func(current *html.Node) {
		if current.Type == html.ElementNode && skipElement(current.Data) {
			return
		}
		if current.Type == html.TextNode {
			out.WriteString(current.Data)
			out.WriteByte(' ')
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(node)
	return out.String()
}
