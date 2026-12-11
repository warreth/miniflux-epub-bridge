// Package miniflux exposes the small part of the Miniflux API the bridge needs.
package miniflux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"miniflux.app/v2/client"
)

// Entry is a normalized Miniflux entry.
type Entry struct {
	ID            int64
	Title         string
	URL           string
	Content       string
	Author        string
	Language      string
	PublishedAt   time.Time
	FeedID        int64
	FeedTitle     string
	FeedSiteURL   string
	CategoryID    int64
	CategoryTitle string
	Starred       bool
	ReadingTime   int
}

// Category is a Miniflux category.
type Category struct {
	ID    int64
	Title string
}

// Feed is a Miniflux subscription.
type Feed struct {
	ID            int64
	Title         string
	SiteURL       string
	CategoryID    int64
	CategoryTitle string
	ParsingError  string
}

// EntryQuery selects entries from Miniflux.
type EntryQuery struct {
	Status     string
	Starred    bool
	CategoryID int64
	Search     string
	After      time.Time
	Limit      int
	Offset     int
}

// API is the subset of Miniflux used by the bridge, kept small for tests.
type API interface {
	Ping(ctx context.Context) error
	Categories(ctx context.Context) ([]Category, error)
	Feeds(ctx context.Context) ([]Feed, error)
	Entries(ctx context.Context, q EntryQuery) ([]Entry, int, error)
	Entry(ctx context.Context, id int64) (Entry, error)
	RefreshContent(ctx context.Context, id int64) (Entry, error)
	MarkRead(ctx context.Context, ids []int64) error
	UnreadCount(ctx context.Context) (int, error)
}

// ErrNotSupported is returned when a Miniflux server lacks an endpoint.
var ErrNotSupported = errors.New("miniflux endpoint not supported")

// ErrNotFound is returned when an entry no longer exists in Miniflux.
var ErrNotFound = errors.New("miniflux entry not found")

// Client talks to a real Miniflux instance.
type Client struct {
	baseURL string
	apiKey  string
	api     *client.Client
	http    *http.Client
}

// New returns a Miniflux client. The URL must not include /v1.
func New(baseURL, apiKey string) *Client {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	httpClient := &http.Client{Timeout: 20 * time.Second}
	return &Client{
		baseURL: base,
		apiKey:  strings.TrimSpace(apiKey),
		api:     client.NewClientWithOptions(base, client.WithAPIKey(strings.TrimSpace(apiKey)), client.WithHTTPClient(httpClient)),
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

func wrapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, client.ErrNotAuthorized) {
		return fmt.Errorf("Miniflux rejected the API key: %w", err)
	}
	return err
}

// Ping checks connectivity and credentials by reading one unread entry.
func (c *Client) Ping(ctx context.Context) error {
	if c.baseURL == "" || c.apiKey == "" {
		return errors.New("Miniflux URL and API key are required")
	}
	_, err := c.api.EntriesContext(ctx, &client.Filter{Status: client.EntryStatusUnread, Limit: 1})
	return wrapErr(err)
}

// Categories lists categories.
func (c *Client) Categories(ctx context.Context) ([]Category, error) {
	cats, err := c.api.CategoriesContext(ctx)
	if err != nil {
		return nil, wrapErr(err)
	}
	out := make([]Category, 0, len(cats))
	for _, cat := range cats {
		if cat == nil {
			continue
		}
		out = append(out, Category{ID: cat.ID, Title: cat.Title})
	}
	return out, nil
}

// Feeds lists subscriptions.
func (c *Client) Feeds(ctx context.Context) ([]Feed, error) {
	feeds, err := c.api.FeedsContext(ctx)
	if err != nil {
		return nil, wrapErr(err)
	}
	out := make([]Feed, 0, len(feeds))
	for _, f := range feeds {
		if f == nil {
			continue
		}
		feed := Feed{ID: f.ID, Title: f.Title, SiteURL: f.SiteURL, ParsingError: f.ParsingErrorMsg}
		if f.Category != nil {
			feed.CategoryID = f.Category.ID
			feed.CategoryTitle = f.Category.Title
		}
		out = append(out, feed)
	}
	return out, nil
}

