// Package richtext checks and reads TimeStamp rich text v1 (SCHEMA.md §11.8):
// the strict HTML subset the writing editor stores in an entry's body when
// body_format is "html".
//
// The checker never repairs input. A body is either exactly in the grammar or
// refused, so the stamped bytes are always the bytes the person's editor wrote,
// and nothing a browser would rearrange (or run) can get in.
package richtext

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// FormatHTML is the only body_format value besides absent/null (plain text).
	FormatHTML = "html"
	// MaxBytes is the largest rich body accepted.
	MaxBytes = 1 << 20
	// MaxDepth is the deepest element nesting accepted.
	MaxDepth = 32
)

// ErrInvalid is returned for any body outside the grammar.
var ErrInvalid = errors.New("invalid rich text")

// node is one parsed element or text run.
type node struct {
	tag      string // "" for text
	attr     string // data-size value or href (raw, entities still encoded)
	text     string // decoded text for text nodes
	children []*node
}

type parser struct {
	s     string
	i     int
	depth int
	link  bool
}

func (p *parser) fail(format string, args ...any) error {
	return fmt.Errorf("%w: at byte %d: %s", ErrInvalid, p.i, fmt.Sprintf(format, args...))
}

// Validate reports whether s is TimeStamp rich text v1.
func Validate(s string) error {
	_, err := parse(s)
	return err
}

func parse(s string) ([]*node, error) {
	if len(s) > MaxBytes {
		return nil, fmt.Errorf("%w: over %d bytes", ErrInvalid, MaxBytes)
	}
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("%w: not UTF-8", ErrInvalid)
	}
	if strings.IndexByte(s, 0) >= 0 {
		return nil, fmt.Errorf("%w: NUL byte", ErrInvalid)
	}
	p := &parser{s: s}
	var out []*node
	for {
		p.skipWS()
		if p.i >= len(p.s) {
			return out, nil
		}
		n, err := p.block(true)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
}

