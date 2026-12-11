package extract

import (
	"math"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var allowedTags = map[string]bool{
	"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"blockquote": true, "pre": true, "code": true, "ul": true, "ol": true, "li": true,
	"dl": true, "dt": true, "dd": true, "em": true, "strong": true, "b": true, "i": true,
	"u": true, "s": true, "small": true, "sub": true, "sup": true, "br": true, "hr": true,
	"figure": true, "figcaption": true, "img": true, "a": true, "table": true,
	"thead": true, "tbody": true, "tfoot": true, "tr": true, "th": true, "td": true,
	"caption": true, "colgroup": true, "col": true, "cite": true, "time": true,
	"mark": true, "kbd": true, "samp": true, "var": true, "abbr": true, "q": true,
}

var dropTags = map[string]bool{
	"script": true, "style": true, "iframe": true, "noscript": true, "form": true,
	"button": true, "input": true, "select": true, "option": true, "textarea": true,
	"video": true, "audio": true, "canvas": true, "svg": true, "object": true,
	"embed": true, "applet": true, "map": true, "area": true, "base": true,
	"link": true, "meta": true, "template": true, "head": true, "title": true,
	"aside": true, "nav": true,
}

var moduleHeadings = map[string]bool{
	"next article": true, "next story": true, "up next": true, "read next": true,
	"related": true, "related articles": true, "related stories": true,
	"more stories": true, "more to read": true, "you may also like": true,
	"recommended": true, "most popular": true, "advertisement": true, "sponsored": true,
}

var voidTags = map[string]bool{"br": true, "hr": true, "img": true, "col": true}

// Sanitize rebuilds an article fragment with a small semantic allowlist.
// It returns XHTML-safe markup and plain text.
func Sanitize(fragment, baseURL, title string) (string, string, error) {
	base, _ := url.Parse(baseURL)
	ctx := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(fragment), ctx)
	if err != nil {
		return "", "", err
	}
	// Reparent the fragment roots under one holder first. ParseFragment
	// roots have no parent and no sibling links; operating on them
	// directly makes heading removal dereference a nil parent (panic)
	// and hides top-level headings from the module stripper.
	holder := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for _, n := range nodes {
		holder.AppendChild(n)
	}
	for stripDuplicateHeading(holder, title) {
	}
	stripModuleBlocks([]*html.Node{holder})
	out := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for c := holder.FirstChild; c != nil; c = c.NextSibling {
		copyNode(out, c, base)
	}
	holder = out
	var b strings.Builder
	for c := holder.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&b, c); err != nil {
			return "", "", err
		}
	}
	clean := strings.TrimSpace(b.String())
	text := plainText(clean)
	return clean, text, nil
}

// stripDuplicateHeading removes the first h1 matching the article title
// and reports whether it removed anything. Callers loop until it returns
// false so repeated duplicate headings are all dropped.
func stripDuplicateHeading(n *html.Node, title string) bool {
	want := normalizeTitle(title)
	if want == "" {
		return false
	}
	var find func(*html.Node) *html.Node
	find = func(node *html.Node) *html.Node {
		if node.Type == html.ElementNode && node.Data == "h1" && normalizeTitle(textOf(node)) == want {
			return node
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if got := find(c); got != nil {
				return got
			}
		}
		return nil
	}
	h := find(n)
	if h == nil || h.Parent == nil {
		return false
	}
	h.Parent.RemoveChild(h)
	return true
}

func stripModuleBlocks(nodes []*html.Node) {
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; {
			if c.Type == html.ElementNode && isHeading(c.Data) && moduleHeadings[normalizeTitle(textOf(c))] {
				// Remove this heading and the following siblings up to
				// (but not including) the next heading, then resume
				// there. Capture each next sibling before removing,
				// because RemoveChild detaches the removed node.
				resume := c
				for resume != nil {
					next := resume.NextSibling
					if resume != c && resume.Type == html.ElementNode && isHeading(resume.Data) {
						break
					}
					n.RemoveChild(resume)
					resume = next
				}
				c = resume
				continue
			}
			walk(c)
			c = c.NextSibling
		}
	}
	for _, n := range nodes {
		walk(n)
	}
}

