package extract

import (
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"net/url"
	"strings"
)

// MaxExpandedLinks bounds how many outbound stories one roundup entry adds.
const MaxExpandedLinks = 12

// Link is an outbound story discovered in a roundup entry.
type Link struct {
	URL   string
	Title string
}

var skipHosts = map[string]bool{
	"news.ycombinator.com": true,
	"bubbles.town":         true,
	"twitter.com":          true,
	"x.com":                true,
	"facebook.com":         true,
	"instagram.com":        true,
	"reddit.com":           true,
	"linkedin.com":         true,
	"youtube.com":          true,
	"youtu.be":             true,
	"vimeo.com":            true,
	"tiktok.com":           true,
	"github.com":           true,
	"gitlab.com":           true,
	"news.google.com":      true,
	"pinterest.com":        true,
	"threads.net":          true,
}

var skipExactText = map[string]bool{
	"comments": true, "comment": true, "discussion": true, "discuss": true,
	"reply": true, "permalink": true, "share": true, "print": true,
	"email": true, "login": true, "log in": true, "sign in": true,
	"subscribe": true, "newsletter": true, "on bubbles": true,
	"on hacker news": true, "read comments": true,
}

var skipExtensions = map[string]bool{
	".pdf": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".svg": true, ".mp4": true, ".webm": true, ".mov": true,
	".mp3": true, ".ogg": true, ".wav": true, ".zip": true, ".gz": true,
	".tgz": true, ".rar": true, ".7z": true, ".exe": true, ".dmg": true,
	".iso": true, ".apk": true, ".rss": true, ".xml": true,
}

// ExtractLinks finds outbound article links in a roundup entry.
func ExtractLinks(content, entryURL string) []Link {
	base, err := url.Parse(entryURL)
	if err != nil || base.Host == "" {
		base = &url.URL{}
	}
	ctx := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(content), ctx)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	seenTitle := map[string]bool{}
	var out []Link
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, inCode bool) {
		if n.Type == html.ElementNode && (n.Data == "pre" || n.Data == "code") {
			inCode = true
		}
		if n.Type == html.ElementNode && n.Data == "a" && !inCode && len(out) < MaxExpandedLinks {
			if link, ok := candidateLink(n, base, seen, seenTitle); ok {
				out = append(out, link)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inCode)
		}
	}
	for _, n := range nodes {
		walk(n, false)
	}
	return out
}

func candidateLink(n *html.Node, base *url.URL, seen, seenTitle map[string]bool) (Link, bool) {
	href := attr(n, "href")
	if href == "" {
		return Link{}, false
	}
	raw := strings.TrimSpace(href)
	if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(strings.ToLower(raw), "javascript:") ||
		strings.HasPrefix(strings.ToLower(raw), "mailto:") || strings.HasPrefix(strings.ToLower(raw), "tel:") {
		return Link{}, false
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return Link{}, false
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return Link{}, false
	}
	host := strings.TrimPrefix(strings.ToLower(resolved.Hostname()), "www.")
	if host == "" || skipHosts[host] {
		return Link{}, false
	}
	if base.Host != "" && host == strings.TrimPrefix(strings.ToLower(base.Hostname()), "www.") {
		return Link{}, false
	}
	lowerPath := strings.ToLower(resolved.Path)
	for ext := range skipExtensions {
		if strings.HasSuffix(lowerPath, ext) {
			return Link{}, false
		}
	}
	title := cleanAnchorText(textOf(n))
	if title == "" {
		title = strings.TrimSpace(attr(n, "title"))
	}
	if len([]rune(title)) < 4 {
		return Link{}, false
	}
	lowerTitle := strings.ToLower(title)
	if skipExactText[lowerTitle] || strings.Contains(lowerTitle, "on bubbles") || strings.Contains(lowerTitle, "on hacker news") {
		return Link{}, false
	}
	resolved.Fragment = ""
	normalizeQuery(resolved)
	key := normalizeURL(resolved)
	titleKey := strings.ToLower(title)
	if seen[key] || seenTitle[titleKey] {
		return Link{}, false
	}
	seen[key] = true
	seenTitle[titleKey] = true
	return Link{URL: resolved.String(), Title: title}, true
}

func normalizeQuery(u *url.URL) {
	q := u.Query()
	for key := range q {
		lk := strings.ToLower(key)
		if strings.HasPrefix(lk, "utm_") || lk == "fbclid" || lk == "gclid" || lk == "mc_cid" || lk == "mc_eid" || lk == "ref_src" {
			q.Del(key)
		}
	}
	u.RawQuery = q.Encode()
}

func normalizeURL(u *url.URL) string {
	copy := *u
	if copy.Path != "/" {
		copy.Path = strings.TrimRight(copy.Path, "/")
	}
	copy.Host = strings.TrimPrefix(strings.ToLower(copy.Host), "www.")
	return copy.String()
}

func cleanAnchorText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " \t\n\r-–—|·•")
	return strings.Join(strings.Fields(s), " ")
}

func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}
