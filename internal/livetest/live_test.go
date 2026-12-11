//go:build live

// Package livetest exercises the bridge against real feed content served by a
// local mock Miniflux API. Run with: go test -tags=live ./internal/livetest -v
package livetest

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/extract"
	"github.com/warreth/miniflux-epub-bridge/internal/server"
)

const (
	hnDailyURL  = "https://www.daemonology.net/hn-daily/2026-12-10.html"
	hnFeedURL   = "https://www.daemonology.net/hn-daily/index.rss"
	bubblesURL  = "https://bubbles.town/weekly/feed"
	quantaURL   = "https://www.quantamagazine.org/they-should-be-dead-how-snow-insects-survive-freezing-temps-20261204/"
	quantaFeed  = "https://www.quantamagazine.org/feed/"
	mockAPIKey  = "live-test-key"
	bridgeToken = "live-test-token"
)

type liveData struct {
	HNTitle         string
	HNEntryURL      string
	HNContent       string
	BubblesTitle    string
	BubblesEntryURL string
	BubblesContent  string
	QuantaTitle     string
	QuantaEntryURL  string
	QuantaSummary   string
	QuantaFullHTML  string
}

type rssFeed struct {
	Channel struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			PubDate     string `xml:"pubDate"`
			Description string `xml:"description"`
		} `xml:"item"`
	} `xml:"channel"`
}

type atomFeed struct {
	Entries []struct {
		Title string `xml:"title"`
		Link  struct {
			Href string `xml:"href,attr"`
		} `xml:"link"`
		Published string `xml:"published"`
		Content   string `xml:"content"`
	} `xml:"entry"`
}

type quantaRSS struct {
	Channel struct {
		Items []struct {
			Title   string `xml:"title"`
			Link    string `xml:"link"`
			Content string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
		} `xml:"item"`
	} `xml:"channel"`
}

