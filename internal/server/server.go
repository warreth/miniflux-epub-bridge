// Package server serves the device API, OPDS and the embedded web UI.
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/digest"
	"github.com/warreth/miniflux-epub-bridge/internal/extract"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
	"github.com/warreth/miniflux-epub-bridge/internal/state"
	"github.com/warreth/miniflux-epub-bridge/internal/web"
)

const sessionCookie = "meb_session"

// Options configures a Server.
type Options struct {
	DataDir string
	Version string
	Logger  *slog.Logger
	Now     func() time.Time
	// API is an optional Miniflux client factory for tests.
	API func(config.Config) miniflux.API
}

// Server is the HTTP application.
type Server struct {
	DataDir string
	Version string
	State   *state.Store
	Cache   *extract.Cache
	Builder *digest.Builder

	log        *slog.Logger
	now        func() time.Time
	apiFactory func(config.Config) miniflux.API
	templates  map[string]*templateSet
	sessions   *sessionStore
	limiter    *limiter
	cfgMu      sync.Mutex
	cfg        *config.Manager
	configured bool
	static     http.Handler
	lastPregen time.Time

	statusMu    sync.Mutex
	statusCount int
	statusAt    time.Time
	statusKnown bool
	statusErr   bool
}

// New opens storage and prepares handlers. A missing config.json is allowed.
func New(opts Options) (*Server, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return nil, err
	}
	cache, err := extract.NewCache(filepath.Join(opts.DataDir, "cache"))
	if err != nil {
		return nil, err
	}
	st, err := state.Open(opts.DataDir)
	if err != nil {
		return nil, err
	}
	builder := digest.New(cache, extract.NewFetcher(cache), st)
	builder.Now = opts.Now
	s := &Server{
		DataDir:    opts.DataDir,
		Version:    opts.Version,
		State:      st,
		Cache:      cache,
		Builder:    builder,
		log:        opts.Logger,
		now:        opts.Now,
		apiFactory: opts.API,
		sessions:   newSessionStore(),
		limiter:    newLimiter(12, 5*time.Minute),
	}
	if config.Exists(opts.DataDir) {
		m, err := config.OpenManager(opts.DataDir)
		if err != nil {
			return nil, err
		}
		s.cfg = m
		s.configured = true
	}
	s.templates, err = loadTemplates()
	if err != nil {
		return nil, err
	}
	staticFS, err := fs.Sub(web.FS, ".")
	if err != nil {
		return nil, err
	}
	s.static = http.FileServer(http.FS(staticFS))
	return s, nil
}

// Handler returns the full HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetup)
	mux.HandleFunc("POST /setup/test", s.handleSetupTest)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", s.handleLogout)

	mux.HandleFunc("GET /", s.web(s.handleConnectionPage))
	mux.HandleFunc("GET /connection", s.redirect("/"))
	mux.HandleFunc("POST /connection", s.webPOST(s.handleConnectionSave))
	mux.HandleFunc("POST /connection/test", s.webPOST(s.handleConnectionTest))
	mux.HandleFunc("POST /connection/token", s.webPOST(s.handleTokenRegenerate))
	mux.HandleFunc("POST /connection/token/remove", s.webPOST(s.handleTokenRemove))
	mux.HandleFunc("POST /connection/access", s.webPOST(s.handleAccessSave))
	mux.HandleFunc("GET /feeds", s.web(s.handleFeedsPage))
	mux.HandleFunc("POST /feeds", s.webPOST(s.handleFeedsSave))
	mux.HandleFunc("GET /settings", s.web(s.handleSettingsPage))
	mux.HandleFunc("POST /settings", s.webPOST(s.handleSettingsSave))
	mux.HandleFunc("POST /generate", s.webPOST(s.handleGenerate))
	mux.HandleFunc("GET /activity", s.web(s.handleActivityPage))
	mux.HandleFunc("POST /activity/clear", s.webPOST(s.handleActivityClear))

	mux.Handle("GET /api/health", s.device(http.HandlerFunc(s.handleHealth)))
	mux.Handle("GET /api/lists", s.device(http.HandlerFunc(s.handleLists)))
	mux.Handle("GET /api/catalog", s.device(http.HandlerFunc(s.handleCatalog)))
	mux.Handle("POST /api/mark-read", s.device(http.HandlerFunc(s.handleMarkRead)))
	mux.Handle("GET /api/epub/{file}", s.device(http.HandlerFunc(s.handleEPUBFile)))
	mux.Handle("GET /api/epub/category/{id}", s.device(http.HandlerFunc(s.handleEPUBCategoryAlias)))
	mux.Handle("GET /api/epub/entry/{id}", s.device(http.HandlerFunc(s.handleEPUBEntryAlias)))
	mux.Handle("GET /opds", s.device(http.HandlerFunc(s.handleOPDS)))
	mux.Handle("GET /opds/", s.device(http.HandlerFunc(s.handleOPDS)))

	mux.Handle("GET /static/", http.HandlerFunc(s.handleStatic))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })

	return s.middleware(mux)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if strings.HasSuffix(r.URL.Path, ".css") {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	}
	s.static.ServeHTTP(w, r)
}

