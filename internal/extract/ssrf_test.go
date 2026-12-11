package extract

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func portOf(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Port()
}

func TestBlockedIPTable(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "::ffff:127.0.0.1", "::ffff:7f00:1",
		"10.0.0.1", "172.16.0.1", "172.31.255.1", "192.168.1.1",
		"100.64.0.1", "169.254.169.254", "169.254.0.1",
		"0.0.0.0", "::", "224.0.0.1", "255.255.255.255",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "198.18.0.1",
		"fd00:ec2::254", "fc00::1", "fe80::1", "ff02::1",
		"2001:db8::1", "64:ff9b::a9fe:a9fe", // NAT64 embedding 169.254.169.254
		"64:ff9b::7f00:1", // NAT64 embedding 127.0.0.1
		"2002:7f00:1::1",  // 6to4 embedding 127.0.0.1
	}
	for _, s := range blocked {
		if ip := net.ParseIP(s); ip == nil || !isBlockedIP(ip) {
			t.Errorf("isBlockedIP(%s) = false, want true", s)
		}
	}
	allowed := []string{
		"8.8.8.8", "1.1.1.1", "93.184.216.34", "172.15.0.1", "172.32.0.1",
		"11.0.0.1", "2606:4700:4700::1111", "2001:4860:4860::8888",
		"64:ff9b::808:808", // NAT64 embedding 8.8.8.8
	}
	for _, s := range allowed {
		if ip := net.ParseIP(s); ip == nil || isBlockedIP(ip) {
			t.Errorf("isBlockedIP(%s) = true, want false", s)
		}
	}
}

func TestProductionFetcherBlocksByDefault(t *testing.T) {
	if NewFetcher(nil).policy.allowPrivate {
		t.Fatal("NewFetcher must not allow private addresses")
	}
	if !NewTestFetcher(nil).policy.allowPrivate {
		t.Fatal("NewTestFetcher must allow private addresses for tests")
	}
}

func TestLiteralPrivateAndMetadataBlocked(t *testing.T) {
	var hits int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		io.WriteString(w, "<html><body>secret</body></html>")
	}))
	defer ts.Close()
	port := portOf(t, ts.URL)

	cases := []string{
		"http://127.0.0.1:" + port + "/",
		"http://[::1]:" + port + "/",
		"http://10.0.0.1:" + port + "/",
		"http://192.168.0.1:" + port + "/",
		"http://169.254.169.254:" + port + "/latest/meta-data/",
		"http://[fd00:ec2::254]:" + port + "/",
		"http://[fe80::1]:" + port + "/",
	}
	for _, rawURL := range cases {
		f := NewFetcher(nil)
		var dials int64
		f.policy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			atomic.AddInt64(&dials, 1)
			return nil, errors.New("unexpected dial to " + address)
		}
		_, err := f.Article(context.Background(), rawURL)
		if err == nil || !strings.Contains(ReasonOf(err), "blocked") || !errors.Is(err, errBlockedAddress) {
			t.Errorf("%s: err = %v, reason = %q; want blocked", rawURL, err, ReasonOf(err))
		}
		if atomic.LoadInt64(&dials) != 0 {
			t.Errorf("%s: dialed %d times, want 0", rawURL, dials)
		}
	}
	if got := atomic.LoadInt64(&hits); got != 0 {
		t.Errorf("loopback server hits = %d, want 0", got)
	}

	// Images go through the same dial policy.
	f := NewFetcher(nil)
	if _, err := f.ImageBytes(context.Background(), "http://169.254.169.254/latest/meta-data/"); err == nil || !strings.Contains(ReasonOf(err), "blocked") {
		t.Errorf("metadata image: err = %v, reason = %q; want blocked", err, ReasonOf(err))
	}
}