func fetch(t *testing.T, rawURL string) []byte {
	t.Helper()
	client := &http.Client{Timeout: 45 * time.Second}
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36 MinifluxBridgeLiveTest/0.1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("fetch %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch %s: HTTP %d", rawURL, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func loadLiveData(t *testing.T) *liveData {
	t.Helper()
	ctx := context.Background()
	data := &liveData{}
	var hn rssFeed
	if err := xml.Unmarshal(fetch(t, hnFeedURL), &hn); err != nil {
		t.Fatalf("HN RSS: %v", err)
	}
	if len(hn.Channel.Items) == 0 {
		t.Fatal("HN RSS has no items")
	}
	item := hn.Channel.Items[0]
	data.HNTitle = item.Title
	data.HNEntryURL = item.Link
	data.HNContent = item.Description
	if !strings.Contains(data.HNContent, "storylink") && !strings.Contains(data.HNContent, "hacker news") {
		t.Fatalf("unexpected HN content: %.200s", data.HNContent)
	}

	var bubbles atomFeed
	if err := xml.Unmarshal(fetch(t, bubblesURL), &bubbles); err != nil {
		t.Fatalf("Bubbles feed: %v", err)
	}
	if len(bubbles.Entries) == 0 {
		t.Fatal("Bubbles feed has no entries")
	}
	data.BubblesTitle = bubbles.Entries[0].Title
	data.BubblesEntryURL = bubbles.Entries[0].Link.Href
	data.BubblesContent = bubbles.Entries[0].Content
	if data.BubblesEntryURL == "" || !strings.Contains(data.BubblesContent, "http") {
		t.Fatal("Bubbles entry has no links")
	}

	var quanta quantaRSS
	if err := xml.Unmarshal(fetch(t, quantaFeed), &quanta); err != nil {
		t.Fatalf("Quanta feed: %v", err)
	}
	data.QuantaEntryURL = quantaURL
	data.QuantaTitle = "How Snow Insects Survive Freezing Temperatures"
	for _, q := range quanta.Channel.Items {
		if strings.TrimRight(q.Link, "/") == strings.TrimRight(quantaURL, "/") {
			data.QuantaTitle = q.Title
			data.QuantaSummary = q.Content
			break
		}
	}
	cache, err := extract.NewCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	art, err := extract.NewFetcher(cache).Article(ctx, quantaURL)
	if err != nil {
		t.Fatalf("Quanta article: %v", err)
	}
	data.QuantaFullHTML = art.HTML
	if !strings.Contains(strings.ToLower(art.Text), "snow") {
		t.Fatalf("Quanta extraction looks wrong: %.200s", art.Text)
	}
	if data.QuantaSummary == "" {
		data.QuantaSummary = "<p>" + art.Excerpt + "</p>"
	}
	return data
}

// ---- mock Miniflux ----

type mockEntry struct {
	ID            int64
	Title         string
	URL           string
	Content       string
	PublishedAt   time.Time
	FeedID        int64
	FeedTitle     string
	FeedSiteURL   string
	CategoryID    int64
	CategoryTitle string
	ReadingTime   int
	Author        string
	Starred       bool
	Read          bool
}

type mockMiniflux struct {
	mu         sync.Mutex
	entries    []*mockEntry
	feeds      []map[string]any
	categories []map[string]any
	fetchCalls int
	markCalls  int
	readIDs    []int64
}

func newMockMiniflux(data *liveData, now time.Time) *mockMiniflux {
	hnContent := data.HNContent
	bubblesContent := data.BubblesContent
	quantaSummary := data.QuantaSummary
	m := &mockMiniflux{
		entries: []*mockEntry{
			{ID: 1001, Title: data.HNTitle, URL: data.HNEntryURL, Content: hnContent, PublishedAt: now.Add(-2 * time.Hour), FeedID: 11, FeedTitle: "Hacker News Daily", FeedSiteURL: "https://www.daemonology.net/hn-daily/", CategoryID: 1, CategoryTitle: "Tech", ReadingTime: 5},
			{ID: 1002, Title: data.BubblesTitle, URL: data.BubblesEntryURL, Content: bubblesContent, PublishedAt: now.Add(-2 * 24 * time.Hour), FeedID: 12, FeedTitle: "Bubbles Weekly", FeedSiteURL: "https://bubbles.town/weekly", CategoryID: 1, CategoryTitle: "Tech", ReadingTime: 6},
			{ID: 1003, Title: data.QuantaTitle, URL: data.QuantaEntryURL, Content: quantaSummary, PublishedAt: now.Add(-4 * time.Hour), FeedID: 13, FeedTitle: "Quanta Magazine", FeedSiteURL: "https://www.quantamagazine.org", CategoryID: 2, CategoryTitle: "Science", ReadingTime: 8, Author: "Quanta Magazine"},
		},
		categories: []map[string]any{
			{"id": 1, "title": "Tech"},
			{"id": 2, "title": "Science"},
		},
	}
	m.feeds = []map[string]any{
		{"id": 11, "title": "Hacker News Daily", "site_url": "https://www.daemonology.net/hn-daily/", "feed_url": hnFeedURL, "category": map[string]any{"id": 1, "title": "Tech"}},
		{"id": 12, "title": "Bubbles Weekly", "site_url": "https://bubbles.town/weekly", "feed_url": bubblesURL, "category": map[string]any{"id": 1, "title": "Tech"}},
		{"id": 13, "title": "Quanta Magazine", "site_url": "https://www.quantamagazine.org", "feed_url": quantaFeed, "category": map[string]any{"id": 2, "title": "Science"}},
	}
	return m
}

func (m *mockMiniflux) entryJSON(e *mockEntry) map[string]any {
	return map[string]any{
		"id": e.ID, "title": e.Title, "url": e.URL, "content": e.Content,
		"published_at": e.PublishedAt.UTC().Format(time.RFC3339),
		"status": func() string {
			if e.Read {
				return "read"
			}
			return "unread"
		}(),
		"starred": e.Starred, "reading_time": e.ReadingTime, "author": e.Author,
		"feed_id": e.FeedID,
		"feed": map[string]any{
			"id": e.FeedID, "title": e.FeedTitle, "site_url": e.FeedSiteURL, "feed_url": e.FeedSiteURL,
			"category": map[string]any{"id": e.CategoryID, "title": e.CategoryTitle},
		},
	}
}

func (m *mockMiniflux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.Header.Get("X-Auth-Token") != mockAPIKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	path := r.URL.Path
	switch {
	case path == "/v1/categories":
		writeMockJSON(w, m.categories)
	case path == "/v1/feeds":
		writeMockJSON(w, m.feeds)
	case path == "/v1/entries" && r.Method == http.MethodPut:
		var payload struct {
			EntryIDs []int64 `json:"entry_ids"`
			Status   string  `json:"status"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.markCalls++
		for _, id := range payload.EntryIDs {
			m.readIDs = append(m.readIDs, id)
			for _, e := range m.entries {
				if e.ID == id {
					e.Read = payload.Status == "read"
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/v1/entries/") && strings.HasSuffix(path, "/fetch-content"):
		idPart := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/entries/"), "/fetch-content")
		id, _ := strconv.ParseInt(idPart, 10, 64)
		for _, e := range m.entries {
			if e.ID == id {
				m.fetchCalls++
				e.Content = liveDataForMock.QuantaFullHTML
				e.ReadingTime = 9
				writeMockJSON(w, map[string]any{"content": e.Content, "reading_time": e.ReadingTime})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case strings.HasPrefix(path, "/v1/entries/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/v1/entries/"), 10, 64)
		for _, e := range m.entries {
			if e.ID == id {
				writeMockJSON(w, m.entryJSON(e))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case path == "/v1/entries":
		m.handleEntries(w, r)
	case path == "/healthcheck":
		io.WriteString(w, "OK")
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

var liveDataForMock *liveData

func (m *mockMiniflux) handleEntries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	categoryID, _ := strconv.ParseInt(q.Get("category_id"), 10, 64)
	after, _ := strconv.ParseInt(q.Get("published_after"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	search := strings.ToLower(q.Get("search"))
	starred := q.Get("starred") == "1"
	var matched []*mockEntry
	for _, e := range m.entries {
		if status == "unread" && e.Read {
			continue
		}
		if starred && !e.Starred {
			continue
		}
		if categoryID > 0 && e.CategoryID != categoryID {
			continue
		}
		if after > 0 && e.PublishedAt.Unix() < after {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(e.Title+" "+e.Content), search) {
			continue
		}
		matched = append(matched, e)
	}
	sortEntries(matched)
	total := len(matched)
	if offset >= len(matched) {
		matched = nil
	} else {
		matched = matched[offset:]
	}
	if len(matched) > limit {
		matched = matched[:limit]
	}
	items := make([]map[string]any, 0, len(matched))
	for _, e := range matched {
		items = append(items, m.entryJSON(e))
	}
	writeMockJSON(w, map[string]any{"total": total, "entries": items})
}

func sortEntries(entries []*mockEntry) {
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j].PublishedAt.After(entries[j-1].PublishedAt); j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
}

func writeMockJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ---- EPUB inspection ----

type chapterInfo struct {
	File        string   `json:"file"`
	Title       string   `json:"title"`
	Section     string   `json:"section"`
	HasCode     bool     `json:"has_code"`
	HasImage    bool     `json:"has_image"`
	Placeholder bool     `json:"placeholder"`
	Intro       bool     `json:"intro"`
	ImageNames  []string `json:"image_names,omitempty"`
}

type liveReport struct {
	GeneratedAt       time.Time         `json:"generated_at"`
	TodayBytes        int               `json:"today_bytes"`
	TodayBuildMS      int64             `json:"today_build_ms"`
	CachedMS          int64             `json:"cached_ms"`
	HNChapters        int               `json:"hn_chapters"`
	BubblesChapters   int               `json:"bubbles_chapters"`
	QuantaChapters    int               `json:"quanta_chapters"`
	Images            int               `json:"images"`
	Placeholders      int               `json:"placeholders"`
	FetchContentCalls int               `json:"fetch_content_calls"`
	Roles             map[string]string `json:"roles"`
	Chapters          []chapterInfo     `json:"chapters"`
	Catalog           json.RawMessage   `json:"catalog"`
	MarkRead          map[string]any    `json:"mark_read"`
}

var (
	h1RE     = regexp.MustCompile(`(?s)<h1>(.*?)</h1>`)
	kickerRE = regexp.MustCompile(`(?s)<p class="kicker">(.*?)</p>`)
	imgRE    = regexp.MustCompile(`<img[^>]+src="(images/[^"]+)"`)
)

func inspectEPUB(t *testing.T, data []byte) (map[string]*zip.File, *zip.Reader, []chapterInfo) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	if len(zr.File) == 0 || zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store {
		t.Fatal("mimetype is not the first stored file")
	}
	if len(zr.File[0].Extra) != 0 {
		t.Fatal("mimetype has an extra field")
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	for name, f := range files {
		if strings.HasSuffix(name, ".xhtml") || strings.HasSuffix(name, ".opf") || strings.HasSuffix(name, ".ncx") || name == "META-INF/container.xml" {
			raw := mustReadZip(t, f)
			var anyXML any
			if err := xml.Unmarshal(raw, &anyXML); err != nil {
				t.Errorf("%s is not well-formed XML: %v", name, err)
			}
		}
	}
	var chapters []chapterInfo
	for name := range files {
		if !strings.HasPrefix(name, "OEBPS/ch") || !strings.HasSuffix(name, ".xhtml") {
			continue
		}
		raw := string(mustReadZip(t, files[name]))
		ch := chapterInfo{File: name, HasCode: strings.Contains(raw, "<pre"), HasImage: strings.Contains(raw, `<img src="images/`), Placeholder: strings.Contains(raw, `class="placeholder"`), Intro: strings.Contains(raw, "This roundup was expanded")}
		if m := h1RE.FindStringSubmatch(raw); len(m) > 1 {
			ch.Title = html.UnescapeString(m[1])
		}
		if m := kickerRE.FindStringSubmatch(raw); len(m) > 1 {
			ch.Section = html.UnescapeString(m[1])
		}
		for _, m := range imgRE.FindAllStringSubmatch(raw, -1) {
			ch.ImageNames = append(ch.ImageNames, m[1])
		}
		chapters = append(chapters, ch)
	}
	return files, zr, chapters
}

func mustReadZip(t *testing.T, f *zip.File) []byte {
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
	return raw
}

// jpegInfo parses JPEG markers from the header before the scan data.
func jpegInfo(data []byte) (baseline bool, progressive bool, width, height, components int, err error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return false, false, 0, 0, 0, fmt.Errorf("not a JPEG")
	}
	i := 2
	for i+3 < len(data) {
		if data[i] != 0xFF {
			i++
			continue
		}
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			break
		}
		marker := data[i]
		i++
		if marker == 0xD9 || marker == 0xDA {
			break
		}
		if marker >= 0xD0 && marker <= 0xD7 || marker == 0x01 {
			continue
		}
		if i+1 >= len(data) {
			break
		}
		length := int(data[i])<<8 | int(data[i+1])
		if length < 2 || i+length > len(data) {
			break
		}
		if marker == 0xC0 || marker == 0xC1 || marker == 0xC2 {
			if length < 8 {
				return false, false, 0, 0, 0, fmt.Errorf("short SOF")
			}
			height = int(data[i+3])<<8 | int(data[i+4])
			width = int(data[i+5])<<8 | int(data[i+6])
			components = int(data[i+7])
			return marker != 0xC2, marker == 0xC2, width, height, components, nil
		}
		i += length
	}
	return false, false, 0, 0, 0, fmt.Errorf("no SOF marker")
}