// current returns a config snapshot, checking for a config file created elsewhere.
func (s *Server) current() (config.Config, bool) {
	s.cfgMu.Lock()
	if !s.configured && config.Exists(s.DataDir) {
		if m, err := config.OpenManager(s.DataDir); err == nil {
			s.cfg = m
			s.configured = true
		}
	}
	m := s.cfg
	ok := s.configured && m != nil
	s.cfgMu.Unlock()
	if !ok {
		return config.Config{}, false
	}
	return m.Get(), true
}

func (s *Server) manager() *config.Manager {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.cfg
}

func (s *Server) setManager(m *config.Manager) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.cfg = m
	s.configured = true
}

func (s *Server) apiFor(cfg config.Config) miniflux.API {
	if s.apiFactory != nil {
		return s.apiFactory(cfg)
	}
	return miniflux.New(cfg.Miniflux.URL, cfg.Miniflux.APIKey)
}

func (s *Server) apiForEndpoint(endpoint, key string) miniflux.API {
	if s.apiFactory != nil {
		return s.apiFactory(config.Config{Miniflux: config.Miniflux{URL: endpoint, APIKey: key}})
	}
	return miniflux.New(endpoint, key)
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if v := recover(); v != nil {
				s.log.Error("panic serving request", "path", r.URL.Path, "panic", v)
				if !rec.wrote {
					writeJSON(rec, http.StatusInternalServerError, map[string]string{"error": "internal error"})
				}
			}
			if !strings.HasPrefix(r.URL.Path, "/static/") {
				s.log.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
					"bytes", rec.bytes, "duration", time.Since(started).Round(time.Millisecond))
			}
		}()
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Chrome serializes the Origin header as "null" for form posts when the
		// referrer policy is no-referrer, so keep same-origin referrers.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(rec, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.wrote {
		return
	}
	r.status = status
	r.wrote = true
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wrote {
		r.status = http.StatusOK
		r.wrote = true
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// device enforces the bridge token on /api and /opds routes.
func (s *Server) device(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg, ok := s.current()
		if !ok {
			s.deviceError(w, r, http.StatusServiceUnavailable, "bridge is not configured yet")
			return
		}
		if cfg.Bridge.Token != "" && !tokenMatches(r, cfg.Bridge.Token) {
			s.deviceError(w, r, http.StatusUnauthorized, "invalid bridge token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func tokenMatches(r *http.Request, want string) bool {
	got := r.Header.Get("X-Bridge-Token")
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	if got == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (s *Server) deviceError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintln(w, msg)
}

func parseWebForm(r *http.Request, maxMemory int64) error {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		return r.ParseMultipartForm(maxMemory)
	}
	return r.ParseForm()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) web(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg, ok := s.current()
		if !ok {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		if !cfg.Access.LoginDisabled && !s.authed(r) {
			next := url.QueryEscape(r.URL.RequestURI())
			http.Redirect(w, r, "/login?next="+next, http.StatusSeeOther)
			return
		}
		h(w, r)
	}
}

func (s *Server) webPOST(h http.HandlerFunc) http.HandlerFunc {
	return s.web(func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(w, "cross-origin form submission blocked", http.StatusForbidden)
			return
		}
		h(w, r)
	})
}

func sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	originHostname, originPort, ok := splitOriginHostPort(u.Host)
	if !ok || originHostname == "" {
		return false
	}
	originEffectivePort, ok := effectivePort(u.Scheme, originPort)
	if !ok {
		return false
	}
	hostScheme := externalScheme(r)
	forwardedScheme := hostScheme
	if _, known := requestScheme(r); !known {
		// No TLS or valid X-Forwarded-Proto signal. A proxy that omits
		// X-Forwarded-Proto still forwards the external host, so fall back
		// to the Origin scheme for that candidate's implied port.
		forwardedScheme = strings.ToLower(u.Scheme)
	}
	if originHostMatches(originHostname, originEffectivePort, hostScheme, r.Host) {
		return true
	}
	// externalHost trusts X-Forwarded-Host, as externalURL already does.
	// Callers must only expose the server behind a proxy that sets or
	// strips that header.
	if forwarded := externalHost(r); forwarded != "" && !strings.EqualFold(forwarded, r.Host) {
		return originHostMatches(originHostname, originEffectivePort, forwardedScheme, forwarded)
	}
	return false
}