func TestHostnameResolvingToPrivateBlocked(t *testing.T) {
	cases := []struct {
		name string
		ips  []net.IP
	}{
		{"loopback", []net.IP{net.ParseIP("127.0.0.1")}},
		{"private", []net.IP{net.ParseIP("10.1.2.3")}},
		{"metadata", []net.IP{net.ParseIP("169.254.169.254")}},
		{"mixed public and private", []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("192.168.1.1")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := NewFetcher(nil)
			var dials int64
			f.policy.lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
				if host != "internal.test" {
					return nil, fmt.Errorf("unexpected lookup %q", host)
				}
				return tc.ips, nil
			}
			f.policy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
				atomic.AddInt64(&dials, 1)
				return nil, errors.New("unexpected dial to " + address)
			}
			_, err := f.Article(context.Background(), "http://internal.test:8080/article")
			if err == nil || !strings.Contains(ReasonOf(err), "blocked") {
				t.Fatalf("err = %v, reason = %q; want blocked", err, ReasonOf(err))
			}
			if dials != 0 {
				t.Fatalf("dial attempts = %d, want 0", dials)
			}
		})
	}
}

func TestRedirectToPrivateBlocked(t *testing.T) {
	var targetHits int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&targetHits, 1)
		io.WriteString(w, "secret")
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:"+portOf(t, target.URL)+"/secret", http.StatusFound)
	}))
	defer redirector.Close()

	f := NewFetcher(nil)
	var dials int64
	f.policy.lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		if host != "public.example" {
			return nil, fmt.Errorf("unexpected lookup %q", host)
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	realDialer := &net.Dialer{}
	f.policy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		atomic.AddInt64(&dials, 1)
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		return realDialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
	}
	_, err := f.Article(context.Background(), "http://public.example:"+portOf(t, redirector.URL)+"/redir")
	if err == nil || !strings.Contains(ReasonOf(err), "blocked") {
		t.Fatalf("err = %v, reason = %q; want blocked", err, ReasonOf(err))
	}
	if got := atomic.LoadInt64(&targetHits); got != 0 {
		t.Fatalf("redirect target hits = %d, want 0", got)
	}
	if got := atomic.LoadInt64(&dials); got != 1 {
		t.Fatalf("dial attempts = %d, want 1 (first hop only)", got)
	}
}

func TestDialContextPinsValidatedIP(t *testing.T) {
	p := defaultDialPolicy(false)
	lookups := 0
	p.lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		lookups++
		if host != "example.test" {
			return nil, fmt.Errorf("unexpected lookup %q", host)
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	var dialed string
	p.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		dialed = address
		return nil, errors.New("stop here")
	}
	_, err := p.dialContext(context.Background(), "tcp", "example.test:443")
	if err == nil {
		t.Fatal("expected dial error")
	}
	if dialed != "93.184.216.34:443" {
		t.Fatalf("dialed = %q, want pinned IP 93.184.216.34:443", dialed)
	}
	if lookups != 1 {
		t.Fatalf("lookups = %d, want 1", lookups)
	}
}

// A public hostname resolved (here, by a fake resolver) to a public IP and
// pinned to the local test server must still fetch successfully.
func TestPublicHostnameViaPinnedIP(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<html><head><title>Pinned Article</title></head><body><article>
<h1>Pinned Article</h1>
<p>This is a long first paragraph with enough words for readability to pick the article up. It talks about e-ink displays, feeds and reading.</p>
<p>Second paragraph adds more detail so the extraction threshold is met and the text content is useful for reading time.</p>
</article></body></html>`)
	}))
	defer ts.Close()

	f := NewFetcher(nil)
	f.policy.lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	realDialer := &net.Dialer{Timeout: 5 * time.Second}
	f.policy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		return realDialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	article, err := f.Article(ctx, "http://public.example:"+portOf(t, ts.URL)+"/page")
	if err != nil {
		t.Fatalf("article via pinned public IP: %v", err)
	}
	if article.Title != "Pinned Article" {
		t.Fatalf("title = %q", article.Title)
	}
}
