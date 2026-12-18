package richtext

import (
	"strings"
	"testing"
)

// Every construct the grammar allows (SCHEMA.md §11.8) is accepted, and each
// allowed element appears at least once, so the accept list can't pass
// vacuously by checking only paragraphs.
func TestValidAcceptsEveryAllowedConstruct(t *testing.T) {
	cases := []string{
		``,
		"\n  \n",
		`<p></p>`,
		`<p>Hello</p>`,
		`<p>a<br>b</p>`,
		`<p><br></p>`,
		`<h2>Title</h2><h3>Sub</h3>`,
		`<p><strong>b</strong> <em>i</em> <u>u</u> <s>s</s></p>`,
		`<p><strong><em><u><s>all</s></u></em></strong></p>`,
		`<p><span data-size="small">s</span><span data-size="large">l</span><span data-size="x-large">x</span></p>`,
		`<p><a href="https://example.com/a?b=1&amp;c=2">link</a> <a href="http://x.org">h</a> <a href="mailto:a@b.c">m</a></p>`,
		`<p><a href="https://e.com"><strong>bold link</strong></a></p>`,
		`<ul><li>one</li><li>two</li></ul>`,
		"<ol>\n  <li>one</li>\n  <li>two<ol><li>nested</li></ol></li>\n</ol>",
		`<ul><li></li></ul>`,
		`<blockquote><p>quoted</p><ul><li>x</li></ul></blockquote>`,
		`<blockquote></blockquote>`,
		`<hr>`,
		"<p>Fish &amp; chips &lt;3 &gt; &quot;q&quot; it&#39;s</p>",
		`<p>raw > is fine, so is "quote" and ' apostrophe</p>`,
		"<p>emoji 🎉 and non breaking</p>",
		"<p>tab\there</p>\n<p>next</p>",
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if err := Validate(c); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", c, err)
		}
		for _, tag := range allowedTagsForTest {
			if strings.Contains(c, "<"+tag+">") || strings.Contains(c, "<"+tag+" ") {
				seen[tag] = true
			}
		}
	}
	for _, tag := range allowedTagsForTest {
		if !seen[tag] {
			t.Errorf("coverage: no accepted case uses <%s>", tag)
		}
	}
}

var allowedTagsForTest = []string{"p", "h2", "h3", "ul", "ol", "li", "blockquote", "hr", "br", "strong", "em", "u", "s", "span", "a"}

