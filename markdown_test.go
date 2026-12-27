package main

// Comment rendering tests ported from tests/test_tracker.py: markdown canvas
// for agents; raw HTML escaped BEFORE rendering so injection is impossible
// by construction.

import (
	"strings"
	"testing"
)

func TestCommentRendersMarkdownButNotInjection(t *testing.T) {
	out := string(renderComment("**bold** and `code`\n\n- one\n- two"))
	for _, want := range []string{"<strong>bold</strong>", "<code>code</code>", "<li>one</li>"} {
		if !strings.Contains(out, want) {
			t.Errorf("markdown output missing %q: %s", want, out)
		}
	}

	fenced := string(renderComment("evidence:\n\n```\nstates: 16, edges: 21\n```"))
	if !strings.Contains(fenced, "<pre>") || !strings.Contains(fenced, "states: 16") {
		t.Errorf("fenced code not rendered: %s", fenced)
	}

	evil := string(renderComment("<script>alert(1)</script>"))
	if strings.Contains(evil, "<script>") {
		t.Errorf("raw script tag leaked: %s", evil)
	}
	if !strings.Contains(evil, "&lt;script&gt;") {
		t.Errorf("script not escaped: %s", evil)
	}

	// tables are the bread and butter of agent evidence
	table := string(renderComment("| col | val |\n|---|---|\n| a | b |"))
	if !strings.Contains(table, "<table>") {
		t.Errorf("table not rendered: %s", table)
	}

	// every comment renders inside the cmt wrapper div
	if !strings.HasPrefix(string(renderComment("hi")), `<div class="cmt">`) {
		t.Error("comment not wrapped in cmt div")
	}
}
