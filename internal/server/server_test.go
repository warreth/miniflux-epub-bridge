package server_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
	"github.com/warreth/miniflux-epub-bridge/internal/server"
	"github.com/warreth/miniflux-epub-bridge/internal/testutil"
)

var fixedNow = time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)

type harness struct {
	srv     *server.Server
	fake    *testutil.Fake
	http    *httptest.Server
	dir     string
	baseURL string
}

func newHarness(t *testing.T, configured bool, mutate func(*config.Config)) *harness {
	t.Helper()
	dir := t.TempDir()
	fake := testutil.NewFake()
	fake.SeedDemo(fixedNow)
	if configured {
		cfg := config.Defaults()
		cfg.Miniflux.URL = "http://miniflux.test"
		cfg.Miniflux.APIKey = "test-key"
		cfg.Access.LoginDisabled = true
		cfg.Bridge.Token = "secret-token"
		if mutate != nil {
			mutate(cfg)
		}
		if err := config.Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := server.New(server.Options{
		DataDir: dir, Version: "test-version", Now: func() time.Time { return fixedNow },
		API: func(config.Config) miniflux.API { return fake },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &harness{srv: srv, fake: fake, http: ts, dir: dir, baseURL: ts.URL}
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func (h *harness) get(t *testing.T, path, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.baseURL+path, nil)
	if token != "" {
		req.Header.Set("X-Bridge-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func (h *harness) postJSON(t *testing.T, path string, body any, token string) *http.Response {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, h.baseURL+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Bridge-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func decodeJSON[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	defer resp.Body.Close()
	var v T
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return v
}

func TestDeviceAuthAndHealth(t *testing.T) {
	h := newHarness(t, true, nil)
	resp := h.get(t, "/api/health", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = h.get(t, "/api/health", "wrong")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = h.get(t, "/api/health?token=secret-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("query token status = %d", resp.StatusCode)
	}
	var health struct {
		Status            string `json:"status"`
		Version           string `json:"version"`
		MinifluxConnected bool   `json:"miniflux_connected"`
		UnreadCount       int    `json:"unread_count"`
	}
	health = decodeJSON[struct {
		Status            string `json:"status"`
		Version           string `json:"version"`
		MinifluxConnected bool   `json:"miniflux_connected"`
		UnreadCount       int    `json:"unread_count"`
	}](t, resp)
	if health.Status != "ok" || health.Version != "test-version" || !health.MinifluxConnected || health.UnreadCount != 4 {
		t.Fatalf("health = %+v", health)
	}

	open := newHarness(t, true, func(c *config.Config) { c.Bridge.Token = "" })
	resp = open.get(t, "/api/health", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("open bridge status = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestListsAndCatalog(t *testing.T) {
	h := newHarness(t, true, func(c *config.Config) { c.Digest.MaxAge = "168h" })
	resp := h.get(t, "/api/lists", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lists status = %d", resp.StatusCode)
	}
	var lists struct {
		Lists []struct {
			Type  string `json:"type"`
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"lists"`
	}
	lists = decodeJSON[struct {
		Lists []struct {
			Type  string `json:"type"`
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"lists"`
	}](t, resp)
	if len(lists.Lists) != 5 {
		t.Fatalf("lists = %+v", lists.Lists)
	}
	if lists.Lists[0].Type != "digest" || !strings.Contains(lists.Lists[0].URL, "{page}") || !strings.Contains(lists.Lists[0].URL, "{limit}") {
		t.Fatalf("today list = %+v", lists.Lists[0])
	}
	if lists.Lists[len(lists.Lists)-1].Type != "entry" || lists.Lists[len(lists.Lists)-1].Title != "Starred" {
		t.Fatalf("last list = %+v", lists.Lists[len(lists.Lists)-1])
	}

	resp = h.get(t, "/api/catalog?list=today&page=1&limit=8", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog status = %d", resp.StatusCode)
	}
	var catalog struct {
		Items []struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			Subtitle     string `json:"subtitle"`
			DetailAuthor string `json:"detail_author"`
			EntryIDs     string `json:"entry_ids"`
			Summary      string `json:"summary"`
			Meta         struct {
				ItemType string `json:"item_type"`
				ItemID   string `json:"item_id"`
				EntryIDs string `json:"entry_ids"`
			} `json:"meta"`
		} `json:"items"`
	}
	catalog = decodeJSON[struct {
		Items []struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			Subtitle     string `json:"subtitle"`
			DetailAuthor string `json:"detail_author"`
			EntryIDs     string `json:"entry_ids"`
			Summary      string `json:"summary"`
			Meta         struct {
				ItemType string `json:"item_type"`
				ItemID   string `json:"item_id"`
				EntryIDs string `json:"entry_ids"`
			} `json:"meta"`
		} `json:"items"`
	}](t, resp)
	if len(catalog.Items) != 1 {
		t.Fatalf("today items = %+v", catalog.Items)
	}
	item := catalog.Items[0]
	if item.ID != "today" || !strings.HasPrefix(item.Title, "Today's Digest ·") {
		t.Errorf("today item = %+v", item)
	}
	gotIDs := strings.Split(item.EntryIDs, ",")
	if len(gotIDs) != 3 || !contains(gotIDs, "101") || !contains(gotIDs, "102") || !contains(gotIDs, "103") ||
		item.Meta.ItemType != "digest" || item.Meta.ItemID != "today" {
		t.Errorf("today ids = %+v", item)
	}
	if !strings.Contains(item.Subtitle, "3 articles") || item.DetailAuthor != "Miniflux" {
		t.Errorf("today subtitle = %+v", item)
	}

	resp = h.get(t, "/api/catalog?list=category-1&page=1&limit=8", "secret-token")
	var category struct {
		Items []struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			Author   string `json:"author"`
			Filename string `json:"filename"`
		} `json:"items"`
	}
	category = decodeJSON[struct {
		Items []struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			Author   string `json:"author"`
			Filename string `json:"filename"`
		} `json:"items"`
	}](t, resp)
	if len(category.Items) != 1 || category.Items[0].ID != "category-1" ||
		!strings.HasPrefix(category.Items[0].Title, "Tech ·") ||
		category.Items[0].Author != "Miniflux" ||
		category.Items[0].Filename != "tech-digest-2026-12-11.epub" {
		t.Fatalf("category catalog item = %+v", category.Items)
	}

	resp = h.get(t, "/api/catalog?list=unread&page=1&limit=2", "secret-token")
	page1 := decodeJSON[struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}](t, resp)
	if len(page1.Items) != 2 {
		t.Fatalf("unread page1 = %+v", page1.Items)
	}
	resp = h.get(t, "/api/catalog?list=unread&page=2&limit=2", "secret-token")
	page2 := decodeJSON[struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}](t, resp)
	if len(page2.Items) != 2 {
		t.Fatalf("unread page2 = %+v", page2.Items)
	}
	if page1.Items[0].ID == page2.Items[0].ID {
		t.Error("pagination returned the same first item")
	}

	resp = h.get(t, "/api/catalog?q=snow&page=1&limit=8", "secret-token")
	search := decodeJSON[struct {
		Items []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Summary string `json:"summary"`
		} `json:"items"`
	}](t, resp)
	if len(search.Items) != 1 || search.Items[0].ID != "103" {
		t.Fatalf("search = %+v", search.Items)
	}
	if !strings.HasPrefix(search.Items[0].Summary, "How snow insects survive") {
		t.Errorf("summary must start with the full title: %q", search.Items[0].Summary)
	}

	resp = h.get(t, "/api/catalog?list=nope", "secret-token")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown list status = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestListsAlwaysIncludeUnread(t *testing.T) {
	h := newHarness(t, true, func(c *config.Config) {
		c.Views.Unread = false
	})
	resp := h.get(t, "/api/lists", "secret-token")
	var lists struct {
		Lists []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"lists"`
	}
	lists = decodeJSON[struct {
		Lists []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"lists"`
	}](t, resp)
	found := false
	for _, l := range lists.Lists {
		if l.Title == "Unread Articles" && strings.Contains(l.URL, "list=unread") {
			found = true
		}
	}
	if !found {
		t.Fatalf("Unread Articles missing with view toggle off: %+v", lists.Lists)
	}
}

func TestSearchIncludesReadEntries(t *testing.T) {
	h := newHarness(t, true, nil)
	h.fake.SetRead(104, true)
	resp := h.get(t, "/api/catalog?q=starred&page=1&limit=8", "secret-token")
	results := decodeJSON[struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}](t, resp)
	if len(results.Items) != 1 || results.Items[0].ID != "104" {
		t.Fatalf("search did not include a read entry: %+v", results.Items)
	}
}

