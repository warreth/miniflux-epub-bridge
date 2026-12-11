package extract

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	_ "time/tzdata"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func hasMarker(data []byte, marker uint16) bool {
	for i := 0; i+1 < len(data); i++ {
		if data[i] == 0xFF && data[i+1] == byte(marker&0xFF) {
			return true
		}
	}
	return false
}

func TestConvertImageAllFormats(t *testing.T) {
	cases := []struct {
		name      string
		width     int
		height    int
		checkGray bool
	}{
		{"sample.jpg", 460, 287, false},
		{"sample.webp", 460, 287, false},
		{"progressive.jpg", 460, 287, false},
		{"alpha.png", 120, 80, true},
		{"animated.gif", 64, 48, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := readTestdata(t, tc.name)
			out, w, h, err := ConvertImage(raw)
			if err != nil {
				t.Fatalf("convert: %v", err)
			}
			if w != tc.width || h != tc.height {
				t.Errorf("dims = %dx%d, want %dx%d", w, h, tc.width, tc.height)
			}
			if !bytes.HasPrefix(out, []byte{0xFF, 0xD8}) {
				t.Fatal("not a JPEG")
			}
			if !hasMarker(out, 0xFFC0) {
				t.Error("missing baseline SOF0 marker")
			}
			if hasMarker(out, 0xFFC2) {
				t.Error("output is progressive JPEG")
			}
			img, err := jpeg.Decode(bytes.NewReader(out))
			if err != nil {
				t.Fatalf("decode output: %v", err)
			}
			gray, ok := img.(*image.Gray)
			if !ok {
				t.Fatalf("output is %T, want *image.Gray", img)
			}
			if tc.checkGray {
				if v := gray.GrayAt(0, 0).Y; v < 235 {
					t.Errorf("transparent corner = %d, want paper white", v)
				}
				if v := gray.GrayAt(60, 40).Y; v > 160 {
					t.Errorf("red block = %d, want darker gray", v)
				}
			}
		})
	}
}

func TestConvertImageRejectsTinyPixel(t *testing.T) {
	if _, _, _, err := ConvertImage(readTestdata(t, "tiny.png")); err == nil {
		t.Fatal("expected tiny image error")
	}
	if _, _, _, err := ConvertImage([]byte("not an image")); err == nil {
		t.Fatal("expected unknown format error")
	}
}

func TestSanitize(t *testing.T) {
	fragment := `<div style="color:red" onclick="evil()"><h1>The Title</h1>
<p>Hello <strong>world</strong><script>alert(1)</script><iframe src="https://evil"></iframe></p>
<img src="https://evil/track.png" onerror="x()">
<img src="images/ok.jpg" alt="ok" width="460" height="200" style="height:1px">
<a href="/relative">relative link</a><a href="#anchor">anchor</a>
<pre><code>line one
line two</code></pre>
<table style="width:1px"><tr><td colspan="2">cell</td></tr></table>
<form><input value="x"></form><style>p{color:red}</style>
<h2>Notes</h2><p>Keep this real section.</p>
<h2>Next article</h2><p>This site module must go.</p>
<ul><li>one</li></ul></div>`
	clean, text, err := Sanitize(fragment, "https://example.com/posts/1", "The Title")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"<script", "<iframe", "<form", "<style", "onclick", "onerror", "style=", "https://evil/track.png"} {
		if strings.Contains(strings.ToLower(clean), bad) {
			t.Errorf("sanitized HTML still has %q:\n%s", bad, clean)
		}
	}
	for _, want := range []struct{ s string }{
		{`<strong>world</strong>`},
		{`<pre><code>`},
		{`<table`},
		{`colspan="2"`},
		{`href="https://example.com/relative"`},
		{`src="images/ok.jpg"`},
		{`width="460"`},
	} {
		if !strings.Contains(clean, want.s) {
			t.Errorf("sanitized HTML missing %q:\n%s", want.s, clean)
		}
	}
	if strings.Count(clean, "<h1>") != 0 {
		t.Error("duplicate title heading not removed")
	}
	if strings.Contains(clean, "site module must go") || !strings.Contains(clean, "Keep this real section") {
		t.Errorf("module cleanup wrong: %s", clean)
	}
	if !strings.Contains(text, "Hello world") || !strings.Contains(text, "line one") {
		t.Errorf("text = %q", text)
	}
}

