package digest

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/epub"
	"github.com/warreth/miniflux-epub-bridge/internal/extract"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
	"github.com/warreth/miniflux-epub-bridge/internal/model"
	"github.com/warreth/miniflux-epub-bridge/internal/state"
)

const (
	maxTotalPieces  = 120
	epubCacheFormat = 2
	expandWorkers   = 4
)

// EPUBResult is a ready download.
type EPUBResult struct {
	Data      []byte
	Filename  string
	Title     string
	ItemID    string
	ItemType  string
	EntryIDs  []int64
	FromCache bool
	Marked    int
}

type cacheMeta struct {
	ItemID      string    `json:"item_id"`
	ItemType    string    `json:"item_type"`
	Title       string    `json:"title"`
	Filename    string    `json:"filename"`
	Category    string    `json:"category,omitempty"`
	Fingerprint string    `json:"fingerprint"`
	Date        string    `json:"date"`
	EntryIDs    []int64   `json:"entry_ids"`
	EntryCount  int       `json:"entry_count"`
	FeedCount   int       `json:"feed_count"`
	Minutes     int       `json:"minutes"`
	GeneratedAt time.Time `json:"generated_at"`
	Pieces      int       `json:"pieces"`
	Format      int       `json:"format"`
}

// GetEPUB returns a cached or freshly built EPUB for a device item id.
func (b *Builder) GetEPUB(ctx context.Context, api miniflux.API, cfg config.Config, rawID string, force, markOnDownload bool) (*EPUBResult, error) {
	kind, id, canonical, ok := ParseItemID(rawID)
	if !ok {
		return nil, ErrUnknownItem
	}
	now := b.now()
	if meta, data, valid := b.readCache(canonical, kind, cfg, now); valid && !force {
		b.ensureState(meta)
		result := &EPUBResult{
			Data: data, Filename: meta.Filename, Title: meta.Title,
			ItemID: canonical, ItemType: meta.ItemType, EntryIDs: meta.EntryIDs,
			FromCache: true,
		}
		if markOnDownload {
			b.applyOnDownload(ctx, api, cfg, meta, result)
		}
		return result, nil
	}

	b.buildMu.Lock()
	defer b.buildMu.Unlock()
	// Another request may have built it while this one waited.
	if meta, data, valid := b.readCache(canonical, kind, cfg, b.now()); valid && !force {
		b.ensureState(meta)
		result := &EPUBResult{
			Data: data, Filename: meta.Filename, Title: meta.Title,
			ItemID: canonical, ItemType: meta.ItemType, EntryIDs: meta.EntryIDs,
			FromCache: true,
		}
		if markOnDownload {
			b.applyOnDownload(ctx, api, cfg, meta, result)
		}
		return result, nil
	}

	started := time.Now()
	report := &Report{Notes: []string{}}
	book, categoryTitle, err := b.buildBook(ctx, api, cfg, kind, id, canonical, now, report)
	if err != nil {
		b.logError(cfg, canonical, "Build failed", err)
		return nil, err
	}
	data, err := epub.Build(book, epub.Options{IncludeQR: cfg.Digest.IncludeQR})
	if err != nil {
		b.logError(cfg, canonical, "EPUB build failed", err)
		return nil, err
	}
	report.Duration = time.Since(started)
	filename := entryFilename(book.Title, id)
	if kind == "digest" {
		filename = digestFilename(canonical, categoryTitle, cfg, now)
	}
	meta := cacheMeta{
		ItemID: canonical, ItemType: kind, Title: book.Title, Filename: filename,
		Category: categoryTitle, Fingerprint: cfg.Fingerprint(), Date: dateStamp(now, cfg),
		EntryIDs: report.entryIDs, EntryCount: report.Entries, FeedCount: len(book.Sections),
		Minutes: book.TotalMinutes, GeneratedAt: now.UTC(), Pieces: report.Pieces,
		Format: epubCacheFormat,
	}
	if err := b.writeCache(canonical, data, meta); err != nil {
		// A cache failure must not lose a good digest.
		report.addNote("The EPUB cache could not be written.")
	}
	b.recordState(meta)
	b.logBuild(cfg, meta, report)
	result := &EPUBResult{
		Data: data, Filename: filename, Title: book.Title, ItemID: canonical,
		ItemType: kind, EntryIDs: report.entryIDs,
	}
	if markOnDownload {
		b.applyOnDownload(ctx, api, cfg, meta, result)
	}
	return result, nil
}