func TestEPUBRoutesAndMarkRead(t *testing.T) {
	h := newHarness(t, true, nil)
	resp := h.get(t, "/api/epub/today.epub", "secret-token")
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("epub status = %d: %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/epub+zip" {
		t.Errorf("content type = %q", ct)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	if zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store {
		t.Fatal("mimetype is not the first stored file")
	}

	resp = h.get(t, "/api/epub/103.epub", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unified entry status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = h.get(t, "/api/epub/entry/103.epub", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("entry alias status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = h.get(t, "/api/epub/category/1.epub", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("category alias status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = h.get(t, "/api/epub/not-a-thing.epub", "secret-token")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown item status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = h.get(t, "/api/epub/999999.epub", "secret-token")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown numeric status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = h.get(t, "/api/epub/category/999.epub", "secret-token")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown category status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// An unfinished book never marks anything, and finished/percent fields
	// cannot bypass the end_percent gate.
	resp = h.postJSON(t, "/api/mark-read", map[string]any{
		"item_type": "digest", "item_id": "today", "entry_ids": "101,102", "end_percent": "42", "event_id": "e1", "finished": true, "percent": "100",
	}, "secret-token")
	result := decodeJSON[struct {
		OK      bool   `json:"ok"`
		Marked  int    `json:"marked"`
		Skipped string `json:"skipped"`
	}](t, resp)
	if !result.OK || result.Marked != 0 || result.Skipped != "not finished" {
		t.Fatalf("unfinished result = %+v", result)
	}
	if h.fake.MarkReadTimes() != 0 {
		t.Fatal("unfinished book marked entries")
	}

	resp = h.postJSON(t, "/api/mark-read", map[string]any{
		"item_type": "entry", "item_id": "103", "percent": "100", "event_id": "percent-only",
	}, "secret-token")
	percentOnly := decodeJSON[struct {
		Marked  int    `json:"marked"`
		Skipped string `json:"skipped"`
	}](t, resp)
	if percentOnly.Marked != 0 || percentOnly.Skipped != "not finished" {
		t.Fatalf("percent-only marked entries: %+v", percentOnly)
	}

	resp = h.postJSON(t, "/api/mark-read", map[string]any{
		"item_type": "entry", "item_id": "999999", "end_percent": "100",
	}, "secret-token")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown mark-read status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = h.postJSON(t, "/api/mark-read", map[string]any{
		"item_type": "digest", "item_id": "today", "entry_ids": "101,102", "end_percent": "100", "event_id": "e2",
	}, "secret-token")
	result = decodeJSON[struct {
		OK      bool   `json:"ok"`
		Marked  int    `json:"marked"`
		Skipped string `json:"skipped"`
	}](t, resp)
	if !result.OK || result.Marked != 2 {
		t.Fatalf("finished result = %+v", result)
	}
	if ids := h.fake.LastMarked(); len(ids) != 2 || ids[0] != 101 {
		t.Fatalf("marked ids = %v", ids)
	}

	// At-least-once delivery must be idempotent.
	before := h.fake.MarkReadTimes()
	resp = h.postJSON(t, "/api/mark-read", map[string]any{
		"item_type": "digest", "item_id": "today", "entry_ids": "101,102", "end_percent": "100", "event_id": "e2",
	}, "secret-token")
	dupe := decodeJSON[struct {
		Duplicate bool `json:"duplicate"`
	}](t, resp)
	if !dupe.Duplicate || h.fake.MarkReadTimes() != before {
		t.Fatal("duplicate event was not deduplicated")
	}

	// Search downloads have an empty type and a numeric id.
	resp = h.postJSON(t, "/api/mark-read", map[string]any{
		"item_type": "", "item_id": "103", "end_percent": "100", "event_id": "e3",
	}, "secret-token")
	numeric := decodeJSON[struct {
		Marked int `json:"marked"`
	}](t, resp)
	if numeric.Marked != 1 {
		t.Fatalf("numeric mark = %+v", numeric)
	}

	// Shared-contract progress also completes.
	resp = h.postJSON(t, "/api/mark-read", map[string]any{
		"item_type": "entry", "item_id": "104", "progress": 100,
	}, "secret-token")
	progress := decodeJSON[struct {
		Marked int `json:"marked"`
	}](t, resp)
	if progress.Marked != 1 {
		t.Fatalf("progress mark = %+v", progress)
	}
}

// waitForMarkCalls polls until the fake Miniflux has observed want mark
// calls. Mark-on-download happens on the server goroutine after the
// response body is written; with a Content-Length response the client
// can observe EOF before that goroutine runs, so a direct assertion
// races it under load.
func waitForMarkCalls(t *testing.T, fake *testutil.Fake, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fake.MarkReadTimes() >= want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("mark calls = %d, want at least %d", fake.MarkReadTimes(), want)
}

func TestMarkReadOnDownload(t *testing.T) {
	h := newHarness(t, true, func(c *config.Config) {
		c.Digest.MarkReadMode = config.MarkReadOnDownload
		c.Digest.MaxAge = "168h"
	})
	resp := h.get(t, "/api/epub/today.epub", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	waitForMarkCalls(t, h.fake, 1)
	if h.fake.MarkReadTimes() != 1 {
		t.Fatalf("mark calls = %d", h.fake.MarkReadTimes())
	}
	if ids := h.fake.LastMarked(); len(ids) != 3 {
		t.Fatalf("marked = %v", ids)
	}
	resp = h.get(t, "/api/epub/today.epub", "secret-token")
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	if h.fake.MarkReadTimes() != 1 {
		t.Fatalf("second download marked again: %d", h.fake.MarkReadTimes())
	}
}

func TestEPUBHeadDoesNotMarkOnDownload(t *testing.T) {
	h := newHarness(t, true, func(c *config.Config) {
		c.Digest.MarkReadMode = config.MarkReadOnDownload
		c.Digest.MaxAge = "168h"
	})
	req, _ := http.NewRequest(http.MethodHead, h.baseURL+"/api/epub/today.epub", nil)
	req.Header.Set("X-Bridge-Token", "secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("head status = %d", resp.StatusCode)
	}
	if resp.ContentLength <= 0 {
		t.Errorf("head content-length = %d, want EPUB size", resp.ContentLength)
	}
	if len(body) != 0 {
		t.Errorf("head body = %d bytes, want 0", len(body))
	}
	if h.fake.MarkReadTimes() != 0 {
		t.Fatalf("head marked entries read: %d calls", h.fake.MarkReadTimes())
	}

	// A real, fully read GET afterwards still marks exactly once.
	resp = h.get(t, "/api/epub/today.epub", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get status = %d", resp.StatusCode)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	waitForMarkCalls(t, h.fake, 1)
	if h.fake.MarkReadTimes() != 1 {
		t.Fatalf("get after head mark calls = %d, want 1", h.fake.MarkReadTimes())
	}
	if ids := h.fake.LastMarked(); len(ids) != 3 {
		t.Fatalf("marked = %v", ids)
	}
}

type failingResponseWriter struct {
	header http.Header
	status int
}

func (w *failingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *failingResponseWriter) WriteHeader(status int) { w.status = status }

func (w *failingResponseWriter) Write(p []byte) (int, error) {
	return len(p) / 2, errors.New("client disconnected")
}

func TestEPUBFailedWriteDoesNotMarkOnDownload(t *testing.T) {
	h := newHarness(t, true, func(c *config.Config) {
		c.Digest.MarkReadMode = config.MarkReadOnDownload
		c.Digest.MaxAge = "168h"
	})
	req := httptest.NewRequest(http.MethodGet, "/api/epub/today.epub", nil)
	req.Header.Set("X-Bridge-Token", "secret-token")
	w := &failingResponseWriter{}
	h.srv.Handler().ServeHTTP(w, req)
	if w.status != http.StatusOK {
		t.Fatalf("failed-write status = %d, want %d", w.status, http.StatusOK)
	}
	if h.fake.MarkReadTimes() != 0 {
		t.Fatalf("failed write marked entries read: %d calls", h.fake.MarkReadTimes())
	}

	// The failed attempt must not consume marking: a subsequent fully
	// read GET (served from cache) still marks exactly once.
	resp := h.get(t, "/api/epub/today.epub", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get status = %d", resp.StatusCode)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	waitForMarkCalls(t, h.fake, 1)
	if h.fake.MarkReadTimes() != 1 {
		t.Fatalf("get after failed write mark calls = %d, want 1", h.fake.MarkReadTimes())
	}
	if ids := h.fake.LastMarked(); len(ids) != 3 {
		t.Fatalf("marked = %v", ids)
	}
}

func TestOPDS(t *testing.T) {
	h := newHarness(t, true, func(c *config.Config) { c.Digest.MaxAge = "168h" })
	resp := h.get(t, "/opds", "secret-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("opds status = %d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var feed struct {
		Title   string `xml:"title"`
		Entries []struct {
			Title string `xml:"title"`
			ID    string `xml:"id"`
			Links []struct {
				Rel  string `xml:"rel,attr"`
				Type string `xml:"type,attr"`
				Href string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(raw, &feed); err != nil {
		t.Fatalf("opds XML: %v\n%s", err, raw)
	}
	if feed.Title != "Miniflux Bridge" || len(feed.Entries) < 4 {
		t.Fatalf("opds feed = %+v", feed)
	}
	found := false
	for _, e := range feed.Entries {
		for _, l := range e.Links {
			if l.Type == "application/epub+zip" && strings.Contains(l.Href, "token=secret-token") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("no acquisition link with a token")
	}
	resp = h.get(t, "/opds", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("opds without token = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestSetupWizardAndPages(t *testing.T) {
	h := newHarness(t, false, nil)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	resp, err := client.Get(h.baseURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "First run") {
		t.Fatalf("unconfigured home missing setup: %s", body)
	}

	// Test connection before saving.
	form := url.Values{"miniflux_url": {"http://miniflux.test"}, "api_key": {"test-key"}}
	resp, err = client.PostForm(h.baseURL+"/setup/test", form)
	if err != nil {
		t.Fatal(err)
	}
	var testResult struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Unread  int    `json:"unread_count"`
	}
	testResult = decodeJSON[struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Unread  int    `json:"unread_count"`
	}](t, resp)
	if !testResult.OK || testResult.Unread != 4 {
		t.Fatalf("connection test = %+v", testResult)
	}

	form = url.Values{
		"miniflux_url":     {"http://miniflux.test"},
		"api_key":          {"test-key"},
		"password":         {"a strong password"},
		"password_confirm": {"a strong password"},
	}
	resp, err = client.PostForm(h.baseURL+"/setup", form)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setup final status = %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "CrossPoint setup") {
		t.Fatalf("setup did not land on connection: %s", body)
	}
	if !strings.Contains(string(body), "copy-token") || !strings.Contains(string(body), "OPDS URL") {
		t.Fatal("setup card missing token or OPDS")
	}
	cfg, err := config.Load(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bridge.Token == "" || cfg.Access.LoginDisabled || cfg.Access.PasswordHash == "" {
		t.Fatalf("saved config = %+v", cfg.Access)
	}
	if !strings.Contains(string(body), cfg.Bridge.Token) {
		t.Fatal("bridge token not shown on connection page")
	}

	// Feeds page and save.
	resp, err = client.Get(h.baseURL + "/feeds")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Hacker News Daily") || !strings.Contains(string(body), "Expand links") {
		t.Fatalf("feeds page missing feeds: %s", body)
	}
	feedsForm := url.Values{
		"feed_ids":        {"11,12,13"},
		"feed_11_include": {"1"},
		"feed_11_expand":  {"1"},
		"feed_13_include": {"1"},
		"feed_13_full":    {"1"},
	}
	req, _ := http.NewRequest(http.MethodPost, h.baseURL+"/feeds", strings.NewReader(feedsForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("feed save status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	cfg, _ = config.Load(h.dir)
	if !cfg.Feeds[11].Expand || !cfg.Feeds[13].FullContent || cfg.Feeds[12].Include {
		t.Fatalf("feed settings = %+v", cfg.Feeds)
	}

	// Settings page and save.
	resp, err = client.Get(h.baseURL + "/settings")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Morning build") || !strings.Contains(string(body), "Europe/Brussels") {
		t.Fatalf("settings page missing fields: %s", body)
	}
	settingsForm := url.Values{
		"max_entries": {"12"}, "max_age": {"48h"}, "mark_read_mode": {"off"},
		"include_images": {"1"}, "include_qr": {"1"}, "dated_filenames": {"1"},
		"schedule_time": {"07:15"}, "timezone": {"Europe/London"},
		"view_today": {"1"}, "view_unread": {"1"},
	}
	resp, err = client.PostForm(h.baseURL+"/settings", settingsForm)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "settings saved") {
		t.Fatalf("settings save status = %d: %s", resp.StatusCode, body)
	}
	cfg, _ = config.Load(h.dir)
	if cfg.Digest.MaxEntries != 12 || cfg.Digest.MaxAge != "48h" || cfg.Digest.MarkReadMode != "off" ||
		cfg.Digest.ScheduleTime != "07:15" || cfg.Digest.Timezone != "Europe/London" {
		t.Fatalf("settings = %+v", cfg.Digest)
	}
	if !cfg.Views.Today || !cfg.Views.Unread || cfg.Views.Starred || cfg.Views.Categories {
		t.Fatalf("views = %+v", cfg.Views)
	}

	// Generate now returns a real EPUB.
	resp, err = client.PostForm(h.baseURL+"/generate", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/epub+zip" {
		t.Fatalf("generate status = %d: %s", resp.StatusCode, data)
	}
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("generate zip: %v", err)
	}
	resp, err = client.Get(h.baseURL + "/activity")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Built") {
		t.Fatalf("activity missing build: %s", body)
	}
}

func TestFeedsMultipartAutosave(t *testing.T) {
	h := newHarness(t, true, nil)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("feed_ids", "11,12,13")
	_ = mw.WriteField("feed_11_include", "1")
	_ = mw.WriteField("feed_12_expand", "1")
	_ = mw.WriteField("feed_13_full", "1")
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, h.baseURL+"/feeds", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("multipart save status = %d: %s", resp.StatusCode, body)
	}
	cfg, err := config.Load(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Feeds[11].Include || !cfg.Feeds[12].Expand || !cfg.Feeds[13].FullContent {
		t.Fatalf("multipart feed settings = %+v", cfg.Feeds)
	}
}

func TestLoginFlow(t *testing.T) {
	hash, _ := config.HashPassword("a strong password")
	h := newHarness(t, true, func(c *config.Config) {
		c.Access.LoginDisabled = false
		c.Access.PasswordHash = hash
	})
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resp, err := client.Get(h.baseURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Sign in") {
		t.Fatalf("expected login page, got %s", body)
	}

	resp, err = client.PostForm(h.baseURL+"/login", url.Values{"password": {"wrong password"}, "next": {"/"}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "does not match") {
		t.Fatalf("wrong password response = %d: %s", resp.StatusCode, body)
	}

	resp, err = client.PostForm(h.baseURL+"/login", url.Values{"password": {"a strong password"}, "next": {"/"}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "CrossPoint setup") {
		t.Fatalf("login did not reach connection: %d: %s", resp.StatusCode, body)
	}
}

func TestFeedsErrorState(t *testing.T) {
	h := newHarness(t, true, nil)
	h.fake.FeedsErr = io.ErrUnexpectedEOF
	resp := h.get(t, "/feeds", "")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Miniflux could not be reached") || !strings.Contains(string(body), "Try again") {
		t.Fatalf("feeds error state missing: %s", body)
	}
}