// Entries lists entries matching q.
func (c *Client) Entries(ctx context.Context, q EntryQuery) ([]Entry, int, error) {
	filter := &client.Filter{
		Status:     q.Status,
		CategoryID: q.CategoryID,
		Search:     q.Search,
		Limit:      q.Limit,
		Offset:     q.Offset,
		Order:      "published_at",
		Direction:  "desc",
	}
	if q.Starred {
		filter.Starred = "1"
	}
	if !q.After.IsZero() {
		filter.PublishedAfter = q.After.Unix()
	}
	rs, err := c.api.EntriesContext(ctx, filter)
	if err != nil {
		return nil, 0, wrapErr(err)
	}
	out := make([]Entry, 0, len(rs.Entries))
	for _, e := range rs.Entries {
		if e == nil {
			continue
		}
		out = append(out, normalizeEntry(e))
	}
	return out, rs.Total, nil
}

// Entry reads one entry.
func (c *Client) Entry(ctx context.Context, id int64) (Entry, error) {
	e, err := c.api.EntryContext(ctx, id)
	if err != nil {
		if errors.Is(err, client.ErrNotFound) {
			return Entry{}, ErrNotFound
		}
		return Entry{}, wrapErr(err)
	}
	return normalizeEntry(e), nil
}

// RefreshContent asks Miniflux to scrape full content, then returns the entry.
// Miniflux exposes this as GET /v1/entries/{id}/fetch-content with update_content=true.
func (c *Client) RefreshContent(ctx context.Context, id int64) (Entry, error) {
	if c.baseURL == "" || c.apiKey == "" {
		return Entry{}, errors.New("Miniflux is not configured")
	}
	url := fmt.Sprintf("%s/v1/entries/%d/fetch-content?update_content=true", c.baseURL, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Entry{}, err
	}
	req.Header.Set("X-Auth-Token", c.apiKey)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return Entry{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		switch resp.StatusCode {
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			return Entry{}, ErrNotSupported
		case http.StatusUnauthorized:
			return Entry{}, fmt.Errorf("Miniflux rejected the API key")
		default:
			return Entry{}, fmt.Errorf("Miniflux fetch-content returned HTTP %d", resp.StatusCode)
		}
	}
	var payload struct {
		Content     string `json:"content"`
		ReadingTime int    `json:"reading_time"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&payload); err != nil {
		return Entry{}, fmt.Errorf("Miniflux fetch-content returned invalid JSON: %w", err)
	}
	entry, err := c.Entry(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	if strings.TrimSpace(payload.Content) != "" {
		entry.Content = payload.Content
	}
	if payload.ReadingTime > 0 {
		entry.ReadingTime = payload.ReadingTime
	}
	return entry, nil
}

// MarkRead marks entries read.
func (c *Client) MarkRead(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	return wrapErr(c.api.UpdateEntriesContext(ctx, ids, client.EntryStatusRead))
}

// UnreadCount returns the total unread count.
func (c *Client) UnreadCount(ctx context.Context) (int, error) {
	rs, err := c.api.EntriesContext(ctx, &client.Filter{Status: client.EntryStatusUnread, Limit: 1})
	if err != nil {
		return 0, wrapErr(err)
	}
	return rs.Total, nil
}

func normalizeEntry(e *client.Entry) Entry {
	out := Entry{
		ID:          e.ID,
		Title:       strings.TrimSpace(e.Title),
		URL:         e.URL,
		Content:     e.Content,
		Author:      e.Author,
		Language:    e.Language,
		PublishedAt: e.Date,
		FeedID:      e.FeedID,
		Starred:     e.Starred,
		ReadingTime: e.ReadingTime,
	}
	if e.Feed != nil {
		out.FeedID = e.Feed.ID
		out.FeedTitle = e.Feed.Title
		out.FeedSiteURL = e.Feed.SiteURL
		if e.Feed.Category != nil {
			out.CategoryID = e.Feed.Category.ID
			out.CategoryTitle = e.Feed.Category.Title
		}
	}
	return out
}