// The whole class of unsafe or non-canonical input is refused: scripts,
// styles, event handlers, other tags and attributes, bad URLs, comments,
// entities, case, spacing, misnesting and anything a browser would rearrange.
func TestValidRejectsEverythingElse(t *testing.T) {
	cases := map[string]string{
		"script":                 `<script>alert(1)</script>`,
		"script in p":            `<p><script>alert(1)</script></p>`,
		"style tag":              `<style>p{}</style>`,
		"style attr":             `<p style="color:red">x</p>`,
		"onclick":                `<p onclick="x()">x</p>`,
		"img onerror":            `<p><img src=x onerror=alert(1)></p>`,
		"img":                    `<p><img src="https://e.com/a.png"></p>`,
		"iframe":                 `<iframe src="https://e.com"></iframe>`,
		"svg":                    `<svg><script>alert(1)</script></svg>`,
		"math":                   `<math></math>`,
		"div":                    `<div>x</div>`,
		"h1":                     `<h1>x</h1>`,
		"h4":                     `<h4>x</h4>`,
		"b":                      `<p><b>x</b></p>`,
		"i":                      `<p><i>x</i></p>`,
		"font":                   `<p><font size="5">x</font></p>`,
		"uppercase tag":          `<P>x</P>`,
		"mixed case close":       `<p>x</P>`,
		"space in tag":           `<p >x</p>`,
		"self-closing br":        `<p>a<br/>b</p>`,
		"self-closing br space":  `<p>a<br />b</p>`,
		"closing br":             `<p>a</br>b</p>`,
		"closing hr":             `<hr></hr>`,
		"comment":                `<p>x<!-- c --></p>`,
		"top comment":            `<!-- c -->`,
		"doctype":                `<!DOCTYPE html><p>x</p>`,
		"cdata":                  `<p><![CDATA[x]]></p>`,
		"processing":             `<?xml version="1.0"?>`,
		"text at top":            `hello`,
		"text at top after p":    `<p>x</p>tail`,
		"inline at top":          `<strong>x</strong>`,
		"br at top":              `<br>`,
		"li at top":              `<li>x</li>`,
		"text in ul":             `<ul>text<li>x</li></ul>`,
		"p in li":                `<ul><li><p>x</p></li></ul>`,
		"p in p":                 `<p><p>x</p></p>`,
		"ul in p":                `<p><ul><li>x</li></ul></p>`,
		"h2 in p":                `<p><h2>x</h2></p>`,
		"hr in p":                `<p><hr></p>`,
		"blockquote in p":        `<p><blockquote><p>x</p></blockquote></p>`,
		"h2 in blockquote":       `<blockquote><h2>x</h2></blockquote>`,
		"text in blockquote":     `<blockquote>x</blockquote>`,
		"nested blockquote":      `<blockquote><blockquote></blockquote></blockquote>`,
		"text after nested list": `<ul><li>a<ul><li>b</li></ul>c</li></ul>`,
		"two lists in li":        `<ul><li>a<ul><li>b</li></ul><ul><li>c</li></ul></li></ul>`,
		"unclosed p":             `<p>x`,
		"unclosed strong":        `<p><strong>x</p>`,
		"misnested":              `<p><strong><em>x</strong></em></p>`,
		"stray close":            `</p>`,
		"wrong list close":       `<ul><li>x</li></ol>`,
		"bare lt":                `<p>a < b</p>`,
		"bare amp":               `<p>fish & chips</p>`,
		"unknown entity":         `<p>&nbsp;</p>`,
		"numeric entity":         `<p>&#60;script&#62;</p>`,
		"hex entity":             `<p>&#x3c;</p>`,
		"unterminated entity":    `<p>&amp</p>`,
		"nul":                    "<p>a\x00b</p>",
		"invalid utf8":           "<p>\xff</p>",
		"span no attr":           `<p><span>x</span></p>`,
		"span bad size":          `<p><span data-size="huge">x</span></p>`,
		"span extra attr":        `<p><span data-size="small" class="c">x</span></p>`,
		"span single quotes":     `<p><span data-size='small'>x</span></p>`,
		"span unquoted":          `<p><span data-size=small>x</span></p>`,
		"span uppercase attr":    `<p><span DATA-SIZE="small">x</span></p>`,
		"strong attr":            `<p><strong class="x">x</strong></p>`,
		"p attr":                 `<p dir="rtl">x</p>`,
		"a no href":              `<p><a>x</a></p>`,
		"a javascript":           `<p><a href="javascript:alert(1)">x</a></p>`,
		"a JAVASCRIPT":           `<p><a href="JAVASCRIPT:alert(1)">x</a></p>`,
		"a data":                 `<p><a href="data:text/html,x">x</a></p>`,
		"a vbscript":             `<p><a href="vbscript:x">x</a></p>`,
		"a relative":             `<p><a href="/api/v1/me">x</a></p>`,
		"a protocol-relative":    `<p><a href="//evil.example">x</a></p>`,
		"a upper scheme":         `<p><a href="HTTPS://e.com">x</a></p>`,
		"a space":                `<p><a href="https://e.com/a b">x</a></p>`,
		"a tab":                  "<p><a href=\"https://e.com/\ta\">x</a></p>",
		"a newline":              "<p><a href=\"java\nscript:x\">x</a></p>",
		"a entity scheme":        `<p><a href="javascript&#58;x">x</a></p>`,
		"a quote break":          `<p><a href="https://e.com" onclick="x">x</a></p>`,
		"a target":               `<p><a href="https://e.com" target="_blank">x</a></p>`,
		"a in a":                 `<p><a href="https://a.com"><a href="https://b.com">x</a></a></p>`,
		"a in strong in a":       `<p><a href="https://a.com"><strong><a href="https://b.com">x</a></strong></a></p>`,
		"a bare scheme":          `<p><a href="https://">x</a></p>`,
		"a lt in href":           `<p><a href="https://e.com/<x">x</a></p>`,
		"textarea":               `<textarea><p>x</p></textarea>`,
		"noscript":               `<noscript><p>x</p></noscript>`,
		"template":               `<template><p>x</p></template>`,
		"form":                   `<form><p>x</p></form>`,
		"base":                   `<base href="https://e.com">`,
		"meta":                   `<meta http-equiv="refresh" content="0">`,
		"link":                   `<link rel="stylesheet" href="x">`,
		"object":                 `<object data="x"></object>`,
		"lt slash space":         `<p>x</ p>`,
	}
	for name, c := range cases {
		if err := Validate(c); err == nil {
			t.Errorf("%s: Validate(%q) = nil, want an error", name, c)
		}
	}
}