func (b *Builder) readCache(itemID, kind string, cfg config.Config, now time.Time) (cacheMeta, []byte, bool) {
	meta, ok := b.cacheMeta(itemID, kind, cfg, now)
	if !ok {
		return meta, nil, false
	}
	data, ok := b.Cache.GetBytes("epub", itemID, ".epub", 0)
	if !ok || len(data) == 0 {
		return meta, nil, false
	}
	return meta, data, true
}

func (b *Builder) cacheMeta(itemID, kind string, cfg config.Config, now time.Time) (cacheMeta, bool) {
	var meta cacheMeta
	if !b.Cache.GetJSON("epub-meta", itemID, 0, &meta) {
		return meta, false
	}
	if meta.Fingerprint != cfg.Fingerprint() || meta.ItemID != itemID || meta.ItemType != kind || meta.Format != epubCacheFormat {
		return meta, false
	}
	if kind == "digest" {
		if meta.Date != dateStamp(now, cfg) {
			return meta, false
		}
	} else if now.Sub(meta.GeneratedAt) > 24*time.Hour {
		return meta, false
	}
	if !b.Cache.HasBytes("epub", itemID, ".epub") {
		return meta, false
	}
	return meta, true
}

// cachedDigestMeta returns the EPUB snapshot a catalog row must describe.
func (b *Builder) cachedDigestMeta(itemID string, cfg config.Config, now time.Time) (cacheMeta, bool) {
	return b.cacheMeta(itemID, "digest", cfg, now)
}

func (b *Builder) writeCache(itemID string, data []byte, meta cacheMeta) error {
	if err := b.Cache.PutBytes("epub", itemID, ".epub", data); err != nil {
		return err
	}
	return b.Cache.PutJSON("epub-meta", itemID, meta)
}

func (b *Builder) ensureState(meta cacheMeta) {
	if meta.ItemType != "digest" {
		return
	}
	if _, ok := b.State.Digest(meta.ItemID); ok {
		return
	}
	b.recordState(meta)
}

func (b *Builder) recordState(meta cacheMeta) {
	if meta.ItemType != "digest" {
		return
	}
	_ = b.State.PutDigest(state.Digest{
		ID: meta.ItemID, Type: "digest", Title: meta.Title, Filename: meta.Filename,
		EntryIDs: meta.EntryIDs, CreatedAt: meta.GeneratedAt, Fingerprint: meta.Fingerprint,
	})
}