func originHostMatches(originHostname, originEffectivePort, candidateScheme, candidate string) bool {
	candidateHostname, candidatePort, ok := splitOriginHostPort(candidate)
	if !ok || candidateHostname == "" {
		return false
	}
	candidateEffectivePort, ok := effectivePort(candidateScheme, candidatePort)
	if !ok {
		return false
	}
	return strings.EqualFold(candidateHostname, originHostname) && candidateEffectivePort == originEffectivePort
}

func splitOriginHostPort(host string) (string, string, bool) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", "", false
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		return h, p, true
	}
	h := host
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if h == "" {
		return "", "", false
	}
	return h, "", true
}

func effectivePort(scheme, port string) (string, bool) {
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return "", false
		}
		return strconv.Itoa(n), true
	}
	switch strings.ToLower(scheme) {
	case "http":
		return "80", true
	case "https":
		return "443", true
	default:
		return "", true
	}
}

func (s *Server) redirect(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
}

func (s *Server) authed(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	return s.sessions.Valid(c.Value)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	token, err := s.sessions.Create()
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   externalScheme(r) == "https",
		MaxAge:   30 * 24 * 60 * 60,
	})
}

func (s *Server) externalURL(r *http.Request) string {
	return externalScheme(r) + "://" + externalHost(r)
}

func requestScheme(r *http.Request) (string, bool) {
	if r.TLS != nil {
		return "https", true
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.Index(proto, ","); i >= 0 {
		proto = proto[:i]
	}
	proto = strings.TrimSpace(strings.ToLower(proto))
	if proto == "https" || proto == "http" {
		return proto, true
	}
	return "", false
}

func externalScheme(r *http.Request) string {
	if scheme, ok := requestScheme(r); ok {
		return scheme
	}
	return "http"
}

func externalHost(r *http.Request) string {
	if host := r.Header.Get("X-Forwarded-Host"); host != "" {
		if i := strings.Index(host, ","); i >= 0 {
			host = host[:i]
		}
		host = strings.TrimSpace(host)
		if host != "" {
			return host
		}
	}
	return r.Host
}

// statusSnapshot returns the header status pill text/tone, refreshing the
// cached unread count at most every 30 seconds so page loads stay fast.
func (s *Server) statusSnapshot(r *http.Request, cfg config.Config) (string, string) {
	s.statusMu.Lock()
	known, errFlag, count, at := s.statusKnown, s.statusErr, s.statusCount, s.statusAt
	s.statusMu.Unlock()
	if !known || time.Since(at) > 30*time.Second {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		n, err := s.apiFor(cfg).UnreadCount(ctx)
		cancel()
		s.statusMu.Lock()
		s.statusKnown = true
		s.statusAt = time.Now()
		if err != nil {
			s.statusErr = true
		} else {
			s.statusErr = false
			s.statusCount = n
			count = n
		}
		errFlag = s.statusErr
		known = true
		s.statusMu.Unlock()
	}
	if errFlag && !known {
		return "Miniflux unreachable", "error"
	}
	if errFlag {
		return "Miniflux unreachable", "error"
	}
	return fmt.Sprintf("Connected · %d unread", count), "ok"
}

// minifluxError maps upstream errors to a device-safe message.
func minifluxError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, digest.ErrUnknownItem) || errors.Is(err, digest.ErrUnknownList) {
		return err.Error()
	}
	return "Miniflux request failed: " + err.Error()
}

// sessionStore is a small in-memory login session table.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: map[string]time.Time{}}
}

func (s *sessionStore) Create() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, exp := range s.sessions {
		if now.After(exp) {
			delete(s.sessions, k)
		}
	}
	s.sessions[token] = now.Add(30 * 24 * time.Hour)
	return token, nil
}

func (s *sessionStore) Valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[token]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.sessions, token)
		return false
	}
	return true
}

func (s *sessionStore) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

type limiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	max      int
	window   time.Duration
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{attempts: map[string][]time.Time{}, max: max, window: window}
}

func (l *limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-l.window)
	old := l.attempts[key]
	kept := old[:0]
	for _, t := range old {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	l.attempts[key] = kept
	if len(kept) >= l.max {
		return false
	}
	l.attempts[key] = append(l.attempts[key], now)
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
