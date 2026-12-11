// Package epub builds a small, e-ink friendly EPUB 3 file with EPUB 2 NCX fallback.
package epub

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"html"
	"sort"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/warreth/miniflux-epub-bridge/internal/model"
)

// Options controls EPUB-only extras.
type Options struct {
	IncludeQR bool
}

type chapter struct {
	file          string
	id            string
	title         string
	minutes       int
	piece         *model.Piece
	item          *model.Item
	intro         bool
	section       string
	introChildren []navEntry
}

type navEntry struct {
	title    string
	file     string
	minutes  int
	children []navEntry
}

type plan struct {
	chapters []chapter
	nav      []navEntry
	images   map[string]model.Image
}

// Build renders a complete EPUB. The caller owns the bytes.
func Build(book *model.Book, opts Options) ([]byte, error) {
	if book == nil || len(book.Sections) == 0 {
		return nil, fmt.Errorf("epub: nothing to build")
	}
	p, err := makePlan(book, opts)
	if err != nil {
		return nil, err
	}
	if len(p.chapters) == 0 {
		return nil, fmt.Errorf("epub: no chapters")
	}
	bookID := newUUID()
	modified := book.GeneratedAt
	if modified.IsZero() {
		modified = time.Now().UTC()
	}
	if book.Date.IsZero() {
		book.Date = modified
	}
	if book.Language == "" {
		book.Language = "en"
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if err := writeMimetype(zw); err != nil {
		return nil, err
	}
	container := `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>
`
	if err := addFile(zw, "META-INF/container.xml", container, modified); err != nil {
		return nil, err
	}
	if err := addFile(zw, "OEBPS/style.css", stylesheet, modified); err != nil {
		return nil, err
	}
	if err := addFile(zw, "OEBPS/00_overview.xhtml", overviewXHTML(book, p), modified); err != nil {
		return nil, err
	}
	for i := range p.chapters {
		ch := &p.chapters[i]
		xhtml := chapterXHTML(book, ch, opts)
		if err := addFile(zw, "OEBPS/"+ch.file, xhtml, modified); err != nil {
			return nil, err
		}
	}
	if err := addFile(zw, "OEBPS/nav.xhtml", navXHTML(book, p), modified); err != nil {
		return nil, err
	}
	if err := addFile(zw, "OEBPS/toc.ncx", ncxXML(book, p, bookID), modified); err != nil {
		return nil, err
	}
	if err := addFile(zw, "OEBPS/content.opf", opfXML(book, p, bookID, modified), modified); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(p.images))
	for name := range p.images {
		names = append(names, name)
	}
	sortStrings(names)
	for _, name := range names {
		img := p.images[name]
		if err := addBinaryFile(zw, "OEBPS/"+name, img.Data, modified); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func makePlan(book *model.Book, opts Options) (*plan, error) {
	p := &plan{images: map[string]model.Image{}}
	for s := range book.Sections {
		section := &book.Sections[s]
		var sectionNav navEntry
		sectionTitle := section.Title
		if sectionTitle == "" {
			sectionTitle = "Articles"
		}
		sectionNav.title = sectionTitle
		for i := range section.Items {
			item := &section.Items[i]
			valid := make([]*model.Piece, 0, len(item.Pieces))
			for pi := range item.Pieces {
				piece := &item.Pieces[pi]
				if piece.Title == "" && piece.HTML == "" && piece.Placeholder == "" {
					continue
				}
				valid = append(valid, piece)
			}
			if len(valid) == 0 {
				continue
			}
			expanded := item.Expanded && len(valid) > 0
			var itemNav navEntry
			itemNav.title = item.Title
			introIndex := -1
			if expanded {
				intro := chapter{
					file:    fmt.Sprintf("ch%02d.xhtml", len(p.chapters)+1),
					id:      fmt.Sprintf("ch%02d", len(p.chapters)+1),
					title:   item.Title,
					minutes: 1,
					item:    item,
					intro:   true,
					section: sectionTitle,
				}
				introIndex = len(p.chapters)
				p.chapters = append(p.chapters, intro)
				itemNav.file = intro.file
				itemNav.minutes = 1
			}
			for _, piece := range valid {
				ch := chapter{
					file:    fmt.Sprintf("ch%02d.xhtml", len(p.chapters)+1),
					id:      fmt.Sprintf("ch%02d", len(p.chapters)+1),
					title:   piece.Title,
					minutes: piece.ReadingMinutes,
					piece:   piece,
					item:    item,
					section: sectionTitle,
				}
				p.chapters = append(p.chapters, ch)
				nav := navEntry{title: piece.Title, file: ch.file, minutes: piece.ReadingMinutes}
				if expanded {
					itemNav.children = append(itemNav.children, nav)
					p.chapters[introIndex].introChildren = append(p.chapters[introIndex].introChildren, nav)
				} else {
					itemNav = nav
				}
				for _, img := range piece.Images {
					if img.Name == "" || len(img.Data) == 0 {
						continue
					}
					if _, exists := p.images[img.Name]; !exists {
						p.images[img.Name] = img
					}
				}
				if opts.IncludeQR && piece.URL != "" {
					if name, data, err := qrImage(piece.URL); err == nil {
						if _, exists := p.images[name]; !exists {
							p.images[name] = model.Image{Name: name, MediaType: "image/png", Data: data, Width: 160, Height: 160, Alt: "QR code for the source link"}
						}
					}
				}
			}
			if itemNav.file != "" {
				sectionNav.children = append(sectionNav.children, itemNav)
			}
		}
		if len(sectionNav.children) > 0 {
			sectionNav.file = firstFile(sectionNav)
			p.nav = append(p.nav, sectionNav)
		}
	}
	return p, nil
}

func firstFile(n navEntry) string {
	if n.file != "" {
		return n.file
	}
	for _, c := range n.children {
		if f := firstFile(c); f != "" {
			return f
		}
	}
	return ""
}

func (p *plan) chapterByFile(file string) *chapter {
	for i := range p.chapters {
		if p.chapters[i].file == file {
			return &p.chapters[i]
		}
	}
	return nil
}

func chapterXHTML(book *model.Book, ch *chapter, opts Options) string {
	lang := book.Language
	if lang == "" {
		lang = "en"
	}
	var b strings.Builder
	b.WriteString(xhtmlHead(ch.title, lang))
	b.WriteString(`<body>`)
	b.WriteString("\n")
	if ch.intro {
		fmt.Fprintf(&b, `<p class="kicker">%s</p>`+"\n", esc(ch.section))
		fmt.Fprintf(&b, `<h1>%s</h1>`+"\n", esc(ch.title))
		if ch.item.Author != "" {
			fmt.Fprintf(&b, `<p class="byline">%s</p>`+"\n", esc(ch.item.Author))
		}
		count := len(ch.item.Pieces)
		fmt.Fprintf(&b, `<p class="dek">This roundup was expanded into %d %s. Each one has its own chapter.</p>`+"\n", count, plural(count, "story", "stories"))
		b.WriteString(`<ul class="chapter-list">` + "\n")
		for _, child := range ch.introChildren {
			label := esc(child.title)
			if label == "" {
				label = "Untitled"
			}
			fmt.Fprintf(&b, `<li><a href="%s">%s</a> <span class="mins">%s</span></li>`+"\n", esc(child.file), label, minutes(child.minutes))
		}
		b.WriteString("</ul>\n")
	} else {
		piece := ch.piece
		if piece == nil {
			piece = &model.Piece{Title: ch.title}
		}
		kicker := ch.section
		if piece.SiteName != "" && !strings.EqualFold(piece.SiteName, ch.section) {
			kicker = kicker + " · " + piece.SiteName
		}
		fmt.Fprintf(&b, `<p class="kicker">%s</p>`+"\n", esc(kicker))
		fmt.Fprintf(&b, `<h1>%s</h1>`+"\n", esc(piece.Title))
		if piece.Byline != "" {
			fmt.Fprintf(&b, `<p class="byline">By %s</p>`+"\n", esc(piece.Byline))
		}
		if piece.Placeholder != "" {
			fmt.Fprintf(&b, `<div class="placeholder"><p><strong>This link was not included.</strong> %s</p>`+"\n", esc(piece.Placeholder))
			if piece.URL != "" {
				fmt.Fprintf(&b, `<p class="placeholder-url">%s</p>`+"\n", esc(piece.URL))
			}
			b.WriteString("</div>\n")
		} else {
			b.WriteString(`<div class="article">` + "\n")
			b.WriteString(piece.HTML)
			b.WriteString("\n</div>\n")
		}
		if opts.IncludeQR && piece.URL != "" {
			name, _, err := qrImage(piece.URL)
			if err == nil {
				b.WriteString(`<div class="qr">` + "\n")
				fmt.Fprintf(&b, `<img src="%s" width="160" height="160" alt="QR code for the source link"/>`+"\n", esc(name))
				b.WriteString(`<p class="qr-url">` + esc(piece.URL) + `</p>` + "\n")
				b.WriteString("</div>\n")
			}
		}
	}
	b.WriteString("</body>\n</html>\n")
	return b.String()
}

func overviewXHTML(book *model.Book, p *plan) string {
	lang := book.Language
	if lang == "" {
		lang = "en"
	}
	title := book.Title
	if title == "" {
		title = "Miniflux Digest"
	}
	var b strings.Builder
	b.WriteString(xhtmlHead(title, lang))
	b.WriteString(`<body class="overview">` + "\n")
	b.WriteString(`<header class="masthead">` + "\n")
	b.WriteString(`<p class="brand">Miniflux Bridge</p>` + "\n")
	fmt.Fprintf(&b, `<h1>%s</h1>`+"\n", esc(title))
	if book.Subtitle != "" {
		fmt.Fprintf(&b, `<p class="dek">%s</p>`+"\n", esc(book.Subtitle))
	} else {
		total := book.TotalMinutes
		fmt.Fprintf(&b, `<p class="dek">%s · %d %s · %s read</p>`+"\n",
			esc(book.Date.Format("Monday, January 2, 2006")), countChapters(p), plural(countChapters(p), "article", "articles"), minutes(total))
	}
	if book.Note != "" {
		fmt.Fprintf(&b, `<p class="note">%s</p>`+"\n", esc(book.Note))
	}
	b.WriteString("</header>\n")

	for s := range book.Sections {
		section := &book.Sections[s]
		sectionTitle := section.Title
		if sectionTitle == "" {
			sectionTitle = "Articles"
		}
		b.WriteString(`<section class="source">` + "\n")
		fmt.Fprintf(&b, `<h2>%s</h2>`+"\n", esc(sectionTitle))
		b.WriteString(`<ul class="source-list">` + "\n")
		for i := range section.Items {
			item := &section.Items[i]
			itemChapters := chaptersForItem(p, item)
			if len(itemChapters) == 0 {
				continue
			}
			if item.Expanded && len(itemChapters) > 1 {
				parent := itemChapters[0]
				fmt.Fprintf(&b, `<li class="roundup"><a href="%s">%s</a> <span class="mins">%d %s · %s</span>`+"\n",
					esc(parent.file), esc(item.Title), len(itemChapters)-1, plural(len(itemChapters)-1, "story", "stories"), minutes(itemMinutes(item)))
				b.WriteString(`<ul class="nested">` + "\n")
				for _, ch := range itemChapters[1:] {
					fmt.Fprintf(&b, `<li><a href="%s">%s</a> <span class="mins">%s</span></li>`+"\n", esc(ch.file), esc(ch.title), minutes(ch.minutes))
				}
				b.WriteString("</ul>\n</li>\n")
			} else {
				for _, ch := range itemChapters {
					fmt.Fprintf(&b, `<li><a href="%s">%s</a> <span class="mins">%s</span></li>`+"\n", esc(ch.file), esc(ch.title), minutes(ch.minutes))
				}
			}
		}
		b.WriteString("</ul>\n</section>\n")
	}
	fmt.Fprintf(&b, `<footer class="overview-footer"><p>Built %s by miniflux-epub-bridge</p></footer>`+"\n", esc(book.GeneratedAt.Local().Format("2006-01-02 15:04")))
	b.WriteString("</body>\n</html>\n")
	return b.String()
}

func chaptersForItem(p *plan, item *model.Item) []*chapter {
	var out []*chapter
	for i := range p.chapters {
		ch := &p.chapters[i]
		if ch.item == item {
			out = append(out, ch)
		}
	}
	return out
}

func countChapters(p *plan) int {
	n := 0
	for i := range p.chapters {
		if !p.chapters[i].intro {
			n++
		}
	}
	return n
}

func itemMinutes(item *model.Item) int {
	total := 0
	for _, piece := range item.Pieces {
		total += piece.ReadingMinutes
	}
	if total < 1 {
		return 1
	}
	return total
}

func navXHTML(book *model.Book, p *plan) string {
	lang := book.Language
	if lang == "" {
		lang = "en"
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	fmt.Fprintf(&b, `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" xml:lang="%s" lang="%s">`+"\n", esc(lang), esc(lang))
	b.WriteString(`<head><title>Contents</title><meta charset="utf-8"/><link rel="stylesheet" type="text/css" href="style.css"/></head>` + "\n")
	b.WriteString(`<body>` + "\n")
	b.WriteString(`<nav epub:type="toc" id="toc"><h1>Contents</h1>` + "\n")
	writeNavList(&b, p.nav)
	b.WriteString("</nav>\n</body>\n</html>\n")
	return b.String()
}

func writeNavList(b *strings.Builder, entries []navEntry) {
	b.WriteString("<ol>\n")
	for _, e := range entries {
		fmt.Fprintf(b, `<li><a href="%s">%s</a>`, esc(e.file), esc(e.title))
		if e.minutes > 0 && len(e.children) == 0 {
			fmt.Fprintf(b, ` <span class="nav-mins">%s</span>`, minutes(e.minutes))
		}
		if len(e.children) > 0 {
			b.WriteString("\n")
			writeNavList(b, e.children)
		}
		b.WriteString("</li>\n")
	}
	b.WriteString("</ol>\n")
}

func ncxXML(book *model.Book, p *plan, bookID string) string {
	title := book.Title
	if title == "" {
		title = "Miniflux Digest"
	}
	var b strings.Builder
	order := 0
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1" xml:lang="en">` + "\n")
	b.WriteString("<head>\n")
	fmt.Fprintf(&b, `<meta name="dtb:uid" content="%s"/>`+"\n", esc(bookID))
	b.WriteString(`<meta name="dtb:depth" content="3"/>` + "\n")
	b.WriteString(`<meta name="dtb:totalPageCount" content="0"/>` + "\n")
	b.WriteString(`<meta name="dtb:maxPageNumber" content="0"/>` + "\n")
	b.WriteString("</head>\n<docTitle><text>" + esc(title) + "</text></docTitle>\n<navMap>\n")
	for _, section := range p.nav {
		order++
		fmt.Fprintf(&b, `<navPoint id="np%d" playOrder="%d"><navLabel><text>%s</text></navLabel><content src="%s"/>`+"\n",
			order, order, esc(section.title), esc(section.file))
		for _, child := range section.children {
			order++
			fmt.Fprintf(&b, `<navPoint id="np%d" playOrder="%d"><navLabel><text>%s</text></navLabel><content src="%s"/>`+"\n",
				order, order, esc(withMinutes(child.title, child.minutes)), esc(child.file))
			for _, leaf := range child.children {
				order++
				fmt.Fprintf(&b, `<navPoint id="np%d" playOrder="%d"><navLabel><text>%s</text></navLabel><content src="%s"/></navPoint>`+"\n",
					order, order, esc(withMinutes(leaf.title, leaf.minutes)), esc(leaf.file))
			}
			b.WriteString("</navPoint>\n")
		}
		b.WriteString("</navPoint>\n")
	}
	b.WriteString("</navMap>\n</ncx>\n")
	return b.String()
}

func opfXML(book *model.Book, p *plan, bookID string, modified time.Time) string {
	title := book.MetadataTitle
	if title == "" {
		title = book.Title
	}
	if title == "" {
		title = "Miniflux Digest"
	}
	lang := book.Language
	if lang == "" {
		lang = "en"
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	fmt.Fprintf(&b, `<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="pub-id" xml:lang="%s">`+"\n", esc(lang))
	b.WriteString(`<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">` + "\n")
	fmt.Fprintf(&b, `<dc:identifier id="pub-id">urn:uuid:%s</dc:identifier>`+"\n", bookID)
	fmt.Fprintf(&b, `<dc:title>%s</dc:title>`+"\n", esc(title))
	if book.Creator != "" {
		fmt.Fprintf(&b, `<dc:creator>%s</dc:creator>`+"\n", esc(book.Creator))
	}
	fmt.Fprintf(&b, `<dc:language>%s</dc:language>`+"\n", esc(lang))
	fmt.Fprintf(&b, `<dc:date>%s</dc:date>`+"\n", book.Date.Format("2006-01-02"))
	fmt.Fprintf(&b, `<meta property="dcterms:modified">%s</meta>`+"\n", modified.UTC().Format("2006-01-02T15:04:05Z"))
	b.WriteString(`</metadata>` + "\n")
	b.WriteString(`<manifest>` + "\n")
	b.WriteString(`<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>` + "\n")
	b.WriteString(`<item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>` + "\n")
	b.WriteString(`<item id="css" href="style.css" media-type="text/css"/>` + "\n")
	b.WriteString(`<item id="overview" href="00_overview.xhtml" media-type="application/xhtml+xml"/>` + "\n")
	for i := range p.chapters {
		fmt.Fprintf(&b, `<item id="%s" href="%s" media-type="application/xhtml+xml"/>`+"\n", p.chapters[i].id, p.chapters[i].file)
	}
	imgNames := make([]string, 0, len(p.images))
	for name := range p.images {
		imgNames = append(imgNames, name)
	}
	sortStrings(imgNames)
	for i, name := range imgNames {
		img := p.images[name]
		mt := img.MediaType
		if mt == "" {
			mt = "image/jpeg"
		}
		fmt.Fprintf(&b, `<item id="img%d" href="%s" media-type="%s"/>`+"\n", i+1, esc(name), esc(mt))
	}
	b.WriteString("</manifest>\n<spine toc=\"ncx\">\n")
	b.WriteString(`<itemref idref="overview"/>` + "\n")
	for i := range p.chapters {
		fmt.Fprintf(&b, `<itemref idref="%s"/>`+"\n", p.chapters[i].id)
	}
	b.WriteString("</spine>\n")
	b.WriteString("</package>\n")
	return b.String()
}

func xhtmlHead(title, lang string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString("<!DOCTYPE html>\n")
	fmt.Fprintf(&b, `<html xmlns="http://www.w3.org/1999/xhtml" xml:lang="%s" lang="%s">`+"\n", esc(lang), esc(lang))
	fmt.Fprintf(&b, `<head><title>%s</title><meta charset="utf-8"/><link rel="stylesheet" type="text/css" href="style.css"/></head>`+"\n", esc(title))
	return b.String()
}

func qrImage(content string) (string, []byte, error) {
	png, err := qrcode.Encode(content, qrcode.Medium, 160)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256([]byte(content))
	return "images/qr-" + hex.EncodeToString(sum[:8]) + ".png", png, nil
}

func writeMimetype(zw *zip.Writer) error {
	const mime = "application/epub+zip"
	hdr := &zip.FileHeader{
		Name:               "mimetype",
		Method:             zip.Store,
		CRC32:              crc32.ChecksumIEEE([]byte(mime)),
		CompressedSize64:   uint64(len(mime)),
		UncompressedSize64: uint64(len(mime)),
	}
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(mime))
	return err
}

func addFile(zw *zip.Writer, name, content string, modified time.Time) error {
	hdr := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(content))
	return err
}

func addBinaryFile(zw *zip.Writer, name string, content []byte, modified time.Time) error {
	hdr := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = w.Write(content)
	return err
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func esc(s string) string { return html.EscapeString(xmlClean(s)) }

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

func minutes(n int) string {
	if n < 1 {
		n = 1
	}
	return fmt.Sprintf("%d min", n)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func withMinutes(title string, n int) string {
	if n < 1 {
		return title
	}
	return title + " (" + fmt.Sprintf("%dm", n) + ")"
}

func sortStrings(s []string) { sort.Strings(s) }