func validateImages(t *testing.T, files map[string]*zip.File) int {
	t.Helper()
	count := 0
	for name, f := range files {
		if !strings.HasPrefix(name, "OEBPS/images/") {
			continue
		}
		count++
		raw := mustReadZip(t, f)
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".webp") || strings.HasSuffix(lower, ".gif") {
			t.Errorf("unsupported image survived: %s", name)
		}
		if bytes.Contains(raw, []byte("WEBP")) && bytes.Contains(raw, []byte("RIFF")) {
			t.Errorf("WebP bytes found in %s", name)
		}
		if strings.HasSuffix(lower, ".gif") || bytes.HasPrefix(raw, []byte("GIF8")) {
			t.Errorf("GIF bytes found in %s", name)
		}
		if strings.HasSuffix(lower, ".jpg") {
			baseline, progressive, width, height, components, err := jpegInfo(raw)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if !baseline || progressive {
				t.Errorf("%s is not baseline JPEG", name)
			}
			if width > 460 || width < 20 || height < 20 {
				t.Errorf("%s has dimensions %dx%d", name, width, height)
			}
			if components != 1 {
				t.Errorf("%s has %d components, want grayscale", name, components)
			}
		}
		if strings.HasSuffix(lower, ".png") && !strings.Contains(lower, "qr-") {
			t.Errorf("unexpected PNG image %s", name)
		}
	}
	return count
}