func TestValidLimits(t *testing.T) {
	deep := strings.Repeat("<strong>", MaxDepth) + "x" + strings.Repeat("</strong>", MaxDepth)
	if err := Validate("<p>" + deep + "</p>"); err == nil {
		t.Errorf("nesting deeper than %d accepted", MaxDepth)
	}
	ok := strings.Repeat("<strong>", MaxDepth-1) + "x" + strings.Repeat("</strong>", MaxDepth-1)
	if err := Validate("<p>" + ok + "</p>"); err != nil {
		t.Errorf("nesting of exactly %d refused: %v", MaxDepth, err)
	}
	fill := strings.Repeat("a", MaxBytes-len("<p></p>"))
	if err := Validate("<p>" + fill + "</p>"); err != nil {
		t.Errorf("body of exactly MaxBytes refused: %v", err)
	}
	if err := Validate("<p>" + fill + "a</p>"); err == nil {
		t.Errorf("body over MaxBytes accepted")
	}
}

func TestPlainText(t *testing.T) {
	cases := map[string]string{
		``:                 ``,
		`<p>Hello</p>`:     `Hello`,
		`<p>a</p><p>b</p>`: "a\n\nb",
		`<p>a<br>b</p>`:    "a\nb",
		`<h2>T</h2><p><strong>bold</strong> x</p>`:                  "T\n\nbold x",
		`<ul><li>one</li><li>two</li></ul>`:                         "- one\n- two",
		`<ol><li>one</li><li>two</li></ol>`:                         "1. one\n2. two",
		`<ul><li>a<ol><li>b</li></ol></li></ul>`:                    "- a\n  1. b",
		`<p>x</p><hr><p>y</p>`:                                      "x\n\n---\n\ny",
		`<blockquote><p>q</p></blockquote>`:                         "> q",
		`<p>Fish &amp; chips &lt;3 &quot;q&quot; it&#39;s &gt;</p>`: `Fish & chips <3 "q" it's >`,
		`<p><a href="https://e.com">site</a></p>`:                   "site (https://e.com)",
		"<p>x</p>\n\n<p>y</p>":                                      "x\n\ny",
		`<p><span data-size="large">big</span></p>`:                 "big",
	}
	for in, want := range cases {
		if got := PlainText(in); got != want {
			t.Errorf("PlainText(%q) = %q, want %q", in, got, want)
		}
	}
	// An invalid body is never interpreted: it comes back unchanged, to be
	// shown escaped as plain text.
	bad := `<p onclick="x">a</p>`
	if got := PlainText(bad); got != bad {
		t.Errorf("PlainText of invalid input = %q, want it unchanged", got)
	}
	// No markup ever survives into the plain text of a valid body.
	for _, in := range []string{`<p><strong>s</strong><em>e</em><u>u</u><s>x</s></p>`, `<h3>h</h3><blockquote><ul><li>l</li></ul></blockquote>`} {
		if got := PlainText(in); strings.ContainsAny(got, "<") {
			t.Errorf("PlainText(%q) = %q still holds markup", in, got)
		}
	}
}
