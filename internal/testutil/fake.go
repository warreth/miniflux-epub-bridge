// Package testutil provides an in-memory Miniflux API for tests.
package testutil

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
)

// Fake is a deterministic miniflux.API implementation.
type Fake struct {
	mu           sync.Mutex
	CategoryList []miniflux.Category
	FeedList     []miniflux.Feed
	EntryList    []miniflux.Entry
	Read         map[int64]bool
	Marked       [][]int64
	Refresh      func(context.Context, int64) (miniflux.Entry, error)
	PingErr      error
	FeedsErr     error
	EntriesErr   error
	EntryErr     error
	MarkErr      error
}

// NewFake returns an empty fake with a read map.
func NewFake() *Fake {
	return &Fake{Read: map[int64]bool{}}
}

func (f *Fake) Ping(ctx context.Context) error { return f.PingErr }

func (f *Fake) Categories(ctx context.Context) ([]miniflux.Category, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]miniflux.Category(nil), f.CategoryList...), nil
}

func (f *Fake) Feeds(ctx context.Context) ([]miniflux.Feed, error) {
	if f.FeedsErr != nil {
		return nil, f.FeedsErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]miniflux.Feed(nil), f.FeedList...), nil
}

func (f *Fake) Entries(ctx context.Context, q miniflux.EntryQuery) ([]miniflux.Entry, int, error) {
	if f.EntriesErr != nil {
		return nil, 0, f.EntriesErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []miniflux.Entry
	for _, e := range f.EntryList {
		if q.Status == "unread" && f.Read[e.ID] {
			continue
		}
		if q.Starred && !e.Starred {
			continue
		}
		if q.CategoryID > 0 && e.CategoryID != q.CategoryID {
			continue
		}
		if !q.After.IsZero() && e.PublishedAt.Before(q.After) {
			continue
		}
		if q.Search != "" && !containsAny(q.Search, e.Title, e.Content, e.Author, e.FeedTitle) {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PublishedAt.After(out[j].PublishedAt) })
	total := len(out)
	if q.Offset > 0 {
		if q.Offset >= len(out) {
			out = nil
		} else {
			out = out[q.Offset:]
		}
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return append([]miniflux.Entry(nil), out...), total, nil
}

func containsAny(needle string, values ...string) bool {
	needle = strings.ToLower(needle)
	for _, v := range values {
		if strings.Contains(strings.ToLower(v), needle) {
			return true
		}
	}
	return false
}

func (f *Fake) Entry(ctx context.Context, id int64) (miniflux.Entry, error) {
	if f.EntryErr != nil {
		return miniflux.Entry{}, f.EntryErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.EntryList {
		if e.ID == id {
			return e, nil
		}
	}
	return miniflux.Entry{}, errors.New("entry not found")
}

func (f *Fake) RefreshContent(ctx context.Context, id int64) (miniflux.Entry, error) {
	if f.Refresh == nil {
		return miniflux.Entry{}, errors.New("fetch-content unsupported")
	}
	e, err := f.Refresh(ctx, id)
	if err != nil {
		return miniflux.Entry{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.EntryList {
		if f.EntryList[i].ID == id {
			f.EntryList[i].Content = e.Content
			return f.EntryList[i], nil
		}
	}
	return miniflux.Entry{}, errors.New("entry not found")
}

func (f *Fake) MarkRead(ctx context.Context, ids []int64) error {
	if f.MarkErr != nil {
		return f.MarkErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Read == nil {
		f.Read = map[int64]bool{}
	}
	copied := append([]int64(nil), ids...)
	f.Marked = append(f.Marked, copied)
	for _, id := range ids {
		f.Read[id] = true
	}
	return nil
}

func (f *Fake) UnreadCount(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.EntryList {
		if !f.Read[e.ID] {
			n++
		}
	}
	return n, nil
}

// LastMarked returns the most recent MarkRead ids.
func (f *Fake) LastMarked() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.Marked) == 0 {
		return nil
	}
	return append([]int64(nil), f.Marked[len(f.Marked)-1]...)
}

// MarkReadTimes reports how many MarkRead calls were made.
func (f *Fake) MarkReadTimes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.Marked)
}

// SetRead marks entries read without recording a call.
func (f *Fake) SetRead(id int64, read bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Read[id] = read
}

// SeedDemo fills the fake with three feeds and a handful of articles.
func (f *Fake) SeedDemo(now time.Time) {
	f.CategoryList = []miniflux.Category{{ID: 1, Title: "Tech"}, {ID: 2, Title: "Science"}}
	f.FeedList = []miniflux.Feed{
		{ID: 11, Title: "Hacker News Daily", SiteURL: "https://www.daemonology.net/hn-daily/", CategoryID: 1, CategoryTitle: "Tech"},
		{ID: 12, Title: "Bubbles Weekly", SiteURL: "https://bubbles.town/weekly", CategoryID: 1, CategoryTitle: "Tech"},
		{ID: 13, Title: "Quanta Magazine", SiteURL: "https://www.quantamagazine.org", CategoryID: 2, CategoryTitle: "Science"},
	}
	f.EntryList = []miniflux.Entry{
		{
			ID: 101, Title: "Daily Hacker News for 2026-12-10", URL: "https://www.daemonology.net/hn-daily/2026-12-10.html",
			Content: `<p>The 10 highest-rated articles on Hacker News:</p><ul>
<li><a href="https://example.com/a-story">A story about distributed systems</a><br><a href="https://news.ycombinator.com/item?id=1">(comments)</a></li>
<li><a href="https://example.com/code-story">A story with code and tables</a><br><a href="https://news.ycombinator.com/item?id=2">(comments)</a></li></ul>`,
			PublishedAt: now.Add(-2 * time.Hour), FeedID: 11, FeedTitle: "Hacker News Daily", FeedSiteURL: "https://www.daemonology.net/hn-daily/", CategoryID: 1, CategoryTitle: "Tech", ReadingTime: 4,
		},
		{
			ID: 102, Title: "Bubbles Weekly, Sunday December 6, 2026", URL: "https://bubbles.town/weekly/2026-12-06",
			Content:     `<h3>Top Bubble</h3><ul><li><a href="https://example.com/family-2fa">Your family should have a shared two-factor code</a> <em>(Terence Eden)</em> · <a href="https://bubbles.town/entry/1">on Bubbles</a></li></ul>`,
			PublishedAt: now.Add(-25 * time.Hour), FeedID: 12, FeedTitle: "Bubbles Weekly", FeedSiteURL: "https://bubbles.town", CategoryID: 1, CategoryTitle: "Tech", ReadingTime: 6,
		},
		{
			ID: 103, Title: "How snow insects survive freezing", URL: "https://www.quantamagazine.org/insects/",
			Content:     `<p>A short summary about snow insects and the physics of surviving winter.</p>`,
			PublishedAt: now.Add(-3 * time.Hour), FeedID: 13, FeedTitle: "Quanta Magazine", FeedSiteURL: "https://www.quantamagazine.org", CategoryID: 2, CategoryTitle: "Science", ReadingTime: 8, Author: "Quanta Magazine",
		},
		{
			ID: 104, Title: "Starred long read", URL: "https://example.com/starred", Content: `<p>Saved for later.</p>`,
			PublishedAt: now.Add(-10 * 24 * time.Hour), FeedID: 13, FeedTitle: "Quanta Magazine", CategoryID: 2, CategoryTitle: "Science", Starred: true, ReadingTime: 9,
		},
	}
}
