package web

import (
	"strings"
	"testing"
)

func TestExtractWebContentPrefersMainAndDropsExecutableMarkup(t *testing.T) {
	raw := []byte(`<html><head><title> Example </title></head><body><nav>ignore me</nav><main><h1>Heading</h1><p>Hello <b>world</b>.</p><script>secret()</script></main><footer>ignore footer</footer></body></html>`)
	text, title, err := extractContent(raw, "text/html")
	if err != nil {
		t.Fatal(err)
	}
	if title != "Example" || !strings.Contains(text, "Heading") || !strings.Contains(text, "Hello world .") || strings.Contains(text, "ignore") || strings.Contains(text, "secret") {
		t.Fatalf("title=%q text=%q", title, text)
	}
}
