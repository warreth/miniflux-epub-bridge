package digest

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/extract"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
	"github.com/warreth/miniflux-epub-bridge/internal/state"
	"github.com/warreth/miniflux-epub-bridge/internal/testutil"
)

var testNow = time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)

type testRig struct {
	builder   *Builder
	fake      *testutil.Fake
	cfg       config.Config
	server    *httptest.Server
	dir       string
	imageHits *int64
}

func newTestRig(t *testing.T) *testRig {
	t.Helper()
	webp, err := os.ReadFile("../extract/testdata/sample.webp")
	if err != nil {
		t.Fatal(err)
	}
	jpg, err := os.ReadFile("../extract/testdata/sample.jpg")
	if err != nil {
		t.Fatal(err)
	}
	var imageHits int64
	mux := http.NewServeMux()
	article := func(title, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title></head><body><article>
<h1>%s</h1>
<p>This opening paragraph has enough words for readability to select the story. It covers feeds, e-ink readers and the bridge.</p>
%s
<p>Another paragraph adds detail and closes the story with a useful summary that fills out the reading time estimate.</p>
</article></body></html>`, title, title, body)
		}
	}
	mux.HandleFunc("/story1", article("Distributed systems at scale", `<figure><img src="/photo.webp" alt="A chart"><figcaption>Chart caption.</figcaption></figure>
<h2>Code</h2><pre><code>func main() {
	fmt.Println("this is a very long code line that must wrap inside the pre block on a 480px screen")
}</code></pre>
<blockquote><p>A pull quote that should get a left border.</p></blockquote>`))
	mux.HandleFunc("/story2", article("A story with photos", `<p><img src="/photo.jpg" alt="A photo"></p><p>Plain body text.</p>`))
	mux.HandleFunc("/story3", article("Your family should share a two-factor code", `<p>This Bubbles story is short but readable enough to keep. It has several sentences to pass the extraction test.</p>`))
	mux.HandleFunc("/paywall", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "blocked", http.StatusForbidden)
	})
	mux.HandleFunc("/photo.webp", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&imageHits, 1)
		w.Header().Set("Content-Type", "image/webp")
		w.Write(webp)
	})
	mux.HandleFunc("/photo.jpg", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&imageHits, 1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpg)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	fake := testutil.NewFake()
	fake.CategoryList = []miniflux.Category{{ID: 1, Title: "Tech"}, {ID: 2, Title: "Science"}}
	fake.FeedList = []miniflux.Feed{
		{ID: 11, Title: "Hacker News Daily", SiteURL: ts.URL, CategoryID: 1, CategoryTitle: "Tech"},
		{ID: 12, Title: "Bubbles Weekly", SiteURL: ts.URL, CategoryID: 1, CategoryTitle: "Tech"},
		{ID: 13, Title: "Quanta Magazine", SiteURL: ts.URL, CategoryID: 2, CategoryTitle: "Science"},
	}
	fake.EntryList = []miniflux.Entry{
		{
			ID: 101, Title: "Daily Hacker News for 2026-12-10", URL: "https://www.daemonology.net/hn-daily/2026-12-10.html",
			Content: fmt.Sprintf(`<p>Top stories:</p><ul>
<li><a href="%s/story1">A long story about distributed systems</a> <a href="https://news.ycombinator.com/item?id=1">(comments)</a></li>
<li><a href="%s/story2">A story with photos</a> <a href="https://news.ycombinator.com/item?id=2">(comments)</a></li>
<li><a href="%s/paywall">A story behind a paywall</a></li>
<li><a href="%s/story1">A long story about distributed systems</a></li>
</ul>`, ts.URL, ts.URL, ts.URL, ts.URL),
			PublishedAt: testNow.Add(-2 * time.Hour), FeedID: 11, FeedTitle: "Hacker News Daily", CategoryID: 1, CategoryTitle: "Tech", ReadingTime: 4,
		},
		{
			ID: 102, Title: "Bubbles Weekly, Sunday December 6, 2026", URL: "https://bubbles.town/weekly/2026-12-06",
			Content:     fmt.Sprintf(`<h3>Top Bubble</h3><ul><li><a href="%s/story3">Your family should share a two-factor code</a> <em>(Terence Eden)</em> · <a href="https://bubbles.town/entry/1">on Bubbles</a></li></ul>`, ts.URL),
			PublishedAt: testNow.Add(-25 * time.Hour), FeedID: 12, FeedTitle: "Bubbles Weekly", CategoryID: 1, CategoryTitle: "Tech", ReadingTime: 6,
		},
		{
			ID: 103, Title: "How snow insects survive freezing", URL: ts.URL + "/quanta",
			Content:     `<p>A short teaser with only a few words.</p>`,
			PublishedAt: testNow.Add(-3 * time.Hour), FeedID: 13, FeedTitle: "Quanta Magazine", CategoryID: 2, CategoryTitle: "Science", ReadingTime: 8, Author: "Quanta Magazine",
		},
	}
	var refreshHits int64
	fake.Refresh = func(ctx context.Context, id int64) (miniflux.Entry, error) {
		atomic.AddInt64(&refreshHits, 1)
		e, err := fake.Entry(ctx, id)
		if err != nil {
			return miniflux.Entry{}, err
		}
		e.Content = fmt.Sprintf(`<p>Full Quanta text begins here. Snow insects survive freezing temperatures with a mix of chemistry and physics that scientists are still untangling.</p>
<p><img src="%s/photo.webp" alt="Snow insect"></p>
<h2>How the trick works</h2><p>Proteins and sugars keep ice crystals small. This paragraph exists to make the article long enough for a chapter.</p>`, ts.URL)
		return e, nil
	}

	cfg := config.Defaults()
	cfg.Miniflux.URL = "http://miniflux.test"
	cfg.Miniflux.APIKey = "test-key"
	cfg.Access.LoginDisabled = true
	cfg.Bridge.Token = "token"
	cfg.Digest.MaxAge = "168h"
	cfg.Digest.IncludeImages = true
	cfg.Digest.IncludeQR = true
	cfg.Feeds = map[int64]config.Feed{
		11: {Include: true, Expand: true},
		12: {Include: true, Expand: true},
		13: {Include: true, FullContent: true},
	}
	dir := t.TempDir()
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cache, err := extract.NewCache(dir + "/cache")
	if err != nil {
		t.Fatal(err)
	}
	b := New(cache, extract.NewFetcher(cache), st)
	b.Now = func() time.Time { return testNow }
	return &testRig{builder: b, fake: fake, cfg: *cfg, server: ts, dir: dir, imageHits: &imageHits}
}

func readZipFile(t *testing.T, zr *zip.Reader, name string) []byte {
	t.Helper()
	for _, f := range zr.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			raw, err := io.ReadAll(rc)
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
	}
	t.Fatalf("missing %s", name)
	return nil
}

func hasSOF(data []byte, marker byte) bool {
	for i := 0; i+1 < len(data); i++ {
		if data[i] == 0xFF && data[i+1] == marker {
			return true
		}
	}
	return false
}

func TestBuildTodayWithExpansionAndFullContent(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	res, err := rig.builder.GetEPUB(ctx, rig.fake, rig.cfg, "today", true, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if res.FromCache {
		t.Error("fresh build reported as cache")
	}
	zr, err := zip.NewReader(bytes.NewReader(res.Data), int64(len(res.Data)))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*zip.File{}
	for _, f := range zr.File {
		names[f.Name] = f
	}
	if names["mimetype"] == nil || names["OEBPS/00_overview.xhtml"] == nil || names["OEBPS/nav.xhtml"] == nil || names["OEBPS/toc.ncx"] == nil {
		t.Fatalf("missing required EPUB files: %v", names)
	}
	chapterCount := 0
	for name := range names {
		if strings.HasPrefix(name, "OEBPS/ch") && strings.HasSuffix(name, ".xhtml") {
			chapterCount++
		}
	}
	// HN intro + 3 pieces, Bubbles intro + 1 piece, Quanta 1 piece.
	if chapterCount != 7 {
		t.Errorf("chapters = %d, want 7", chapterCount)
	}
	nav := string(readZipFile(t, zr, "OEBPS/nav.xhtml"))
	if !strings.Contains(nav, "Hacker News Daily") || strings.Count(nav, "<ol>") < 5 {
		t.Errorf("nav missing nested roundup: %s", nav)
	}
	ncx := string(readZipFile(t, zr, "OEBPS/toc.ncx"))
	if !strings.Contains(ncx, "A story behind a paywall (1m)") {
		t.Errorf("ncx missing failed link chapter: %s", ncx)
	}
	allHTML := ""
	for name := range names {
		if strings.HasPrefix(name, "OEBPS/ch") && strings.HasSuffix(name, ".xhtml") {
			allHTML += string(readZipFile(t, zr, name))
		}
	}
	if !strings.Contains(allHTML, "The site blocked the bridge") {
		t.Error("paywall placeholder reason missing")
	}
	if strings.Contains(allHTML, "news.ycombinator.com/item") {
		t.Error("HN discussion link leaked into a chapter")
	}
	if !strings.Contains(allHTML, "func main()") || !strings.Contains(allHTML, "fmt.Println") {
		t.Error("code block missing")
	}
	if !strings.Contains(allHTML, "Full Quanta text begins here") {
		t.Error("full content was not fetched")
	}
	if !strings.Contains(allHTML, "This Bubbles story is short") {
		t.Error("Bubbles story missing")
	}
	opf := string(readZipFile(t, zr, "OEBPS/content.opf"))
	if !strings.Contains(opf, `<dc:title>Today&#39;s Digest · Dec 11</dc:title>`) {
		t.Errorf("EPUB title does not match the catalog row: %s", opf)
	}
	if !strings.Contains(opf, `<dc:creator>Miniflux</dc:creator>`) {
		t.Errorf("EPUB creator missing from digest metadata: %s", opf)
	}
	css := string(readZipFile(t, zr, "OEBPS/style.css"))
	for _, want := range []string{"white-space: pre-wrap", "border-left: 3px solid", "max-width: 100%", "hyphens: auto"} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet missing %q", want)
		}
	}
	// Images are baseline grayscale JPEG; no WebP or GIF files remain.
	imageCount := 0
	for name := range names {
		if !strings.HasPrefix(name, "OEBPS/images/") {
			continue
		}
		imageCount++
		raw := readZipFile(t, zr, name)
		switch {
		case strings.HasSuffix(name, ".jpg"):
			if !bytes.HasPrefix(raw, []byte{0xFF, 0xD8}) {
				t.Errorf("%s is not JPEG", name)
			}
			if !hasSOF(raw, 0xC0) || hasSOF(raw, 0xC2) {
				t.Errorf("%s is not baseline JPEG", name)
			}
			img, err := jpeg.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Errorf("%s does not decode: %v", name, err)
			} else if _, ok := img.(*image.Gray); !ok {
				t.Errorf("%s is not grayscale (%T)", name, img)
			}
		case strings.HasSuffix(name, ".png"):
			// QR codes are PNG on purpose.
			if !bytes.HasPrefix(raw, []byte{0x89, 0x50, 0x4E, 0x47}) {
				t.Errorf("%s is not PNG", name)
			}
		default:
			t.Errorf("unexpected image type %s", name)
		}
	}
	if imageCount < 5 {
		t.Errorf("images = %d, want article images plus QR codes", imageCount)
	}
	if !strings.Contains(allHTML, `src="images/`) {
		t.Error("chapter HTML does not reference local images")
	}

	rec, ok := rig.builder.State.Digest("today")
	if !ok || len(rec.EntryIDs) != 3 {
		t.Fatalf("state record = %+v", rec)
	}

	// Serving again must hit the EPUB cache.
	before := atomic.LoadInt64(rig.imageHits)
	res2, err := rig.builder.GetEPUB(ctx, rig.fake, rig.cfg, "today", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.FromCache {
		t.Error("second serve was not cached")
	}
	if atomic.LoadInt64(rig.imageHits) != before {
		t.Error("cached EPUB still fetched images")
	}
	if len(res2.EntryIDs) != 3 {
		t.Errorf("cached entry ids = %v", res2.EntryIDs)
	}

	// A new article that arrives after the morning build must not change the
	// catalog's sidecar ids away from the cached EPUB contents.
	rig.fake.EntryList = append(rig.fake.EntryList, miniflux.Entry{
		ID: 105, Title: "A brand new story", URL: rig.server.URL + "/story3",
		Content: `<p>New body text.</p>`, PublishedAt: testNow.Add(-time.Minute),
		FeedID: 13, FeedTitle: "Quanta Magazine", CategoryID: 2, CategoryTitle: "Science",
	})
	catalog, err := rig.builder.Catalog(ctx, rig.fake, rig.cfg, "today", "", 1, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Items) != 1 {
		t.Fatalf("catalog = %+v", catalog.Items)
	}
	cachedIDs := strings.Split(catalog.Items[0].EntryIDs, ",")
	if len(cachedIDs) != 3 || !containsStr(cachedIDs, "101") || !containsStr(cachedIDs, "102") || !containsStr(cachedIDs, "103") {
		t.Errorf("catalog sidecar drifted from cached EPUB: %q", catalog.Items[0].EntryIDs)
	}
	if !strings.Contains(catalog.Items[0].Subtitle, "3 articles") {
		t.Errorf("catalog subtitle = %q", catalog.Items[0].Subtitle)
	}
}