func (b *Builder) buildBook(ctx context.Context, api miniflux.API, cfg config.Config, kind string, id int64, canonical string, now time.Time, report *Report) (*model.Book, string, error) {
	var entries []miniflux.Entry
	var title, categoryTitle string
	switch kind {
	case "digest":
		if canonical == "today" {
			es, err := b.TodayEntries(ctx, api, cfg, now)
			if err != nil {
				return nil, "", err
			}
			if len(es) == 0 {
				return nil, "", ErrNoContent
			}
			entries = es
			title = "Today's Digest"
		} else {
			name, err := b.ResolveCategoryTitle(ctx, api, cfg, id)
			if err != nil {
				return nil, "", err
			}
			if name == "" {
				name = "Category"
			}
			es, err := b.CategoryEntries(ctx, api, cfg, id, now)
			if err != nil {
				return nil, "", err
			}
			if len(es) == 0 {
				return nil, "", ErrNoContent
			}
			entries = es
			categoryTitle = name
			title = name + " Digest"
		}
	case "entry":
		e, err := api.Entry(ctx, id)
		if err != nil {
			return nil, "", err
		}
		entries = []miniflux.Entry{e}
		title = strings.TrimSpace(e.Title)
		if title == "" {
			title = "Article"
		}
	default:
		return nil, "", ErrUnknownItem
	}

	book := &model.Book{
		Title: title, Language: "en", Date: now.In(cfg.Location()), GeneratedAt: now.UTC(),
		ItemType: kind, ItemID: canonical, Sections: []model.Section{},
	}
	if kind == "digest" {
		book.Title = bookTitleFor(canonical, categoryTitle)
		book.MetadataTitle = digestRowTitle(canonical, categoryTitle, cfg, now)
		book.Creator = "Miniflux"
	} else {
		e := entries[0]
		book.MetadataTitle = entryRowTitle(e.Title)
		book.Creator = entryCreator(e)
	}

	sectionIndex := map[string]int{}
	totalMinutes := 0
	includedIDs := make([]int64, 0, len(entries))
	for _, entry := range entries {
		if report.Pieces >= maxTotalPieces {
			report.addNote(fmt.Sprintf("Stopped at %d chapters to keep the EPUB manageable.", maxTotalPieces))
			break
		}
		item := b.buildItem(ctx, api, cfg, entry, report)
		if len(item.Pieces) == 0 {
			continue
		}
		feed := strings.TrimSpace(entry.FeedTitle)
		if feed == "" {
			feed = "Miniflux"
		}
		idx, ok := sectionIndex[feed]
		if !ok {
			idx = len(book.Sections)
			sectionIndex[feed] = idx
			book.Sections = append(book.Sections, model.Section{Title: feed})
		}
		book.Sections[idx].Items = append(book.Sections[idx].Items, item)
		for _, p := range item.Pieces {
			totalMinutes += p.ReadingMinutes
		}
		includedIDs = append(includedIDs, entry.ID)
		report.Entries++
	}
	if len(book.Sections) == 0 {
		return nil, "", ErrNoContent
	}
	report.entryIDs = includedIDs
	sort.SliceStable(book.Sections, func(i, j int) bool {
		return strings.ToLower(book.Sections[i].Title) < strings.ToLower(book.Sections[j].Title)
	})
	if totalMinutes < 1 {
		totalMinutes = 1
	}
	book.TotalMinutes = totalMinutes
	count := 0
	for _, s := range book.Sections {
		for _, it := range s.Items {
			count += len(it.Pieces)
		}
	}
	dateLine := now.In(cfg.Location()).Format("Monday, January 2, 2006")
	book.Subtitle = fmt.Sprintf("%s · %d %s · %d min read", dateLine, count, plural(count, "article", "articles"), totalMinutes)
	if report.SkippedLinks > 0 {
		book.Note = fmt.Sprintf("%d %s could not be fetched. %s included as %s with the original link.",
			report.SkippedLinks, plural(report.SkippedLinks, "link", "links"), plural(report.SkippedLinks, "It is", "They are"),
			plural(report.SkippedLinks, "a short note", "short notes"))
	}
	report.Pieces = count
	return book, categoryTitle, nil
}

func (b *Builder) buildItem(ctx context.Context, api miniflux.API, cfg config.Config, entry miniflux.Entry, report *Report) model.Item {
	settings := cfg.FeedSettings(entry.FeedID)
	working := entry
	if settings.FullContent && needsFullContent(entry.Content) {
		if refreshed, err := api.RefreshContent(ctx, entry.ID); err != nil {
			report.addNote("Full content could not be fetched for " + shorten(entry.Title, 40) + ".")
		} else if strings.TrimSpace(refreshed.Content) != "" {
			working = refreshed
			report.FullContent++
		}
	}
	item := model.Item{
		Title:  working.Title,
		Author: working.Author,
		URL:    working.URL,
	}
	if item.Title == "" {
		item.Title = "Untitled"
	}
	baseURL := working.URL
	if baseURL == "" {
		baseURL = working.FeedSiteURL
	}
	if settings.Expand {
		links := extract.ExtractLinks(working.Content, baseURL)
		if len(links) > 0 {
			item.Expanded = true
			report.Expanded++
			room := maxTotalPieces - report.Pieces
			if room <= 0 {
				report.addNote(fmt.Sprintf("Stopped at %d chapters to keep the EPUB manageable.", maxTotalPieces))
				return item
			}
			if len(links) > room {
				links = links[:room]
				report.addNote(fmt.Sprintf("Stopped at %d chapters to keep the EPUB manageable.", maxTotalPieces))
			}
			pieces := make([]model.Piece, len(links))
			locals := make([]*Report, len(links))
			var wg sync.WaitGroup
			workers := make(chan struct{}, expandWorkers)
			for i := range links {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					workers <- struct{}{}
					defer func() { <-workers }()
					local := &Report{Notes: []string{}}
					pieces[i] = b.linkPiece(ctx, cfg, links[i], local)
					locals[i] = local
				}(i)
			}
			wg.Wait()
			for i := range pieces {
				item.Pieces = append(item.Pieces, pieces[i])
				report.Pieces++
				if pieces[i].Placeholder == "" {
					report.ExpandedLinks++
				}
				if local := locals[i]; local != nil {
					report.SkippedLinks += local.SkippedLinks
					report.Images += local.Images
					for _, note := range local.Notes {
						report.addNote(note)
					}
				}
			}
			return item
		}
	}
	piece := b.entryPiece(ctx, cfg, working, baseURL, report)
	item.Pieces = append(item.Pieces, piece)
	report.Pieces++
	return item
}