func extractEPUB(t *testing.T, data []byte, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		name := filepath.Clean(f.Name)
		if strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			t.Fatalf("unsafe zip path %q", f.Name)
		}
		path := filepath.Join(dir, name)
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(path, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, mustReadZip(t, f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func artifactDir() string {
	if v := os.Getenv("BRIDGE_ARTIFACT_DIR"); v != "" {
		return v
	}
	return filepath.Join("..", "..", "private", "test-epub-out")
}

func TestLiveFeedsEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("live network test")
	}
	now := time.Now()
	data := loadLiveData(t)
	liveDataForMock = data
	mock := newMockMiniflux(data, now)
	mockHTTP := httptest.NewServer(mock)
	defer mockHTTP.Close()

	cfg := config.Defaults()
	cfg.Miniflux.URL = mockHTTP.URL
	cfg.Miniflux.APIKey = mockAPIKey
	cfg.Access.LoginDisabled = true
	cfg.Bridge.Token = bridgeToken
	cfg.Digest.MaxAge = "168h"
	cfg.Digest.MaxEntries = 10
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
	srv, err := server.New(server.Options{DataDir: dir, Version: "live-test", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	bridge := httptest.NewServer(srv.Handler())
	defer bridge.Close()
	client := &http.Client{Timeout: 12 * time.Minute}

	get := func(path string) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodGet, bridge.URL+path, nil)
		req.Header.Set("X-Bridge-Token", bridgeToken)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, raw
	}

	// Catalog first, as the device does.
	resp, catalog := get("/api/catalog?list=today&page=1&limit=8")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog status=%d: %s", resp.StatusCode, catalog)
	}
	var cat struct {
		Items []struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			EntryIDs string `json:"entry_ids"`
			Subtitle string `json:"subtitle"`
		} `json:"items"`
	}
	if err := json.Unmarshal(catalog, &cat); err != nil {
		t.Fatal(err)
	}
	if len(cat.Items) != 1 || cat.Items[0].ID != "today" || !strings.Contains(cat.Items[0].EntryIDs, "1001") {
		t.Fatalf("catalog = %+v", cat)
	}

	started := time.Now()
	resp, today := get("/api/epub/today.epub")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("today status=%d: %s", resp.StatusCode, today)
	}
	if resp.Header.Get("Content-Type") != "application/epub+zip" {
		t.Fatalf("content type = %q", resp.Header.Get("Content-Type"))
	}
	buildMS := time.Since(started).Milliseconds()
	files, zr, chapters := inspectEPUB(t, today)
	for _, required := range []string{"OEBPS/00_overview.xhtml", "OEBPS/nav.xhtml", "OEBPS/toc.ncx", "OEBPS/content.opf", "OEBPS/style.css"} {
		if files[required] == nil {
			t.Fatalf("missing %s", required)
		}
	}
	nav := string(mustReadZip(t, files["OEBPS/nav.xhtml"]))
	if !strings.Contains(nav, "Hacker News Daily") || !strings.Contains(nav, "Bubbles Weekly") || !strings.Contains(nav, "Quanta Magazine") {
		t.Errorf("nav missing a source: %s", nav)
	}
	if strings.Count(nav, "<ol>") < 5 {
		t.Errorf("nav is not nested for expanded roundups")
	}
	ncx := string(mustReadZip(t, files["OEBPS/toc.ncx"]))
	if !strings.Contains(ncx, "Hacker News Daily") {
		t.Error("ncx missing HN")
	}
	css := string(mustReadZip(t, files["OEBPS/style.css"]))
	if !strings.Contains(css, "white-space: pre-wrap") || !strings.Contains(css, "border-left: 3px solid") {
		t.Error("e-ink CSS missing code wrapping or quote border")
	}
	allChapters := ""
	hnChapters, bubblesChapters, quantaChapters, placeholders := 0, 0, 0, 0
	for _, f := range files {
		if strings.HasPrefix(f.Name, "OEBPS/ch") {
			allChapters += string(mustReadZip(t, f))
		}
	}
	for _, ch := range chapters {
		switch {
		case strings.Contains(ch.Section, "Hacker News"):
			hnChapters++
		case strings.Contains(ch.Section, "Bubbles"):
			bubblesChapters++
		case strings.Contains(ch.Section, "Quanta"):
			quantaChapters++
		}
		if ch.Placeholder {
			placeholders++
		}
	}
	if hnChapters < 3 {
		t.Errorf("HN chapters = %d, link expansion did not produce enough", hnChapters)
	}
	if bubblesChapters < 2 {
		t.Errorf("Bubbles chapters = %d", bubblesChapters)
	}
	if quantaChapters < 1 || !strings.Contains(allChapters, "snow") && !strings.Contains(allChapters, "insect") {
		t.Errorf("Quanta full content missing")
	}
	for _, ch := range chapters {
		lowerTitle := strings.ToLower(ch.Title)
		if strings.Contains(lowerTitle, "comment") || strings.Contains(lowerTitle, "on bubbles") {
			t.Errorf("discussion link became a chapter: %q", ch.Title)
		}
	}
	if strings.Contains(nav, "comments") || strings.Contains(nav, "on Bubbles") {
		t.Error("discussion link leaked into the TOC")
	}
	if mock.fetchCalls == 0 {
		t.Error("Miniflux fetch-content was not called for Quanta")
	}
	imageCount := validateImages(t, files)
	if imageCount < 2 {
		t.Errorf("images = %d, want article images and QR codes", imageCount)
	}
	if !strings.Contains(allChapters, `src="images/`) {
		t.Error("no local image references in chapters")
	}

	// Pre-generated/cached answer must be fast.
	cacheStart := time.Now()
	resp2, today2 := get("/api/epub/today.epub")
	if resp2.StatusCode != http.StatusOK || len(today2) != len(today) {
		t.Fatalf("cached response differs (%d vs %d)", len(today2), len(today))
	}
	cachedMS := time.Since(cacheStart).Milliseconds()
	if cachedMS > 2000 {
		t.Errorf("cached today EPUB took %dms, want < 2000ms", cachedMS)
	}

	// Save artifacts for visual verification.
	outDir := artifactDir()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "today.epub"), today, 0o644); err != nil {
		t.Fatal(err)
	}
	extractEPUB(t, today, filepath.Join(outDir, "today"))

	// Focused EPUBs for the three sources.
	type namedEPUB struct {
		name string
		path string
	}
	downloads := []namedEPUB{
		{"hn", "/api/epub/1001.epub"},
		{"bubbles", "/api/epub/1002.epub"},
		{"quanta", "/api/epub/1003.epub"},
	}
	epubData := map[string][]byte{"today": today}
	for _, d := range downloads {
		r, raw := get(d.path)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d: %s", d.name, r.StatusCode, raw)
		}
		inspectEPUB(t, raw)
		validateImages(t, func() map[string]*zip.File {
			files, _, _ := inspectEPUB(t, raw)
			return files
		}())
		if err := os.WriteFile(filepath.Join(outDir, d.name+".epub"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		extractEPUB(t, raw, filepath.Join(outDir, d.name))
		epubData[d.name] = raw
	}

	// Mark-read with no entry_ids must resolve through the persisted digest map.
	payload := strings.NewReader(`{"item_type":"digest","item_id":"today","end_percent":"100","event_id":"live-e2e"}`)
	req, _ := http.NewRequest(http.MethodPost, bridge.URL+"/api/mark-read", payload)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Bridge-Token", bridgeToken)
	markResp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	markBody, _ := io.ReadAll(markResp.Body)
	markResp.Body.Close()
	if markResp.StatusCode != http.StatusOK {
		t.Fatalf("mark-read status=%d: %s", markResp.StatusCode, markBody)
	}
	var markResult map[string]any
	if err := json.Unmarshal(markBody, &markResult); err != nil {
		t.Fatal(err)
	}
	if int(markResult["marked"].(float64)) != 3 || mock.markCalls == 0 {
		t.Fatalf("mark-read result = %v, calls = %d", markResult, mock.markCalls)
	}

	// Roles for the screenshot script.
	roles := map[string]string{}
	roles["overview"] = "OEBPS/00_overview.xhtml"
	for _, ch := range chapters {
		if ch.Intro || ch.Placeholder {
			continue
		}
		if strings.Contains(ch.Section, "Hacker News") {
			if roles["hn"] == "" || (ch.HasCode && roles["hn_code"] == "") {
				if ch.HasCode {
					roles["hn_code"] = ch.File
				}
				if roles["hn"] == "" {
					roles["hn"] = ch.File
				}
			}
		}
		if strings.Contains(ch.Section, "Bubbles") && roles["bubbles"] == "" {
			roles["bubbles"] = ch.File
		}
		if strings.Contains(ch.Section, "Quanta") && roles["quanta"] == "" {
			roles["quanta"] = ch.File
		}
		if ch.HasCode && roles["any_code"] == "" {
			roles["any_code"] = ch.File
		}
	}
	if roles["hn"] == "" {
		t.Error("no HN article chapter found")
	}
	if roles["bubbles"] == "" {
		t.Error("no Bubbles article chapter found")
	}
	if roles["quanta"] == "" {
		t.Error("no Quanta article chapter found")
	}

	report := liveReport{
		GeneratedAt: time.Now(), TodayBytes: len(today), TodayBuildMS: buildMS, CachedMS: cachedMS,
		HNChapters: hnChapters, BubblesChapters: bubblesChapters, QuantaChapters: quantaChapters,
		Images: imageCount, Placeholders: placeholders, FetchContentCalls: mock.fetchCalls,
		Roles: roles, Chapters: chapters, Catalog: json.RawMessage(catalog), MarkRead: markResult,
	}
	reportBytes, _ := json.MarshalIndent(report, "", "  ")
	if err := os.WriteFile(filepath.Join(outDir, "live-report.json"), reportBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("today.epub %d bytes, build %dms, cached %dms, %d chapters, %d images, %d placeholders, fetch-content %d",
		len(today), buildMS, cachedMS, len(chapters), imageCount, placeholders, mock.fetchCalls)
	t.Logf("roles: %v", roles)
	_ = zr
}