func jsonNumber(s string) json.RawMessage { return json.RawMessage(strconv.Quote(s)) }

func containsStr(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestParseItemID(t *testing.T) {
	cases := []struct {
		in    string
		kind  string
		id    int64
		canon string
		ok    bool
	}{
		{"today", "digest", 0, "today", true},
		{"digest", "digest", 0, "today", true},
		{"today.epub", "digest", 0, "today", true},
		{"category-12", "digest", 12, "category-12", true},
		{"category-12.epub", "digest", 12, "category-12", true},
		{"12345", "entry", 12345, "12345", true},
		{"entry-12345.epub", "entry", 12345, "12345", true},
		{"nope", "", 0, "", false},
		{"category-x", "", 0, "", false},
	}
	for _, tc := range cases {
		kind, id, canon, ok := ParseItemID(tc.in)
		if kind != tc.kind || id != tc.id || canon != tc.canon || ok != tc.ok {
			t.Errorf("ParseItemID(%q) = %q %d %q %v", tc.in, kind, id, canon, ok)
		}
	}
}

func TestMarkReadResolutionAndModes(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	if _, err := rig.builder.GetEPUB(ctx, rig.fake, rig.cfg, "today", true, false); err != nil {
		t.Fatal(err)
	}
	rig.fake.Marked = nil
	res, err := rig.builder.MarkRead(ctx, rig.fake, rig.cfg, MarkReadRequest{
		ItemType: "digest", ItemID: "today", EndPercent: jsonNumber("100"), EventID: "evt-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Marked != 3 {
		t.Fatalf("resolved mark = %+v", res)
	}
	if got := rig.fake.LastMarked(); len(got) != 3 {
		t.Errorf("marked = %v", got)
	}
	dupe, err := rig.builder.MarkRead(ctx, rig.fake, rig.cfg, MarkReadRequest{
		ItemType: "digest", ItemID: "today", EndPercent: jsonNumber("100"), EventID: "evt-1",
	})
	if err != nil || !dupe.Duplicate {
		t.Fatalf("dupe = %+v err=%v", dupe, err)
	}

	off := rig.cfg
	off.Digest.MarkReadMode = config.MarkReadOff
	skipped, err := rig.builder.MarkRead(ctx, rig.fake, off, MarkReadRequest{
		ItemType: "entry", ItemID: "103", EndPercent: jsonNumber("100"),
	})
	if err != nil || skipped.Skipped != "mark read is off" {
		t.Fatalf("off mode = %+v err=%v", skipped, err)
	}

	onDownload := rig.cfg
	onDownload.Digest.MarkReadMode = config.MarkReadOnDownload
	skipped, err = rig.builder.MarkRead(ctx, rig.fake, onDownload, MarkReadRequest{
		ItemType: "entry", ItemID: "103", EndPercent: jsonNumber("100"),
	})
	if err != nil || skipped.Skipped != "already marked on download" {
		t.Fatalf("download mode = %+v err=%v", skipped, err)
	}

	notFinished, err := rig.builder.MarkRead(ctx, rig.fake, rig.cfg, MarkReadRequest{
		ItemType: "entry", ItemID: "103", EndPercent: jsonNumber("99.4"),
	})
	if err != nil || notFinished.Skipped != "not finished" {
		t.Fatalf("unfinished = %+v err=%v", notFinished, err)
	}
	if len(rig.fake.Marked) != 1 {
		t.Errorf("unfinished call reached Miniflux: %v", rig.fake.Marked)
	}

	// Empty type with a numeric id comes from search downloads.
	rig.fake.Marked = nil
	res, err = rig.builder.MarkRead(ctx, rig.fake, rig.cfg, MarkReadRequest{
		ItemID: "103", EndPercent: jsonNumber("100"),
	})
	if err != nil || res.Marked != 1 {
		t.Fatalf("numeric = %+v err=%v", res, err)
	}
	if ids := rig.fake.LastMarked(); len(ids) != 1 || ids[0] != 103 {
		t.Errorf("numeric marked = %v", ids)
	}
	if _, err := rig.builder.MarkRead(ctx, rig.fake, rig.cfg, MarkReadRequest{
		ItemID: "999999", EndPercent: jsonNumber("100"),
	}); err == nil {
		t.Error("unknown numeric entry did not error")
	}
	// Finished or generic percent fields must not bypass the end_percent gate.
	notFinished, err = rig.builder.MarkRead(ctx, rig.fake, rig.cfg, MarkReadRequest{
		ItemType: "entry", ItemID: "103", EndPercent: jsonNumber("1"),
	})
	if err != nil || notFinished.Skipped != "not finished" {
		t.Fatalf("bad finished gate = %+v err=%v", notFinished, err)
	}

	// Unknown digest with no stored entry list is an error.
	if _, err := rig.builder.MarkRead(ctx, rig.fake, rig.cfg, MarkReadRequest{
		ItemType: "digest", ItemID: "category-999", EndPercent: jsonNumber("100"),
	}); err == nil {
		t.Error("unknown digest did not error")
	}
}

func TestEntryDownloadAndOnDownload(t *testing.T) {
	rig := newTestRig(t)
	rig.fake.Read = map[int64]bool{}
	res, err := rig.builder.GetEPUB(context.Background(), rig.fake, rig.cfg, "103", true, true)
	if err != nil {
		t.Fatalf("entry build: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(res.Data), int64(len(res.Data)))
	if err != nil {
		t.Fatal(err)
	}
	all := string(readZipFile(t, zr, "OEBPS/00_overview.xhtml"))
	if !strings.Contains(all, "How snow insects survive freezing") {
		t.Errorf("overview missing title: %s", all)
	}
	opf := string(readZipFile(t, zr, "OEBPS/content.opf"))
	if !strings.Contains(opf, `<dc:title>How snow insects survive freezing</dc:title>`) ||
		!strings.Contains(opf, `<dc:creator>Quanta Magazine</dc:creator>`) {
		t.Errorf("entry metadata mismatch: %s", opf)
	}
	if len(rig.fake.Marked) != 0 {
		// Default mode is on_finish; markOnDownload=true is a no-op.
		t.Errorf("on_finish marked on download: %v", rig.fake.Marked)
	}
	onDownload := rig.cfg
	onDownload.Digest.MarkReadMode = config.MarkReadOnDownload
	rig.fake.Marked = nil
	if _, err := rig.builder.GetEPUB(context.Background(), rig.fake, onDownload, "103", true, true); err != nil {
		t.Fatal(err)
	}
	if ids := rig.fake.LastMarked(); len(ids) != 1 || ids[0] != 103 {
		t.Errorf("on download marked = %v", ids)
	}
}

func TestLinkExpansionUsesBoundedWorkers(t *testing.T) {
	var active int32
	var maxActive int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		now := atomic.AddInt32(&active, 1)
		for {
			old := atomic.LoadInt32(&maxActive)
			if now <= old || atomic.CompareAndSwapInt32(&maxActive, old, now) {
				break
			}
		}
		defer atomic.AddInt32(&active, -1)
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title></head><body><article>
<h1>%s</h1><p>This article has enough words for readability to keep it. It covers feeds, readers and the bridge in a few useful sentences.</p>
<p>A second paragraph makes the extraction reliable and gives the chapter a sensible reading time for the test.</p></article></body></html>`, r.URL.Path, r.URL.Path)
	}
	ts := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(ts.Close)

	fake := testutil.NewFake()
	fake.EntryList = []miniflux.Entry{{
		ID: 1, Title: "Roundup", URL: "https://aggregator.example/roundup",
		Content: fmt.Sprintf(`<a href="%s/slow-a">First story with a useful title</a>
<a href="%s/slow-b">Second story with a useful title</a>
<a href="%s/slow-c">Third story with a useful title</a>`, ts.URL, ts.URL, ts.URL),
		FeedID: 1, FeedTitle: "Roundup", PublishedAt: testNow,
	}}
	cfg := config.Defaults()
	cfg.Miniflux.URL = "http://miniflux.test"
	cfg.Miniflux.APIKey = "key"
	cfg.Access.LoginDisabled = true
	cfg.Digest.IncludeImages = false
	cfg.Feeds = map[int64]config.Feed{1: {Include: true, Expand: true}}
	dir := t.TempDir()
	cache, err := extract.NewCache(dir + "/cache")
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b := New(cache, extract.NewFetcher(cache), st)
	b.Now = func() time.Time { return testNow }
	res, err := b.GetEPUB(context.Background(), fake, *cfg, "1", true, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(res.Data), int64(len(res.Data)))
	if err != nil {
		t.Fatal(err)
	}
	chapters := 0
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "OEBPS/ch") {
			chapters++
		}
	}
	if chapters != 4 {
		t.Fatalf("chapters = %d, want 4", chapters)
	}
	if got := atomic.LoadInt32(&maxActive); got < 2 || got > expandWorkers {
		t.Fatalf("max concurrent link fetches = %d, want 2..%d", got, expandWorkers)
	}
}
