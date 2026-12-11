package epub

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/model"
)

func sampleBook(t *testing.T) *model.Book {
	t.Helper()
	var img bytes.Buffer
	im := image.NewPaletted(image.Rect(0, 0, 20, 20), []color.Color{color.Black, color.White})
	if err := png.Encode(&img, im); err != nil {
		t.Fatal(err)
	}
	return &model.Book{
		Title:        "Today's Digest",
		Subtitle:     "Saturday, December 12, 2026 · 3 articles · 12 min read",
		Language:     "en",
		Date:         time.Date(2026, 12, 12, 7, 0, 0, 0, time.UTC),
		GeneratedAt:  time.Date(2026, 12, 12, 7, 0, 0, 0, time.UTC),
		TotalMinutes: 12,
		Sections: []model.Section{
			{
				Title: "Hacker News Daily",
				Items: []model.Item{{
					Title:    "Daily Hacker News for 2026-12-11",
					URL:      "https://www.daemonology.net/hn-daily/2026-12-11.html",
					Expanded: true,
					Pieces: []model.Piece{
						{
							Title:          "A story about code",
							Byline:         "Jane Doe",
							SiteName:       "example.com",
							URL:            "https://example.com/code",
							ReadingMinutes: 4,
							HTML: `<h2>Code</h2><p>Some <strong>bold</strong> text.</p><pre><code>func main() {
	fmt.Println("a very long line that should wrap inside the pre block and never clip off screen")
}</code></pre><blockquote><p>A quote.</p></blockquote><img src="images/pic.jpg" alt="A picture" width="460" height="200"/>`,
							Text:   "Some bold text.",
							Images: []model.Image{{Name: "images/pic.jpg", MediaType: "image/jpeg", Data: img.Bytes(), Width: 460, Height: 200, Alt: "A picture"}},
						},
						{
							Title:          "A paywalled story",
							URL:            "https://example.com/paywall",
							ReadingMinutes: 1,
							Placeholder:    "The site returned HTTP 403.",
						},
					},
				}},
			},
			{
				Title: "Quanta Magazine",
				Items: []model.Item{{
					Title:    "How snow insects survive",
					Author:   "Quanta Magazine",
					Expanded: false,
					Pieces: []model.Piece{{
						Title:          "How snow insects survive",
						Byline:         "By Someone",
						SiteName:       "quantamagazine.org",
						URL:            "https://www.quantamagazine.org/insects/",
						ReadingMinutes: 8,
						HTML:           `<p>Science.</p>`,
						Text:           "Science.",
					}},
				}},
			},
		},
	}
}

func TestBuildEPUBStructure(t *testing.T) {
	data, err := Build(sampleBook(t), Options{IncludeQR: true})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	if len(zr.File) == 0 || zr.File[0].Name != "mimetype" {
		t.Fatal("mimetype is not the first file")
	}
	mime := zr.File[0]
	if mime.Method != zip.Store {
		t.Error("mimetype is compressed")
	}
	if len(mime.Extra) != 0 {
		t.Errorf("mimetype has extra field: %x", mime.Extra)
	}
	if testFlag(mime.Flags, 0x8) {
		t.Error("mimetype uses a data descriptor")
	}
	rc, err := mime.Open()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(rc)
	rc.Close()
	if string(raw) != "application/epub+zip" {
		t.Errorf("mimetype = %q", raw)
	}

	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	required := []string{
		"META-INF/container.xml", "OEBPS/content.opf", "OEBPS/nav.xhtml",
		"OEBPS/toc.ncx", "OEBPS/style.css", "OEBPS/00_overview.xhtml", "OEBPS/ch01.xhtml",
	}
	for _, name := range required {
		if files[name] == nil {
			t.Errorf("missing %s", name)
		}
	}
	for name, f := range files {
		if strings.HasPrefix(name, "OEBPS/") && strings.HasSuffix(name, ".xhtml") {
			body := readZip(t, f)
			var anyXML any
			if err := xml.Unmarshal([]byte(body), &anyXML); err != nil {
				t.Errorf("%s is not well-formed XML: %v", name, err)
			}
			if !strings.Contains(body, `xml:lang="en"`) {
				t.Errorf("%s misses xml:lang", name)
			}
			if strings.Contains(body, "<script") || strings.Contains(strings.ToLower(body), "onerror=") {
				t.Errorf("%s has unsanitized markup", name)
			}
		}
	}
	opf := readZip(t, files["OEBPS/content.opf"])
	for _, want := range []string{`properties="nav"`, `media-type="application/x-dtbncx+xml"`, `<spine toc="ncx">`, "images/qr-", "<dc:title>Today"} {
		if !strings.Contains(opf, want) {
			t.Errorf("content.opf missing %q", want)
		}
	}
	nav := readZip(t, files["OEBPS/nav.xhtml"])
	if strings.Count(nav, "<ol>") < 3 {
		t.Errorf("nav is not nested: %s", nav)
	}
	ncx := readZip(t, files["OEBPS/toc.ncx"])
	if !strings.Contains(ncx, "A story about code (4m)") {
		t.Error("ncx missing reading time")
	}
	intro := readZip(t, files["OEBPS/ch01.xhtml"])
	if !strings.Contains(intro, `href="ch02.xhtml"`) || !strings.Contains(intro, `href="ch03.xhtml"`) {
		t.Errorf("intro does not link its children: %s", intro)
	}
	overview := readZip(t, files["OEBPS/00_overview.xhtml"])
	if !strings.Contains(overview, "Daily Hacker News") || !strings.Contains(overview, "2 stories") {
		t.Errorf("overview missing roundup summary: %s", overview)
	}
	if !strings.Contains(overview, "quanta") && !strings.Contains(overview, "How snow insects survive") {
		t.Error("overview missing article")
	}
	// All manifest XHTML and images exist.
	if !strings.Contains(opf, `href="images/qr-`) {
		t.Error("QR image missing from manifest")
	}
	if !strings.Contains(opf, `href="images/pic.jpg"`) {
		t.Error("article image missing from manifest")
	}
}

func TestBuildWithoutQR(t *testing.T) {
	data, err := Build(sampleBook(t), Options{IncludeQR: false})
	if err != nil {
		t.Fatal(err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	for _, f := range zr.File {
		if strings.Contains(f.Name, "qr-") {
			t.Errorf("QR image present when disabled: %s", f.Name)
		}
	}
}

func TestBuildRejectsEmpty(t *testing.T) {
	if _, err := Build(&model.Book{}, Options{}); err == nil {
		t.Fatal("expected error for empty book")
	}
}

func readZip(t *testing.T, f *zip.File) string {
	t.Helper()
	rc, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func testFlag(v, flag uint16) bool { return v&flag != 0 }