func TestExtractLinks(t *testing.T) {
	hn := `<p>The 10 highest-rated articles on <a href="https://news.ycombinator.com/">Hacker News</a>:</p>
<ul>
<li><a href="https://example.com/a-story?utm_source=hn">A story about distributed systems</a><br>
<a href="https://news.ycombinator.com/item?id=1">(comments)</a></li>
<li><a href="https://example.com/code-story">A story with code and tables</a><br>
<a href="https://news.ycombinator.com/item?id=2">(comments)</a></li>
<li><a href="https://example.com/a-story">A story about distributed systems</a></li>
<li><a href="https://example.com/paper.pdf">A PDF paper</a></li>
<li><a href="https://github.com/tool/repo">Some repo</a></li>
<li><a href="mailto:hi@example.com">Email</a></li>
<li><a href="https://www.daemonology.net/hn-daily/">Previous daily</a></li>
<li><a href="/relative-story">A relative story that should resolve</a></li>
</ul>`
	links := ExtractLinks(hn, "https://www.daemonology.net/hn-daily/2026-12-10.html")
	if len(links) != 2 {
		t.Fatalf("links = %+v", links)
	}
	if links[0].URL != "https://example.com/a-story" || links[1].URL != "https://example.com/code-story" {
		t.Errorf("links = %+v", links)
	}
	if links[0].Title != "A story about distributed systems" {
		t.Errorf("title = %q", links[0].Title)
	}

	bubbles := `<h3>Fresh Bubbles</h3><ul>
<li><a href="https://shkspr.mobi/blog/post">Your family should have a shared two-factor authentication code</a> <em>(Terence Eden)</em> · <a href="https://bubbles.town/entry/44830139">on Bubbles</a></li>
<li><a href="https://example.com/duplicate">A duplicate story title</a> · <a href="https://bubbles.town/entry/2">on Bubbles</a></li>
</ul>`
	blinks := ExtractLinks(bubbles, "https://bubbles.town/weekly/2026-12-06")
	if len(blinks) != 2 {
		t.Fatalf("bubbles links = %+v", blinks)
	}
	if strings.Contains(blinks[0].URL, "bubbles.town") {
		t.Errorf("discussion link survived: %+v", blinks[0])
	}

	// Link cap.
	var many strings.Builder
	for i := 0; i < 20; i++ {
		many.WriteString(`<a href="https://example.com/story-`)
		many.WriteByte(byte('a' + i))
		many.WriteString(`">Story number `)
		many.WriteString(string(rune('a' + i)))
		many.WriteString(` with a long enough title</a>`)
	}
	if got := ExtractLinks(many.String(), "https://aggregator.example/roundup"); len(got) != MaxExpandedLinks {
		t.Fatalf("cap = %d, want %d", len(got), MaxExpandedLinks)
	}
}

func TestArticleAndImagesPipeline(t *testing.T) {
	var hits int64
	webp := readTestdata(t, "sample.webp")
	jpg := readTestdata(t, "sample.jpg")
	tiny := readTestdata(t, "tiny.png")
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<html><head><title>The Great Article</title></head><body><article>
<h1>The Great Article</h1>
<script>alert('bad')</script><style>body{color:red}</style>
<p>This is a long first paragraph with enough words for readability to pick the article up. It talks about e-ink displays, feeds and reading.</p>
<p>Second paragraph adds more detail so the extraction threshold is met and the text content is useful for reading time.</p>
<figure><img src="/big.webp" alt="A big image"><figcaption>A caption.</figcaption></figure>
<img src="/tiny.png" alt="Tiny">
<img src="/missing.jpg" alt="Missing">
<img data-src="/lazy.jpg" alt="Lazy">
<p>Third paragraph closes the story with a <a href="/relative">relative link</a>.</p>
</article></body></html>`)
	})
	mux.HandleFunc("/big.webp", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.Header().Set("Content-Type", "image/webp")
		w.Write(webp)
	})
	mux.HandleFunc("/lazy.jpg", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpg)
	})
	mux.HandleFunc("/tiny.png", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.Header().Set("Content-Type", "image/png")
		w.Write(tiny)
	})
	mux.HandleFunc("/missing.jpg", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	cache, err := NewCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := NewTestFetcher(cache)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	article, err := f.Article(ctx, ts.URL+"/page")
	if err != nil {
		t.Fatalf("article: %v", err)
	}
	if article.Title != "The Great Article" || !strings.Contains(article.Text, "e-ink displays") {
		t.Fatalf("article = %+v", article)
	}
	withImages, images, err := f.InlineImages(ctx, article.HTML, article.FinalURL, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 {
		t.Fatalf("images = %+v", images)
	}
	for _, img := range images {
		if !bytes.HasPrefix(img.Data, []byte{0xFF, 0xD8}) || !hasMarker(img.Data, 0xFFC0) || hasMarker(img.Data, 0xFFC2) {
			t.Errorf("image %s is not baseline JPEG", img.Name)
		}
		if img.Width > 460 {
			t.Errorf("image width = %d", img.Width)
		}
		if !strings.HasPrefix(img.Name, "images/") {
			t.Errorf("image name = %q", img.Name)
		}
	}
	if strings.Contains(withImages, "/big.webp") || strings.Contains(withImages, "/missing.jpg") || strings.Contains(withImages, "/tiny.png") {
		t.Errorf("image URLs were not rewritten: %s", withImages)
	}
	clean, text, err := Sanitize(withImages, article.FinalURL, article.Title)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(clean, `<img src="images/`) || !strings.Contains(clean, "<figcaption>") {
		t.Errorf("sanitized images missing: %s", clean)
	}
	if !strings.Contains(text, "This is a long first paragraph") {
		t.Errorf("text missing: %s", text)
	}

	// Second pass must come from the article and image caches.
	before := atomic.LoadInt64(&hits)
	article2, err := f.Article(ctx, ts.URL+"/page")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.InlineImages(ctx, article2.HTML, article2.FinalURL, true); err != nil {
		t.Fatal(err)
	}
	after := atomic.LoadInt64(&hits)
	if after != before {
		t.Errorf("cache miss: %d new requests", after-before)
	}

	// Images can be disabled without fetching anything.
	if article2 == nil {
		t.Fatal("no article")
	}
	none, imgs, err := f.InlineImages(ctx, article2.HTML, article2.FinalURL, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != 0 || strings.Contains(none, "<img") {
		t.Errorf("images disabled but output = %s", none)
	}
}

func TestFetchErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/forbidden":
			http.Error(w, "no", http.StatusForbidden)
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write([]byte("%PDF-1.4"))
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html><body><p>hi</p></body></html>")
		}
	}))
	defer ts.Close()
	cache, _ := NewCache(t.TempDir())
	f := NewTestFetcher(cache)
	ctx := context.Background()
	if _, err := f.Article(ctx, ts.URL+"/forbidden"); err == nil || !strings.Contains(ReasonOf(err), "blocked") {
		t.Fatalf("forbidden reason = %q (%v)", ReasonOf(err), err)
	}
	if _, err := f.Article(ctx, ts.URL+"/pdf"); err == nil || !strings.Contains(ReasonOf(err), "not an HTML page") {
		t.Fatalf("pdf reason = %q (%v)", ReasonOf(err), err)
	}
	if _, err := f.Article(ctx, ts.URL+"/empty"); err == nil || !strings.Contains(ReasonOf(err), "No readable") {
		t.Fatalf("empty reason = %q (%v)", ReasonOf(err), err)
	}
}

func TestReadingTimeAndSummary(t *testing.T) {
	if got := ReadingMinutes(strings.Repeat("word ", 440)); got != 2 {
		t.Errorf("reading minutes = %d", got)
	}
	if got := ReadingMinutes(""); got != 1 {
		t.Errorf("empty minutes = %d", got)
	}
	summary := Summary(strings.Repeat("word ", 200), 120)
	if len([]rune(summary)) > 121 || !strings.HasSuffix(summary, "…") {
		t.Errorf("summary = %q", summary)
	}
	if got := TruncateTitle("A very long title that needs cutting at a word boundary", 30); !strings.HasSuffix(got, "…") {
		t.Errorf("truncate = %q", got)
	}
}

func TestCacheTTLAndAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	c, err := NewCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PutBytes("images", "key", ".bin", []byte("data")); err != nil {
		t.Fatal(err)
	}
	if raw, ok := c.GetBytes("images", "key", ".bin", time.Hour); !ok || string(raw) != "data" {
		t.Fatal("cache read failed")
	}
	// Rewrite and check no temporary files remain.
	if err := c.PutBytes("images", "key", ".bin", []byte("next")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "images"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".cache-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

func TestSanitizeTopLevelHeadingDoesNotPanic(t *testing.T) {
	// Readability output often starts with a top-level <h1>. Fragment
	// roots have no parent, so removing one via Parent panics.
	clean, text, err := Sanitize(`<h1>The Title</h1><p>Body text here.</p><h1>The Title</h1><p>More.</p>`, "https://example.com/a", "The Title")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(clean, "<h1>") {
		t.Errorf("duplicate headings remain: %s", clean)
	}
	if !strings.Contains(text, "Body text here") {
		t.Errorf("body lost: %s", clean)
	}
}

func TestSanitizeStripsSecondModuleBlock(t *testing.T) {
	clean, _, err := Sanitize(`<p>Intro.</p><h2>Next article</h2><p>promo one</p><h2>Notes</h2><p>keep me</p><h2>Related</h2><p>promo two</p>`, "https://example.com/a", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(clean, "promo one") || strings.Contains(clean, "promo two") {
		t.Errorf("module blocks remain: %s", clean)
	}
	if !strings.Contains(clean, "keep me") || !strings.Contains(clean, "<h2>Notes</h2>") {
		t.Errorf("real section lost: %s", clean)
	}
}

func TestInlineImagesTopLevelFailedImage(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/missing.jpg", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	cache, err := NewCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := NewTestFetcher(cache)
	out, images, err := f.InlineImages(context.Background(), `<img src="/missing.jpg" alt="gone">`, ts.URL+"/", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 0 {
		t.Errorf("failed image kept: %+v", images)
	}
	if strings.Contains(out, "<img") {
		t.Errorf("failed top-level image remains: %s", out)
	}
}