func (b *Builder) entryPiece(ctx context.Context, cfg config.Config, entry miniflux.Entry, baseURL string, report *Report) model.Piece {
	title := strings.TrimSpace(entry.Title)
	if title == "" {
		title = "Untitled"
	}
	byline := strings.TrimSpace(entry.Author)
	if strings.EqualFold(byline, strings.TrimSpace(entry.FeedTitle)) {
		byline = ""
	}
	piece := model.Piece{
		Title: title, Byline: byline, SiteName: entry.FeedTitle,
		URL: entry.URL,
	}
	content := strings.TrimSpace(entry.Content)
	if content == "" {
		piece.Placeholder = "Miniflux stored no article text for this entry."
		piece.ReadingMinutes = 1
		return piece
	}
	clean, images, err := b.cleanArticle(ctx, cfg, content, baseURL, title, report)
	if err != nil || strings.TrimSpace(clean) == "" {
		piece.Placeholder = "The article text could not be prepared."
		piece.ReadingMinutes = 1
		return piece
	}
	piece.HTML = clean
	piece.Images = images
	piece.Text = extract.PlainText(clean)
	piece.ReadingMinutes = entry.ReadingTime
	if piece.ReadingMinutes < 1 {
		piece.ReadingMinutes = extract.ReadingMinutes(piece.Text)
	}
	return piece
}

func (b *Builder) linkPiece(ctx context.Context, cfg config.Config, link extract.Link, report *Report) model.Piece {
	piece := model.Piece{Title: link.Title, URL: link.URL, ReadingMinutes: 1}
	article, err := b.Fetcher.Article(ctx, link.URL)
	if err != nil {
		reason := extract.ReasonOf(err)
		piece.Placeholder = reason
		report.SkippedLinks++
		report.addNote(shorten(link.Title, 34) + ": " + reason)
		return piece
	}
	baseURL := article.FinalURL
	if baseURL == "" {
		baseURL = link.URL
	}
	clean, images, err := b.cleanArticle(ctx, cfg, article.HTML, baseURL, article.Title, report)
	if err != nil || strings.TrimSpace(clean) == "" {
		piece.Placeholder = "The article text could not be prepared."
		report.SkippedLinks++
		return piece
	}
	title := strings.TrimSpace(article.Title)
	if title == "" {
		title = link.Title
	}
	piece.Title = title
	piece.Byline = article.Byline
	piece.SiteName = article.SiteName
	piece.URL = baseURL
	piece.HTML = clean
	piece.Images = images
	piece.Text = extract.PlainText(clean)
	piece.ReadingMinutes = extract.ReadingMinutes(piece.Text)
	return piece
}

func (b *Builder) cleanArticle(ctx context.Context, cfg config.Config, fragment, baseURL, title string, report *Report) (string, []model.Image, error) {
	withImages, images, err := b.Fetcher.InlineImages(ctx, fragment, baseURL, cfg.Digest.IncludeImages)
	if err != nil {
		withImages = fragment
		images = nil
	}
	clean, _, err := extract.Sanitize(withImages, baseURL, title)
	if err != nil {
		return "", nil, err
	}
	report.Images += len(images)
	return clean, images, nil
}

func needsFullContent(content string) bool {
	text := extract.PlainText(content)
	return len([]rune(text)) < 400
}

