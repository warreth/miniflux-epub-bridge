package digest

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/extract"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
	"github.com/warreth/miniflux-epub-bridge/internal/state"
)

// Builder owns scraping caches, build serialization and digest records.
type Builder struct {
	Cache   *extract.Cache
	Fetcher *extract.Fetcher
	State   *state.Store
	Now     func() time.Time

	buildMu   sync.Mutex
	markMu    sync.Mutex
	dedupeMu  sync.Mutex
	seenEvent map[string]time.Time
}

// New wires a builder.
func New(cache *extract.Cache, fetcher *extract.Fetcher, st *state.Store) *Builder {
	return &Builder{
		Cache:     cache,
		Fetcher:   fetcher,
		State:     st,
		Now:       time.Now,
		seenEvent: map[string]time.Time{},
	}
}

func (b *Builder) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// TodayEntries selects unread entries in the configured window, limited to included feeds.
func (b *Builder) TodayEntries(ctx context.Context, api miniflux.API, cfg config.Config, now time.Time) ([]miniflux.Entry, error) {
	return b.digestEntries(ctx, api, cfg, 0, now)
}

// CategoryEntries selects one category's unread window for a digest.
func (b *Builder) CategoryEntries(ctx context.Context, api miniflux.API, cfg config.Config, categoryID int64, now time.Time) ([]miniflux.Entry, error) {
	return b.digestEntries(ctx, api, cfg, categoryID, now)
}

func (b *Builder) digestEntries(ctx context.Context, api miniflux.API, cfg config.Config, categoryID int64, now time.Time) ([]miniflux.Entry, error) {
	q := miniflux.EntryQuery{
		Status:     "unread",
		CategoryID: categoryID,
		Limit:      100,
	}
	if age := cfg.MaxAgeDuration(); age > 0 {
		q.After = now.UTC().Add(-age)
	}
	entries, _, err := api.Entries(ctx, q)
	if err != nil {
		return nil, err
	}
	max := cfg.Digest.MaxEntries
	if max <= 0 {
		max = 25
	}
	out := make([]miniflux.Entry, 0, len(entries))
	seen := map[int64]bool{}
	for _, e := range entries {
		if seen[e.ID] {
			continue
		}
		if !cfg.FeedSettings(e.FeedID).Include {
			continue
		}
		seen[e.ID] = true
		out = append(out, e)
		if len(out) >= max {
			break
		}
	}
	return out, nil
}

// ResolveCategoryTitle finds a category's name from live feeds.
func (b *Builder) ResolveCategoryTitle(ctx context.Context, api miniflux.API, cfg config.Config, id int64) (string, error) {
	views, err := b.Categories(ctx, api, cfg)
	if err != nil {
		return "", err
	}
	for _, v := range views {
		if v.ID == id {
			return v.Title, nil
		}
	}
	return "", ErrUnknownList
}

// ParseItemID maps a unified download id to a digest kind or a single entry.
func ParseItemID(raw string) (kind string, id int64, canonical string, ok bool) {
	raw = strings.TrimSpace(strings.TrimSuffix(raw, ".epub"))
	switch {
	case raw == "today" || raw == "digest":
		return "digest", 0, "today", true
	case strings.HasPrefix(raw, "category-"):
		n, err := strconv.ParseInt(strings.TrimPrefix(raw, "category-"), 10, 64)
		if err != nil || n <= 0 {
			return "", 0, "", false
		}
		return "digest", n, "category-" + strconv.FormatInt(n, 10), true
	case strings.HasPrefix(raw, "entry-"):
		n, err := strconv.ParseInt(strings.TrimPrefix(raw, "entry-"), 10, 64)
		if err != nil || n <= 0 {
			return "", 0, "", false
		}
		return "entry", n, strconv.FormatInt(n, 10), true
	default:
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			return "", 0, "", false
		}
		return "entry", n, strconv.FormatInt(n, 10), true
	}
}