func isHeading(tag string) bool {
	return tag == "h1" || tag == "h2" || tag == "h3" || tag == "h4" || tag == "h5" || tag == "h6"
}

func normalizeTitle(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func copyNode(dst, src *html.Node, base *url.URL) {
	switch src.Type {
	case html.TextNode:
		dst.AppendChild(&html.Node{Type: html.TextNode, Data: xmlClean(src.Data)})
		return
	case html.ElementNode:
		if dropTags[src.Data] {
			return
		}
		if !allowedTags[src.Data] {
			for c := src.FirstChild; c != nil; c = c.NextSibling {
				copyNode(dst, c, base)
			}
			return
		}
		el := &html.Node{Type: html.ElementNode, Data: src.Data}
		copyAttrs(el, src, base)
		if el.Data == "img" && attr(el, "src") == "" {
			return
		}
		if el.Data == "a" && attr(el, "href") == "" {
			for c := src.FirstChild; c != nil; c = c.NextSibling {
				copyNode(dst, c, base)
			}
			return
		}
		dst.AppendChild(el)
		if voidTags[src.Data] {
			return
		}
		for c := src.FirstChild; c != nil; c = c.NextSibling {
			copyNode(el, c, base)
		}
		return
	}
}

func copyAttrs(dst, src *html.Node, base *url.URL) {
	for _, a := range src.Attr {
		key := strings.ToLower(a.Key)
		val := xmlClean(strings.TrimSpace(a.Val))
		switch key {
		case "href":
			if dst.Data != "a" {
				continue
			}
			ref, err := url.Parse(val)
			if err != nil {
				continue
			}
			if base != nil {
				ref = base.ResolveReference(ref)
			}
			if ref.Scheme != "http" && ref.Scheme != "https" {
				continue
			}
			dst.Attr = append(dst.Attr, html.Attribute{Key: "href", Val: ref.String()})
		case "src":
			if dst.Data != "img" || !strings.HasPrefix(val, "images/") {
				continue
			}
			dst.Attr = append(dst.Attr, html.Attribute{Key: "src", Val: val})
		case "alt", "title":
			if val != "" {
				dst.Attr = append(dst.Attr, html.Attribute{Key: key, Val: val})
			}
		case "width", "height":
			if dst.Data == "img" && isPositiveInt(val) {
				dst.Attr = append(dst.Attr, html.Attribute{Key: key, Val: val})
			}
		case "colspan", "rowspan":
			if (dst.Data == "td" || dst.Data == "th") && isPositiveInt(val) {
				dst.Attr = append(dst.Attr, html.Attribute{Key: key, Val: val})
			}
		case "start":
			if dst.Data == "ol" && isPositiveInt(val) {
				dst.Attr = append(dst.Attr, html.Attribute{Key: "start", Val: val})
			}
		}
	}
}

func xmlClean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return r
		case r < 0x20:
			return -1
		case r == 0xFFFE || r == 0xFFFF:
			return -1
		default:
			return r
		}
	}, s)
}

func isPositiveInt(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// PlainText strips tags from a fragment and collapses whitespace.
func PlainText(fragment string) string {
	ctx := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(fragment), ctx)
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, n := range nodes {
		b.WriteString(textOf(n))
		b.WriteByte(' ')
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func plainText(fragment string) string { return PlainText(fragment) }

// ReadingMinutes estimates reading time at 220 words per minute.
func ReadingMinutes(text string) int {
	words := len(strings.Fields(text))
	if words == 0 {
		return 1
	}
	return int(math.Max(1, math.Ceil(float64(words)/220)))
}

// Summary cuts plain text to a readable excerpt without breaking a word.
func Summary(text string, max int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	cut := string(runes[:max])
	if i := strings.LastIndexByte(cut, ' '); i > max/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}

// TruncateTitle shortens a title at a word boundary for device rows.
func TruncateTitle(title string, max int) string {
	title = strings.Join(strings.Fields(title), " ")
	runes := []rune(title)
	if len(runes) <= max {
		return title
	}
	cut := string(runes[:max-1])
	if i := strings.LastIndexByte(cut, ' '); i > max/3 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:-") + "…"
}