func isWS(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func (p *parser) skipWS() {
	for p.i < len(p.s) && isWS(p.s[p.i]) {
		p.i++
	}
}

func (p *parser) eat(lit string) bool {
	if strings.HasPrefix(p.s[p.i:], lit) {
		p.i += len(lit)
		return true
	}
	return false
}

func (p *parser) enter() error {
	p.depth++
	if p.depth > MaxDepth {
		return p.fail("nested deeper than %d", MaxDepth)
	}
	return nil
}

func (p *parser) leave() { p.depth-- }

// block parses one block element. top is true at the document level, where
// headings, quotes and lines are allowed; inside a quote only paragraphs and
// lists are.
func (p *parser) block(top bool) (*node, error) {
	switch {
	case p.eat("<p>"):
		return p.inlineElem("p")
	case top && p.eat("<h2>"):
		return p.inlineElem("h2")
	case top && p.eat("<h3>"):
		return p.inlineElem("h3")
	case p.eat("<ul>"):
		return p.list("ul")
	case p.eat("<ol>"):
		return p.list("ol")
	case top && p.eat("<blockquote>"):
		if err := p.enter(); err != nil {
			return nil, err
		}
		n := &node{tag: "blockquote"}
		for {
			p.skipWS()
			if p.eat("</blockquote>") {
				p.leave()
				return n, nil
			}
			if p.i >= len(p.s) {
				return nil, p.fail("unclosed <blockquote>")
			}
			c, err := p.block(false)
			if err != nil {
				return nil, err
			}
			n.children = append(n.children, c)
		}
	case top && p.eat("<hr>"):
		return &node{tag: "hr"}, nil
	}
	return nil, p.fail("expected a block element")
}

func (p *parser) inlineElem(tag string) (*node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	n := &node{tag: tag}
	kids, _, err := p.inline(tag, false)
	if err != nil {
		return nil, err
	}
	n.children = kids
	p.leave()
	return n, nil
}

func (p *parser) list(tag string) (*node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	n := &node{tag: tag}
	for {
		p.skipWS()
		if p.eat("</" + tag + ">") {
			p.leave()
			return n, nil
		}
		if !p.eat("<li>") {
			return nil, p.fail("expected <li> or </%s>", tag)
		}
		if err := p.enter(); err != nil {
			return nil, err
		}
		li := &node{tag: "li"}
		kids, sub, err := p.inline("li", true)
		if err != nil {
			return nil, err
		}
		li.children = kids
		if sub != nil {
			li.children = append(li.children, sub)
		}
		p.leave()
		n.children = append(n.children, li)
	}
}

var sizes = map[string]bool{"small": true, "large": true, "x-large": true}

var simpleInline = []string{"strong", "em", "u", "s"}

// inline parses inline content up to </closeTag>. In a list item
// (allowList) it may end with one nested list, after which only whitespace
// may come before </li>.
func (p *parser) inline(closeTag string, allowList bool) ([]*node, *node, error) {
	var out []*node
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			out = append(out, &node{text: text.String()})
			text.Reset()
		}
	}
	closer := "</" + closeTag + ">"
	for {
		if p.i >= len(p.s) {
			return nil, nil, p.fail("unclosed <%s>", closeTag)
		}
		switch p.s[p.i] {
		case '&':
			r, err := p.entity()
			if err != nil {
				return nil, nil, err
			}
			text.WriteString(r)
			continue
		case '<':
		default:
			text.WriteByte(p.s[p.i])
			p.i++
			continue
		}
		flush()
		if p.eat(closer) {
			return out, nil, nil
		}
		if allowList && (strings.HasPrefix(p.s[p.i:], "<ul>") || strings.HasPrefix(p.s[p.i:], "<ol>")) {
			tag := p.s[p.i+1 : p.i+3]
			p.i += 4
			sub, err := p.list(tag)
			if err != nil {
				return nil, nil, err
			}
			p.skipWS()
			if !p.eat(closer) {
				return nil, nil, p.fail("only whitespace may follow a nested list in <li>")
			}
			return out, sub, nil
		}
		if p.eat("<br>") {
			out = append(out, &node{tag: "br"})
			continue
		}
		matched := false
		for _, tag := range simpleInline {
			if p.eat("<" + tag + ">") {
				matched = true
				n, err := p.inlineChild(tag, "")
				if err != nil {
					return nil, nil, err
				}
				out = append(out, n)
				break
			}
		}
		if matched {
			continue
		}
		if p.eat(`<span data-size="`) {
			v, err := p.attrValue()
			if err != nil {
				return nil, nil, err
			}
			if !sizes[v] {
				return nil, nil, p.fail("unknown data-size %q", v)
			}
			n, err := p.inlineChild("span", v)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, n)
			continue
		}
		if p.eat(`<a href="`) {
			if p.link {
				return nil, nil, p.fail("a link inside a link")
			}
			v, err := p.attrValue()
			if err != nil {
				return nil, nil, err
			}
			if !validURL(v) {
				return nil, nil, p.fail("link must be http(s) or mailto")
			}
			p.link = true
			n, err := p.inlineChild("a", v)
			p.link = false
			if err != nil {
				return nil, nil, err
			}
			out = append(out, n)
			continue
		}
		return nil, nil, p.fail("tag not allowed here")
	}
}

func (p *parser) inlineChild(tag, attr string) (*node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	kids, _, err := p.inline(tag, false)
	if err != nil {
		return nil, err
	}
	p.leave()
	return &node{tag: tag, attr: attr, children: kids}, nil
}

