package main

// Markdown comment rendering for the timeline. Comments are authored mostly
// by agents, who are native markdown writers — give them a canvas worth
// writing on. Raw HTML is escaped FIRST and markdown-rendered second, so
// injection is impossible by construction regardless of what the markdown
// library passes through. Tradeoff: no inline HTML in comments, which
// comments never needed anyway.

import (
	"bytes"
	"html/template"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
)

var md = goldmark.New(
	goldmark.WithExtensions(
		extension.Table, // tables are the bread and butter of agent evidence
		extension.Strikethrough,
	),
	// unsafe stays OFF: any raw HTML that survived the pre-escape gets
	// escaped again rather than passed through — defense in depth.
	goldmark.WithRendererOptions(
		html.WithXHTML(),
	),
)

// htmlEsc is Python's html.escape(str(x), quote=True): & < > " '.
func htmlEsc(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&#x27;",
	)
	return r.Replace(s)
}

// truncateRunes slices s to at most n runes (Python len/slice semantics),
// reporting whether truncation happened. Byte-slicing would cut mid-rune and
// garble CJK titles.
func truncateRunes(s string, n int) (string, bool) {
	runes := []rune(s)
	if len(runes) <= n {
		return s, false
	}
	return string(runes[:n]), true
}

// escNoQuote is Python's html.escape(s, quote=False): & < > only. The comment
// pipeline escapes quotes nowhere — the markdown renderer owns quoting.
func escNoQuote(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	)
	return r.Replace(s)
}

// renderComment renders one timeline comment body. The result is pre-escaped
// trusted HTML — return it as template.HTML so templates can inject it
// without double-escaping.
func renderComment(text string) template.HTML {
	escaped := escNoQuote(text)
	var buf bytes.Buffer
	if err := md.Convert([]byte(escaped), &buf); err != nil {
		// markdown cannot fail on plain text; if it somehow does, the
		// escaped text is already safe to show verbatim
		return template.HTML("<div class=\"cmt\">" + escaped + "</div>")
	}
	return template.HTML("<div class=\"cmt\">" + buf.String() + "</div>")
}
