// Package digest turns Miniflux entries into device catalog rows and EPUBs.
package digest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/extract"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
)

var (
	// ErrUnknownList means a stale or invalid list slug.
	ErrUnknownList = errors.New("unknown list")
	// ErrNoContent means a digest or entry has nothing to include.
	ErrNoContent = errors.New("no unread articles")
	// ErrUnknownItem means the digest or entry does not exist.
	ErrUnknownItem = errors.New("unknown item")
)

// List is one CrossPoint browse list.
type List struct {
	Type  string `json:"type"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// ListsResponse is the /api/lists body.
type ListsResponse struct {
	Lists []List `json:"lists"`
}

// ItemMeta is the stable sidecar-friendly identity of a catalog item.
type ItemMeta struct {
	ItemType string `json:"item_type"`
	ItemID   string `json:"item_id"`
	EntryIDs string `json:"entry_ids"`
}

// CatalogItem is one /api/catalog row. The field names are the firmware contract.
type CatalogItem struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Subtitle     string    `json:"subtitle"`
	Author       string    `json:"author,omitempty"`
	DetailAuthor string    `json:"detail_author"`
	EntryIDs     string    `json:"entry_ids"`
	Summary      string    `json:"summary"`
	DownloadURL  string    `json:"download_url,omitempty"`
	Filename     string    `json:"filename,omitempty"`
	Meta         *ItemMeta `json:"meta,omitempty"`
}

// CatalogResponse is the /api/catalog body.
type CatalogResponse struct {
	Items []CatalogItem `json:"items"`
}

// CategoryView is a category digest the bridge offers.
type CategoryView struct {
	ID    int64
	Title string
	Feeds int
}

func localNow(now time.Time, cfg config.Config) time.Time {
	return now.In(cfg.Location())
}

func dateStamp(now time.Time, cfg config.Config) string {
	return localNow(now, cfg).Format("2006-01-02")
}

func shortDate(now time.Time, cfg config.Config) string {
	return localNow(now, cfg).Format("Jan 2")
}

// IncludedFeeds returns feed metadata and which feeds count towards digests.
func (b *Builder) IncludedFeeds(ctx context.Context, api miniflux.API, cfg config.Config) ([]miniflux.Feed, map[int64]miniflux.Feed, error) {
	feeds, err := api.Feeds(ctx)
	if err != nil {
		return nil, nil, err
	}
	byID := map[int64]miniflux.Feed{}
	included := make([]miniflux.Feed, 0, len(feeds))
	for _, f := range feeds {
		byID[f.ID] = f
		if cfg.FeedSettings(f.ID).Include {
			included = append(included, f)
		}
	}
	sort.Slice(included, func(i, j int) bool {
		if included[i].CategoryTitle != included[j].CategoryTitle {
			return included[i].CategoryTitle < included[j].CategoryTitle
		}
		return included[i].Title < included[j].Title
	})
	return included, byID, nil
}

// Categories returns category digests that have at least one included feed.
func (b *Builder) Categories(ctx context.Context, api miniflux.API, cfg config.Config) ([]CategoryView, error) {
	if !cfg.Views.Categories {
		return nil, nil
	}
	cats, err := api.Categories(ctx)
	if err != nil {
		return nil, err
	}
	included, _, err := b.IncludedFeeds(ctx, api, cfg)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	counts := map[int64]int{}
	for _, c := range cats {
		names[c.ID] = c.Title
	}
	for _, f := range included {
		counts[f.CategoryID]++
		if names[f.CategoryID] == "" {
			names[f.CategoryID] = f.CategoryTitle
		}
	}
	out := make([]CategoryView, 0, len(counts))
	for id, n := range counts {
		title := names[id]
		if title == "" {
			title = "Uncategorized"
		}
		out = append(out, CategoryView{ID: id, Title: title, Feeds: n})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title) })
	return out, nil
}

// Lists builds the firmware browse list, falling back to Unread when every view is off.
func (b *Builder) Lists(ctx context.Context, api miniflux.API, cfg config.Config) (*ListsResponse, error) {
	resp := &ListsResponse{Lists: []List{}}
	if cfg.Views.Today {
		resp.Lists = append(resp.Lists, List{
			Type: "digest", Title: "Today's Digest",
			URL: "/api/catalog?list=today&page={page}&limit={limit}",
		})
	}
	if cfg.Views.Categories {
		cats, err := b.Categories(ctx, api, cfg)
		if err == nil {
			for _, cat := range cats {
				title := cat.Title
				if len([]rune(title)) > 19 {
					title = truncateRunes(title, 18) + "…"
				}
				resp.Lists = append(resp.Lists, List{
					Type:  "digest",
					Title: title + " Digest",
					URL:   "/api/catalog?list=category-" + strconv.FormatInt(cat.ID, 10) + "&page={page}&limit={limit}",
				})
			}
		}
	}
	// Unread Articles is always included: the plugin contract requires it
	// as the guaranteed discovery path even when the views toggle is off.
	resp.Lists = append(resp.Lists, List{
		Type: "entry", Title: "Unread Articles",
		URL: "/api/catalog?list=unread&page={page}&limit={limit}",
	})
	if cfg.Views.Starred {
		resp.Lists = append(resp.Lists, List{
			Type: "entry", Title: "Starred",
			URL: "/api/catalog?list=starred&page={page}&limit={limit}",
		})
	}
	if len(resp.Lists) == 0 {
		resp.Lists = append(resp.Lists, List{
			Type: "entry", Title: "Unread Articles",
			URL: "/api/catalog?list=unread&page={page}&limit={limit}",
		})
	}
	return resp, nil
}

// Catalog returns one page of catalog rows for a list or a search.
func (b *Builder) Catalog(ctx context.Context, api miniflux.API, cfg config.Config, list, query string, page, limit int) (*CatalogResponse, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 8
	}
	if limit > 50 {
		limit = 50
	}
	now := b.now()
	query = strings.TrimSpace(query)
	if query != "" {
		entries, _, err := api.Entries(ctx, miniflux.EntryQuery{
			Search: query, Limit: limit, Offset: (page - 1) * limit,
		})
		if err != nil {
			return nil, err
		}
		items := make([]CatalogItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, b.entryItem(e, cfg, now))
		}
		return &CatalogResponse{Items: items}, nil
	}
	switch {
	case list == "today":
		entries, err := b.TodayEntries(ctx, api, cfg, now)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			return &CatalogResponse{Items: []CatalogItem{}}, nil
		}
		catTitle := "Today's Digest"
		item := b.digestItem("today", catTitle, entries, cfg, now)
		if meta, ok := b.cachedDigestMeta(ctx, api, "today", "", entries, cfg, now); ok {
			applyCachedDigest(&item, meta)
		}
		return &CatalogResponse{Items: []CatalogItem{item}}, nil
	case strings.HasPrefix(list, "category-"):
		id, err := strconv.ParseInt(strings.TrimPrefix(list, "category-"), 10, 64)
		if err != nil {
			return nil, ErrUnknownList
		}
		cats, err := b.Categories(ctx, api, cfg)
		if err != nil {
			return nil, err
		}
		title := ""
		for _, c := range cats {
			if c.ID == id {
				title = c.Title
				break
			}
		}
		if title == "" {
			return nil, ErrUnknownList
		}
		entries, err := b.CategoryEntries(ctx, api, cfg, id, now)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			return &CatalogResponse{Items: []CatalogItem{}}, nil
		}
		item := b.digestItem("category-"+strconv.FormatInt(id, 10), title, entries, cfg, now)
		item.DownloadURL = "/api/epub/category-" + strconv.FormatInt(id, 10) + ".epub"
		if meta, ok := b.cachedDigestMeta(ctx, api, "category-"+strconv.FormatInt(id, 10), title, entries, cfg, now); ok {
			applyCachedDigest(&item, meta)
		}
		return &CatalogResponse{Items: []CatalogItem{item}}, nil
	case list == "unread":
		entries, _, err := api.Entries(ctx, miniflux.EntryQuery{
			Status: "unread", Limit: limit, Offset: (page - 1) * limit,
		})
		if err != nil {
			return nil, err
		}
		items := make([]CatalogItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, b.entryItem(e, cfg, now))
		}
		return &CatalogResponse{Items: items}, nil
	case list == "starred":
		entries, _, err := api.Entries(ctx, miniflux.EntryQuery{
			Starred: true, Limit: limit, Offset: (page - 1) * limit,
		})
		if err != nil {
			return nil, err
		}
		items := make([]CatalogItem, 0, len(entries))
		for _, e := range entries {
			item := b.entryItem(e, cfg, now)
			item.Subtitle = "Starred · " + item.Subtitle
			if len([]rune(item.Subtitle)) > 60 {
				item.Subtitle = truncateRunes(item.Subtitle, 59) + "…"
			}
			items = append(items, item)
		}
		return &CatalogResponse{Items: items}, nil
	case list == "":
		entries, _, err := api.Entries(ctx, miniflux.EntryQuery{
			Status: "unread", Limit: limit, Offset: (page - 1) * limit,
		})
		if err != nil {
			return nil, err
		}
		items := make([]CatalogItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, b.entryItem(e, cfg, now))
		}
		return &CatalogResponse{Items: items}, nil
	default:
		return nil, ErrUnknownList
	}
}

func (b *Builder) digestItem(id, title string, entries []miniflux.Entry, cfg config.Config, now time.Time) CatalogItem {
	minutes := 0
	ids := make([]string, 0, len(entries))
	feedSet := map[int64]bool{}
	for _, e := range entries {
		minutes += entryMinutes(e)
		ids = append(ids, strconv.FormatInt(e.ID, 10))
		feedSet[e.FeedID] = true
	}
	if minutes < 1 {
		minutes = 1
	}
	rowTitle := digestRowTitle(id, title, cfg, now)
	subtitle := fmt.Sprintf("%d %s · %d min read", len(entries), plural(len(entries), "article", "articles"), minutes)
	filename := digestFilename(id, title, cfg, now)
	entryIDs := csvIDs(ids)
	return CatalogItem{
		ID:           id,
		Title:        rowTitle,
		Subtitle:     subtitle,
		Author:       "Miniflux",
		DetailAuthor: "Miniflux",
		EntryIDs:     entryIDs,
		Summary:      fmt.Sprintf("%d unread %s from %d %s, ready as one EPUB.", len(entries), plural(len(entries), "article", "articles"), len(feedSet), plural(len(feedSet), "feed", "feeds")),
		DownloadURL:  "/api/epub/" + id + ".epub",
		Filename:     filename,
		Meta:         &ItemMeta{ItemType: "digest", ItemID: id, EntryIDs: entryIDs},
	}
}

func (b *Builder) entryItem(e miniflux.Entry, cfg config.Config, now time.Time) CatalogItem {
	title := strings.Join(strings.Fields(e.Title), " ")
	rowTitle := entryRowTitle(title)
	feed := e.FeedTitle
	if feed == "" {
		feed = "Miniflux"
	}
	author := entryCreator(e)
	minutes := entryMinutes(e)
	subtitle := fmt.Sprintf("%s · %d min read", feed, minutes)
	if len([]rune(subtitle)) > 60 {
		subtitle = truncateRunes(subtitle, 59) + "…"
	}
	excerpt := extract.Summary(extract.PlainText(e.Content), 220)
	summary := title
	if excerpt != "" && !strings.EqualFold(excerpt, title) {
		summary = title + "\n\n" + excerpt
	}
	if len(summary) > 700 {
		summary = extract.Summary(summary, 700)
	}
	id := strconv.FormatInt(e.ID, 10)
	filename := entryFilename(title, e.ID)
	return CatalogItem{
		ID:           id,
		Title:        rowTitle,
		Subtitle:     subtitle,
		Author:       author,
		DetailAuthor: author,
		EntryIDs:     id,
		Summary:      summary,
		DownloadURL:  "/api/epub/" + id + ".epub",
		Filename:     filename,
		Meta:         &ItemMeta{ItemType: "entry", ItemID: id, EntryIDs: id},
	}
}

func digestRowTitle(itemID, categoryTitle string, cfg config.Config, now time.Time) string {
	if itemID == "today" || itemID == "digest" {
		return "Today's Digest · " + shortDate(now, cfg)
	}
	short := categoryTitle
	if len([]rune(short)) > 20 {
		short = truncateRunes(short, 19) + "…"
	}
	return short + " · " + shortDate(now, cfg)
}

func entryRowTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	if len([]rune(title)) > 36 {
		title = truncateRunes(title, 35) + "…"
	}
	return title
}

func digestFilename(itemID, categoryTitle string, cfg config.Config, now time.Time) string {
	date := dateStamp(now, cfg)
	if itemID == "today" || itemID == "digest" {
		if cfg.Digest.DatedFilenames {
			return "todays-digest-" + date + ".epub"
		}
		return "today.epub"
	}
	if cfg.Digest.DatedFilenames {
		return slug(categoryTitle) + "-digest-" + date + ".epub"
	}
	return slug(itemID) + ".epub"
}

func entryFilename(title string, id int64) string {
	return slug(title) + "-" + strconv.FormatInt(id, 10) + ".epub"
}

func entryCreator(e miniflux.Entry) string {
	author := strings.TrimSpace(e.Author)
	if author == "" {
		author = strings.TrimSpace(e.FeedTitle)
	}
	if author == "" {
		author = "Miniflux"
	}
	return author
}

func applyCachedDigest(item *CatalogItem, meta cacheMeta) {
	count := meta.EntryCount
	if count <= 0 {
		count = len(meta.EntryIDs)
	}
	if count <= 0 {
		return
	}
	minutes := meta.Minutes
	if minutes < 1 {
		minutes = 1
	}
	ids := make([]string, 0, len(meta.EntryIDs))
	for _, id := range meta.EntryIDs {
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	entryIDs := csvIDs(ids)
	item.EntryIDs = entryIDs
	item.Subtitle = fmt.Sprintf("%d %s · %d min read", count, plural(count, "article", "articles"), minutes)
	if meta.FeedCount > 0 {
		item.Summary = fmt.Sprintf("%d unread %s from %d %s, ready as one EPUB.", count, plural(count, "article", "articles"), meta.FeedCount, plural(meta.FeedCount, "feed", "feeds"))
	}
	if item.Meta != nil {
		item.Meta.EntryIDs = entryIDs
	}
}

func entryMinutes(e miniflux.Entry) int {
	if e.ReadingTime > 0 {
		return e.ReadingTime
	}
	text := extract.PlainText(e.Content)
	if n := extract.ReadingMinutes(text); n > 0 {
		return n
	}
	return 1
}

func csvIDs(ids []string) string {
	out := strings.Join(ids, ",")
	if len(out) > 1000 {
		return ""
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func slug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	lastDash := true
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "epub"
	}
	if len(out) > 60 {
		out = strings.Trim(out[:60], "-")
	}
	return out
}