// attrValue reads a double-quoted value (the opening quote already eaten)
// and the closing `">`. It returns the raw value, entities still encoded,
// after checking every & starts an allowed entity.
func (p *parser) attrValue() (string, error) {
	end := strings.IndexByte(p.s[p.i:], '"')
	if end < 0 {
		return "", p.fail("unterminated attribute")
	}
	v := p.s[p.i : p.i+end]
	if strings.ContainsAny(v, "<>") {
		return "", p.fail("< or > in an attribute")
	}
	for j := 0; j < len(v); j++ {
		if v[j] == '&' && !hasEntityPrefix(v[j:]) {
			return "", p.fail("bad entity in an attribute")
		}
	}
	p.i += end + 1
	if !p.eat(">") {
		return "", p.fail("only one attribute is allowed")
	}
	return v, nil
}

var entities = []struct{ enc, dec string }{
	{"&amp;", "&"}, {"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", `"`}, {"&#39;", "'"},
}

func hasEntityPrefix(s string) bool {
	for _, e := range entities {
		if strings.HasPrefix(s, e.enc) {
			return true
		}
	}
	return false
}

func (p *parser) entity() (string, error) {
	for _, e := range entities {
		if p.eat(e.enc) {
			return e.dec, nil
		}
	}
	return "", p.fail("unknown entity")
}

func decodeEntities(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '&' {
			found := false
			for _, e := range entities {
				if strings.HasPrefix(s[i:], e.enc) {
					b.WriteString(e.dec)
					i += len(e.enc)
					found = true
					break
				}
			}
			if found {
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func validURL(raw string) bool {
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	for _, scheme := range []string{"https://", "http://", "mailto:"} {
		if strings.HasPrefix(raw, scheme) && len(raw) > len(scheme) {
			return true
		}
	}
	return false
}

// PlainText returns the plain text of a valid rich body (SCHEMA.md §11.8):
// blocks separated by a blank line, list items on their own lines with "- "
// or "1. " (nested lists indented two spaces), quotes prefixed "> ", <br> as a
// line break, <hr> as "---", links as "text (url)", entities decoded. An
// invalid body is returned unchanged, to be shown as plain text.
func PlainText(s string) string {
	nodes, err := parse(s)
	if err != nil {
		return s
	}
	return blocksText(nodes)
}

func blocksText(nodes []*node) string {
	var parts []string
	for _, n := range nodes {
		t := blockText(n)
		if strings.TrimSpace(t) == "" {
			continue
		}
		parts = append(parts, t)
	}
	return strings.Join(parts, "\n\n")
}

func blockText(n *node) string {
	switch n.tag {
	case "hr":
		return "---"
	case "ul", "ol":
		return listText(n, "")
	case "blockquote":
		inner := blocksText(n.children)
		if inner == "" {
			return ""
		}
		lines := strings.Split(inner, "\n")
		for i, l := range lines {
			if l == "" {
				lines[i] = ">"
			} else {
				lines[i] = "> " + l
			}
		}
		return strings.Join(lines, "\n")
	default:
		return inlineText(n.children)
	}
}

func listText(n *node, indent string) string {
	var lines []string
	for i, li := range n.children {
		marker := "- "
		if n.tag == "ol" {
			marker = strconv.Itoa(i+1) + ". "
		}
		var inl []*node
		var sub *node
		for _, c := range li.children {
			if c.tag == "ul" || c.tag == "ol" {
				sub = c
			} else {
				inl = append(inl, c)
			}
		}
		lines = append(lines, indent+marker+inlineText(inl))
		if sub != nil {
			lines = append(lines, listText(sub, indent+"  "))
		}
	}
	return strings.Join(lines, "\n")
}

func inlineText(nodes []*node) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.tag {
		case "":
			b.WriteString(n.text)
		case "br":
			b.WriteByte('\n')
		case "a":
			inner := inlineText(n.children)
			url := decodeEntities(n.attr)
			if inner == url || inner == "" {
				b.WriteString(url)
			} else {
				b.WriteString(inner + " (" + url + ")")
			}
		default:
			b.WriteString(inlineText(n.children))
		}
	}
	return b.String()
}