func (b *Builder) logBuild(cfg config.Config, meta cacheMeta, report *Report) {
	title := "Built " + shorten(meta.Title, 40)
	if meta.ItemType == "entry" {
		title = "Built article EPUB"
	}
	detail := fmt.Sprintf("%d %s · %d %s · %d chapters · %s",
		report.Entries, plural(report.Entries, "entry", "entries"),
		report.ExpandedLinks, plural(report.ExpandedLinks, "link", "links"),
		report.Pieces, report.Duration.Round(time.Millisecond))
	notes := append([]string{}, report.Notes...)
	_ = b.State.AddEvent(state.Event{
		ID: fmt.Sprintf("build-%d", time.Now().UnixNano()), Time: time.Now(),
		Kind: "build", Title: title, Detail: detail, ItemID: meta.ItemID,
		Entries: report.Entries, Expanded: report.Expanded, Links: report.ExpandedLinks,
		Chapters: report.Pieces, Skipped: report.SkippedLinks,
		Images: report.Images, Duration: report.Duration.Milliseconds(), Notes: notes,
	})
	if report.FullContent > 0 {
		_ = b.State.AddEvent(state.Event{
			ID: fmt.Sprintf("scrape-%d", time.Now().UnixNano()), Time: time.Now(),
			Kind: "sync", Title: "Fetched full content", ItemID: meta.ItemID,
			Detail:  fmt.Sprintf("%d summary-only %s scraped by Miniflux.", report.FullContent, plural(report.FullContent, "entry", "entries")),
			Entries: report.FullContent,
		})
	}
}

func (b *Builder) logError(cfg config.Config, itemID, title string, err error) {
	_ = b.State.AddEvent(state.Event{
		ID: fmt.Sprintf("error-%d", time.Now().UnixNano()), Time: time.Now(),
		Kind: "error", Title: title, Detail: err.Error(), ItemID: itemID,
	})
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func (b *Builder) applyOnDownload(ctx context.Context, api miniflux.API, cfg config.Config, meta cacheMeta, result *EPUBResult) {
	if cfg.MarkReadMode() != config.MarkReadOnDownload || len(meta.EntryIDs) == 0 {
		return
	}
	if rec, ok := b.State.Digest(meta.ItemID); ok && !rec.MarkedAt.IsZero() {
		return
	}
	if err := api.MarkRead(ctx, meta.EntryIDs); err != nil {
		_ = b.State.AddEvent(state.Event{
			ID: fmt.Sprintf("mark-error-%d", time.Now().UnixNano()), Time: time.Now(),
			Kind: "error", Title: "Mark read on download failed", Detail: err.Error(), ItemID: meta.ItemID,
		})
		return
	}
	for _, id := range meta.EntryIDs {
		if meta.ItemType == "entry" {
			_ = b.State.PutDigest(state.Digest{
				ID: meta.ItemID, Type: "entry", Title: meta.Title, EntryIDs: []int64{id},
				CreatedAt: time.Now().UTC(), MarkedAt: time.Now().UTC(),
			})
			break
		}
	}
	b.State.SetMarked(meta.ItemID, time.Now())
	result.Marked = len(meta.EntryIDs)
	_ = b.State.AddEvent(state.Event{
		ID: fmt.Sprintf("mark-%d", time.Now().UnixNano()), Time: time.Now(),
		Kind: "mark-read", Title: fmt.Sprintf("Marked %d %s read", len(meta.EntryIDs), plural(len(meta.EntryIDs), "article", "articles")),
		Detail: meta.Title, ItemID: meta.ItemID, Source: "Download",
		Entries: len(meta.EntryIDs),
	})
}

// Report tracks a single build.
type Report struct {
	Entries       int           `json:"entries"`
	Pieces        int           `json:"pieces"`
	Expanded      int           `json:"expanded"`
	ExpandedLinks int           `json:"expanded_links"`
	SkippedLinks  int           `json:"skipped_links"`
	FullContent   int           `json:"full_content"`
	Images        int           `json:"images"`
	Duration      time.Duration `json:"duration"`
	Notes         []string      `json:"notes"`
	entryIDs      []int64
}

func (r *Report) addNote(note string) {
	if len(r.Notes) >= 8 {
		return
	}
	r.Notes = append(r.Notes, note)
}

func bookTitleFor(itemID, categoryTitle string) string {
	if itemID == "today" {
		return "Today's Digest"
	}
	if categoryTitle != "" {
		return categoryTitle + " Digest"
	}
	return "Miniflux Digest"
}
