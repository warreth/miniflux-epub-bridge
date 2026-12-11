// Package extract scrapes articles, expands roundup links and converts images.
package extract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	readability "codeberg.org/readeck/go-readability"
	"golang.org/x/net/html/charset"
)

const (
	maxHTMLBytes  = 5 << 20
	maxImageBytes = 10 << 20
	userAgent     = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 MinifluxBridge/0.1"
)

// FetchError explains a failed link in user-facing terms.
type FetchError struct {
	Reason string
	Status int
	Err    error
}

func (e *FetchError) Error() string {
	if e.Err != nil {
		return e.Reason + ": " + e.Err.Error()
	}
	return e.Reason
}

func (e *FetchError) Unwrap() error { return e.Err }

func fail(reason string, err error) error {
	return &FetchError{Reason: reason, Err: err}
}

// ReasonOf returns a short readable reason for a failed fetch.
func ReasonOf(err error) string {
	var fe *FetchError
	if errors.As(err, &fe) {
		return fe.Reason
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "The link timed out."
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "The link timed out."
	}
	if errors.Is(err, context.Canceled) {
		return "The fetch was cancelled."
	}
	return "The link could not be fetched."
}

// Fetcher performs bounded, cached HTTP fetches.
type Fetcher struct {
	client *http.Client
	sem    chan struct{}
	cache  *Cache
	policy *dialPolicy
}

// NewFetcher returns a fetcher with a 4-request concurrency cap. Outbound
// dials reject non-public addresses (see dialPolicy).
func NewFetcher(cache *Cache) *Fetcher {
	return newFetcher(cache, false)
}

// NewTestFetcher is like NewFetcher but allows dials to private/loopback
// addresses, so tests can use httptest servers on 127.0.0.1. It panics
// outside a test binary and is not referenced by production wiring, config,
// flags, or the UI.
func NewTestFetcher(cache *Cache) *Fetcher {
	if !testing.Testing() {
		panic("extract.NewTestFetcher must only be used in tests")
	}
	return newFetcher(cache, true)
}

func newFetcher(cache *Cache, allowPrivate bool) *Fetcher {
	policy := defaultDialPolicy(allowPrivate)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Ignore HTTP(S)_PROXY from the environment: with a proxy set, the
	// transport would dial the proxy and let it resolve the origin host,
	// bypassing the SSRF dial policy above.
	transport.Proxy = nil
	transport.DialContext = policy.dialContext
	transport.DialTLSContext = nil // TLS handshake follows DialContext, keeping the URL hostname for ServerName
	return &Fetcher{
		client: &http.Client{
			Transport: transport,
			Timeout:   8 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 8 {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
		sem:    make(chan struct{}, 4),
		cache:  cache,
		policy: policy,
	}
}

// Article is a scraped and readable web page.
type Article struct {
	URL       string    `json:"url"`
	FinalURL  string    `json:"final_url"`
	Title     string    `json:"title"`
	Byline    string    `json:"byline,omitempty"`
	SiteName  string    `json:"site_name,omitempty"`
	Language  string    `json:"language,omitempty"`
	HTML      string    `json:"html"`
	Text      string    `json:"text"`
	Excerpt   string    `json:"excerpt,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
}

type rawPage struct {
	body     []byte
	finalURL *url.URL
}

func (f *Fetcher) get(ctx context.Context, rawURL string, limit int64, wantHTML bool) (*rawPage, error) {
	select {
	case f.sem <- struct{}{}:
		defer func() { <-f.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fail("The link is not a valid URL.", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,image/avif,image/webp,image/png,image/jpeg;q=0.9,*/*;q=0.5")
	req.Header.Set("Accept-Language", "en-US,en;q=0.8")
	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, errBlockedAddress) {
			return nil, fail("The link is blocked because it points to a non-public address.", err)
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, fail("The link timed out.", err)
		}
		return nil, fail("The link could not be reached.", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		reason := fmt.Sprintf("The site returned HTTP %d.", resp.StatusCode)
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			reason = fmt.Sprintf("The site blocked the bridge (HTTP %d).", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			reason = fmt.Sprintf("The page no longer exists (HTTP %d).", resp.StatusCode)
		}
		return nil, fail(reason, fmt.Errorf("status %d", resp.StatusCode))
	}
	ct := resp.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(ct)
	if wantHTML && mediaType != "" && mediaType != "text/html" && mediaType != "application/xhtml+xml" && mediaType != "text/plain" {
		return nil, fail(fmt.Sprintf("The link is not an HTML page (%s).", mediaType), errors.New("unsupported content type"))
	}
	if !wantHTML && mediaType != "" && !strings.HasPrefix(mediaType, "image/") {
		return nil, fail(fmt.Sprintf("The image was served as %s.", mediaType), errors.New("not an image"))
	}
	var reader io.Reader = io.LimitReader(resp.Body, limit+1)
	if wantHTML && params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		if converted, err := charset.NewReader(reader, ct); err == nil {
			reader = converted
		}
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, fail("The page could not be downloaded.", err)
	}
	if int64(len(body)) > limit {
		return nil, fail("The page is too large to process.", errors.New("body over limit"))
	}
	final := resp.Request.URL
	return &rawPage{body: body, finalURL: final}, nil
}

// Article fetches a URL and extracts readable content.
func (f *Fetcher) Article(ctx context.Context, rawURL string) (*Article, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, fail("The article has no URL.", errors.New("empty url"))
	}
	if f.cache != nil {
		var cached Article
		if f.cache.GetJSON("articles", rawURL, 72*time.Hour, &cached) && cached.HTML != "" {
			return &cached, nil
		}
	}
	page, err := f.get(ctx, rawURL, maxHTMLBytes, true)
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(page.finalURL.String())
	if err != nil {
		return nil, fail("The link is not a valid URL.", err)
	}
	doc, err := readability.FromReader(bytes.NewReader(page.body), parsed)
	if err != nil {
		return nil, fail("The article text could not be extracted.", err)
	}
	article := &Article{
		URL:       rawURL,
		FinalURL:  page.finalURL.String(),
		Title:     strings.TrimSpace(doc.Title),
		Byline:    strings.TrimSpace(doc.Byline),
		SiteName:  strings.TrimSpace(doc.SiteName),
		Language:  strings.TrimSpace(doc.Language),
		HTML:      strings.TrimSpace(doc.Content),
		Text:      strings.TrimSpace(doc.TextContent),
		Excerpt:   strings.TrimSpace(doc.Excerpt),
		FetchedAt: time.Now().UTC(),
	}
	if article.Title == "" {
		article.Title = parsed.Hostname()
	}
	if article.SiteName == "" {
		article.SiteName = strings.TrimPrefix(parsed.Hostname(), "www.")
	}
	if len(strings.Fields(article.Text)) < 20 || article.HTML == "" {
		return nil, fail("No readable article text was found.", errors.New("readability found too little text"))
	}
	if f.cache != nil {
		_ = f.cache.PutJSON("articles", rawURL, article)
	}
	return article, nil
}

// ImageBytes downloads an image with the 10 MB safety limit.
func (f *Fetcher) ImageBytes(ctx context.Context, rawURL string) ([]byte, error) {
	if f.cache != nil {
		if raw, ok := f.cache.GetBytes("images", rawURL, ".src", 7*24*time.Hour); ok {
			return raw, nil
		}
	}
	page, err := f.get(ctx, rawURL, maxImageBytes, false)
	if err != nil {
		return nil, err
	}
	if f.cache != nil {
		_ = f.cache.PutBytes("images", rawURL, ".src", page.body)
	}
	return page.body, nil
}
