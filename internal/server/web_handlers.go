package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/digest"
	"github.com/warreth/miniflux-epub-bridge/internal/state"
)

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.current(); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	data := s.newPage(r, "Set up", "setup")
	data.Setup = &setupData{}
	s.render(w, "setup", data)
}

func (s *Server) handleSetupTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.current(); ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": "The bridge is already configured."})
		return
	}
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "message": "Cross-origin request blocked."})
		return
	}
	if !s.limiter.Allow("setup-test:" + clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "message": "Too many tests. Wait a few minutes."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := parseWebForm(r, 1<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": "Could not read the form."})
		return
	}
	rawURL := r.FormValue("miniflux_url")
	key := strings.TrimSpace(r.FormValue("api_key"))
	endpoint, err := normalizeMinifluxURL(rawURL)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	if key == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": "Enter a Miniflux API key first."})
		return
	}
	connected, unread, message := s.testMiniflux(r.Context(), endpoint, key, 12*time.Second)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": connected, "message": message, "unread_count": unread,
	})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.current(); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin form submission blocked", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := parseWebForm(r, 1<<20); err != nil {
		s.renderSetupError(w, r, "", false, "Could not read the form.")
		return
	}
	endpoint, urlErr := normalizeMinifluxURL(r.FormValue("miniflux_url"))
	key := strings.TrimSpace(r.FormValue("api_key"))
	localOnly := parseBool(r.FormValue("local_only"))
	password := r.FormValue("password")
	confirm := r.FormValue("password_confirm")

	fail := func(msg string) {
		s.renderSetupError(w, r, r.FormValue("miniflux_url"), localOnly, msg)
	}
	if urlErr != nil {
		fail(urlErr.Error())
		return
	}
	if key == "" {
		fail("Enter a Miniflux API key.")
		return
	}
	if !localOnly {
		if len(password) < 8 {
			fail("Choose an admin password with at least 8 characters.")
			return
		}
		if password != confirm {
			fail("The two passwords do not match.")
			return
		}
	}
	connected, _, message := s.testMiniflux(r.Context(), endpoint, key, 15*time.Second)
	if !connected {
		fail(message)
		return
	}

	cfg := config.Defaults()
	cfg.Miniflux.URL = endpoint
	cfg.Miniflux.APIKey = key
	cfg.Access.LoginDisabled = localOnly
	if !localOnly {
		hash, err := config.HashPassword(password)
		if err != nil {
			fail(err.Error())
			return
		}
		cfg.Access.PasswordHash = hash
		token, err := config.NewToken()
		if err != nil {
			fail("Could not generate a bridge token.")
			return
		}
		cfg.Bridge.Token = token
	}
	if err := config.Save(s.DataDir, cfg); err != nil {
		fail("Could not save the configuration: " + err.Error())
		return
	}
	m, err := config.OpenManager(s.DataDir)
	if err != nil {
		fail("Could not reload the configuration: " + err.Error())
		return
	}
	s.setManager(m)
	s.startSession(w, r)
	_ = s.State.AddEvent(state.Event{
		ID: fmt.Sprintf("setup-%d", time.Now().UnixNano()), Time: time.Now(),
		Kind: "sync", Title: "Bridge configured",
		Detail: "Connected to " + endpoint + ".",
	})
	s.setFlash(w, "success", "Bridge is ready. The CrossPoint setup card is on the Connection page.")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) renderSetupError(w http.ResponseWriter, r *http.Request, rawURL string, localOnly bool, msg string) {
	data := s.newPage(r, "Set up", "setup")
	data.Setup = &setupData{MinifluxURL: rawURL, LocalOnly: localOnly, Error: msg}
	s.render(w, "setup", data)
}

func (s *Server) testMiniflux(parent context.Context, endpoint, key string, timeout time.Duration) (bool, int, string) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	api := s.apiForEndpoint(endpoint, key)
	unread, err := api.UnreadCount(ctx)
	if err != nil {
		msg := strings.TrimSpace(err.Error())
		if len([]rune(msg)) > 240 {
			msg = string([]rune(msg)[:240]) + "…"
		}
		return false, 0, "Could not connect: " + msg
	}
	if unread == 1 {
		return true, unread, "Connected. 1 unread article."
	}
	return true, unread, fmt.Sprintf("Connected. %d unread articles.", unread)
}

func normalizeMinifluxURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("Enter the Miniflux URL.")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("The Miniflux URL is not valid.")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("The Miniflux URL must start with http:// or https://.")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if cfg.Access.LoginDisabled || s.authed(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	data := s.newPage(r, "Sign in", "login")
	data.Login = &loginData{Next: safeNext(r.URL.Query().Get("next"))}
	s.render(w, "login", data)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if cfg.Access.LoginDisabled {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin form submission blocked", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := parseWebForm(r, 1<<20); err != nil {
		s.renderLoginError(w, r, "/", "Could not read the form.")
		return
	}
	next := safeNext(r.FormValue("next"))
	if !s.limiter.Allow("login:" + clientIP(r)) {
		s.renderLoginError(w, r, next, "Too many attempts. Wait a few minutes, then try again.")
		return
	}
	if !config.CheckPassword(cfg.Access.PasswordHash, r.FormValue("password")) {
		s.renderLoginError(w, r, next, "That password does not match.")
		return
	}
	s.startSession(w, r)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) renderLoginError(w http.ResponseWriter, r *http.Request, next, msg string) {
	data := s.newPage(r, "Sign in", "login")
	data.Login = &loginData{Next: safeNext(next), Error: msg}
	s.render(w, "login", data)
}

func safeNext(next string) string {
	next = strings.TrimSpace(next)
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return "/"
	}
	return next
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "cross-origin form submission blocked", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.Delete(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	cfg, ok := s.current()
	if ok && cfg.Access.LoginDisabled {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) handleConnectionPage(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	data := s.newPage(r, "Connection", "connection")
	data.Active = "connection"
	data.Connection = s.connectionView(r, cfg, "", "")
	s.render(w, "connection", data)
}

func (s *Server) connectionView(r *http.Request, cfg config.Config, saveError, keyValue string) *connectionData {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	unread, err := s.apiFor(cfg).UnreadCount(ctx)
	statusText := ""
	tone := "ok"
	if err != nil {
		tone = "error"
		statusText = "Miniflux unreachable"
	} else {
		statusText = fmt.Sprintf("Connected · %d unread", unread)
	}
	bridgeURL := s.externalURL(r)
	opdsURL := bridgeURL + "/opds"
	if cfg.Bridge.Token != "" {
		opdsURL += "?token=" + url.QueryEscape(cfg.Bridge.Token)
	}
	return &connectionData{
		MinifluxURL: cfg.Miniflux.URL,
		APIKeyValue: keyValue,
		MaskedKey:   config.MaskAPIKey(cfg.Miniflux.APIKey),
		Error:       saveError, Token: cfg.Bridge.Token, TokenSet: cfg.Bridge.Token != "",
		LoginDisabled: cfg.Access.LoginDisabled, HasPassword: cfg.Access.PasswordHash != "",
		Connected: err == nil, Unread: unread, StatusText: statusText, StatusTone: tone,
		BridgeURL: bridgeURL, OPDSURL: opdsURL,
	}
}

func (s *Server) handleConnectionSave(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := parseWebForm(r, 1<<20); err != nil {
		s.renderConnectionError(w, r, cfg, "Could not read the form.")
		return
	}
	endpoint, err := normalizeMinifluxURL(r.FormValue("miniflux_url"))
	if err != nil {
		s.renderConnectionError(w, r, cfg, err.Error())
		return
	}
	key := strings.TrimSpace(r.FormValue("api_key"))
	if key == "" || strings.Contains(key, "•") {
		key = cfg.Miniflux.APIKey
	}
	if key == "" {
		s.renderConnectionError(w, r, cfg, "Enter a Miniflux API key.")
		return
	}
	m := s.manager()
	if m == nil {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if err := m.Update(func(c *config.Config) error {
		c.Miniflux.URL = endpoint
		c.Miniflux.APIKey = key
		return nil
	}); err != nil {
		s.renderConnectionError(w, r, cfg, err.Error())
		return
	}
	s.setFlash(w, "success", "Miniflux connection saved.")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) renderConnectionError(w http.ResponseWriter, r *http.Request, cfg config.Config, msg string) {
	data := s.newPage(r, "Connection", "connection")
	data.Active = "connection"
	data.Connection = s.connectionView(r, cfg, msg, "")
	s.render(w, "connection", data)
}

func (s *Server) handleConnectionTest(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "message": "The bridge is not configured."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := parseWebForm(r, 1<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": "Could not read the form."})
		return
	}
	rawURL := r.FormValue("miniflux_url")
	endpoint, err := normalizeMinifluxURL(rawURL)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	key := strings.TrimSpace(r.FormValue("api_key"))
	if key == "" || strings.Contains(key, "•") {
		key = cfg.Miniflux.APIKey
	}
	if key == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": "Enter a Miniflux API key."})
		return
	}
	connected, unread, message := s.testMiniflux(r.Context(), endpoint, key, 12*time.Second)
	writeJSON(w, http.StatusOK, map[string]any{"ok": connected, "message": message, "unread_count": unread})
}

func (s *Server) handleTokenRegenerate(w http.ResponseWriter, r *http.Request) {
	m := s.manager()
	if m == nil {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	token, err := config.NewToken()
	if err != nil {
		s.setFlash(w, "error", "Could not generate a token.")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	replacing := m.Get().Bridge.Token != ""
	if err := m.Update(func(c *config.Config) error { c.Bridge.Token = token; return nil }); err != nil {
		s.setFlash(w, "error", "Could not save the token: "+err.Error())
	} else {
		msg := "Bridge token generated. Paste it into CrossPoint."
		if replacing {
			msg = "Bridge token replaced. Update CrossPoint before the next download."
		}
		s.setFlash(w, "success", msg)
		_ = s.State.AddEvent(state.Event{
			ID: fmt.Sprintf("token-%d", time.Now().UnixNano()), Time: time.Now(),
			Kind: "sync", Title: "Bridge token replaced", Detail: "All readers must use the new token.",
		})
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleTokenRemove(w http.ResponseWriter, r *http.Request) {
	m := s.manager()
	if m == nil {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if err := m.Update(func(c *config.Config) error { c.Bridge.Token = ""; return nil }); err != nil {
		s.setFlash(w, "error", "Could not save the token: "+err.Error())
	} else {
		s.setFlash(w, "info", "Bridge token removed. The device API is now open to your network.")
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleAccessSave(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := parseWebForm(r, 1<<20); err != nil {
		s.renderConnectionError(w, r, cfg, "Could not read the form.")
		return
	}
	m := s.manager()
	if m == nil {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	requireLogin := parseBool(r.FormValue("require_login"))
	current := r.FormValue("current_password")
	newPassword := r.FormValue("new_password")
	confirm := r.FormValue("new_password_confirm")

	if cfg.Access.PasswordHash != "" && !cfg.Access.LoginDisabled {
		if !config.CheckPassword(cfg.Access.PasswordHash, current) {
			s.renderConnectionError(w, r, cfg, "The current password is not correct.")
			return
		}
	}
	if newPassword != "" || confirm != "" {
		if len(newPassword) < 8 {
			s.renderConnectionError(w, r, cfg, "The new password needs at least 8 characters.")
			return
		}
		if newPassword != confirm {
			s.renderConnectionError(w, r, cfg, "The two new passwords do not match.")
			return
		}
	}
	if requireLogin && cfg.Access.PasswordHash == "" && newPassword == "" {
		s.renderConnectionError(w, r, cfg, "Set a password before turning login on.")
		return
	}
	err := m.Update(func(c *config.Config) error {
		if newPassword != "" {
			hash, err := config.HashPassword(newPassword)
			if err != nil {
				return err
			}
			c.Access.PasswordHash = hash
		}
		c.Access.LoginDisabled = !requireLogin
		return nil
	})
	if err != nil {
		s.renderConnectionError(w, r, cfg, err.Error())
		return
	}
	if requireLogin {
		s.startSession(w, r)
	}
	s.setFlash(w, "success", "Web access updated.")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleFeedsPage(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	data := s.newPage(r, "Feeds", "feeds")
	data.Active = "feeds"
	fd := &feedsData{}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	feeds, err := s.apiFor(cfg).Feeds(ctx)
	if err != nil {
		fd.Error = minifluxError(err)
		data.Feeds = fd
		s.render(w, "feeds", data)
		return
	}
	grouped := map[string][]feedRow{}
	var ids []string
	for _, f := range feeds {
		settings := cfg.FeedSettings(f.ID)
		host := ""
		if u, err := url.Parse(f.SiteURL); err == nil {
			host = strings.TrimPrefix(u.Hostname(), "www.")
		}
		group := strings.TrimSpace(f.CategoryTitle)
		if group == "" {
			group = "Uncategorized"
		}
		grouped[group] = append(grouped[group], feedRow{
			ID: f.ID, Title: f.Title, SiteHost: host, ParsingError: f.ParsingError,
			Include: settings.Include, Expand: settings.Expand, Full: settings.FullContent,
		})
		ids = append(ids, strconv.FormatInt(f.ID, 10))
	}
	names := make([]string, 0, len(grouped))
	for name := range grouped {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rows := grouped[name]
		sort.Slice(rows, func(i, j int) bool { return strings.ToLower(rows[i].Title) < strings.ToLower(rows[j].Title) })
		fd.Groups = append(fd.Groups, feedGroup{Title: name, Feeds: rows})
	}
	fd.FeedIDs = strings.Join(ids, ",")
	fd.Empty = len(feeds) == 0
	if fd.Empty {
		fd.FeedIDs = ""
	}
	data.Feeds = fd
	s.render(w, "feeds", data)
}

func (s *Server) handleFeedsSave(w http.ResponseWriter, r *http.Request) {
	m := s.manager()
	if m == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "The bridge is not configured."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := parseWebForm(r, 1<<20); err != nil {
		s.feedsSaveError(w, r, "Could not read the form.")
		return
	}
	rawIDs := r.FormValue("feed_ids")
	parts := strings.Split(rawIDs, ",")
	updates := map[int64]config.Feed{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		if len(updates) >= 1000 {
			break
		}
		updates[id] = config.Feed{
			Include:     parseBool(r.FormValue(fmt.Sprintf("feed_%d_include", id))),
			Expand:      parseBool(r.FormValue(fmt.Sprintf("feed_%d_expand", id))),
			FullContent: parseBool(r.FormValue(fmt.Sprintf("feed_%d_full", id))),
		}
	}
	if len(updates) == 0 {
		s.feedsSaveError(w, r, "No feeds were submitted. Reload the page and try again.")
		return
	}
	if err := m.Update(func(c *config.Config) error {
		if c.Feeds == nil {
			c.Feeds = map[int64]config.Feed{}
		}
		for id, f := range updates {
			c.Feeds[id] = f
		}
		return nil
	}); err != nil {
		s.feedsSaveError(w, r, err.Error())
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Feed settings saved."})
		return
	}
	s.setFlash(w, "success", "Feed settings saved.")
	http.Redirect(w, r, "/feeds", http.StatusSeeOther)
}

func (s *Server) feedsSaveError(w http.ResponseWriter, r *http.Request, msg string) {
	if wantsJSON(r) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": msg})
		return
	}
	s.setFlash(w, "error", msg)
	http.Redirect(w, r, "/feeds", http.StatusSeeOther)
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	data := s.newPage(r, "EPUB & sync", "settings")
	data.Active = "settings"
	data.Settings = s.settingsView(cfg, "")
	s.render(w, "settings", data)
}

func (s *Server) settingsView(cfg config.Config, errMsg string) *settingsData {
	now := s.now()
	return &settingsData{
		MaxEntries: cfg.Digest.MaxEntries, MaxAge: cfg.Digest.MaxAge,
		MarkReadMode: cfg.MarkReadMode(), IncludeImages: cfg.Digest.IncludeImages,
		IncludeQR: cfg.Digest.IncludeQR, DatedFilenames: cfg.Digest.DatedFilenames,
		ScheduleTime: cfg.Digest.ScheduleTime, Timezone: cfg.Digest.Timezone,
		ViewToday: cfg.Views.Today, ViewCategories: cfg.Views.Categories,
		ViewUnread: cfg.Views.Unread, ViewStarred: cfg.Views.Starred,
		Timezones:    timezoneOptions(cfg.Digest.Timezone),
		NextRun:      nextRunText(cfg, now),
		DatedExample: "todays-digest-" + now.In(cfg.Location()).Format("2006-01-02") + ".epub",
		Error:        errMsg,
	}
}

func (s *Server) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := parseWebForm(r, 1<<20); err != nil {
		s.renderSettingsError(w, r, cfg, "Could not read the form.")
		return
	}
	next := cfg
	next.Digest.MaxEntries, _ = strconv.Atoi(r.FormValue("max_entries"))
	if next.Digest.MaxEntries < 1 || next.Digest.MaxEntries > 100 {
		s.renderSettingsError(w, r, cfg, "Maximum entries must be between 1 and 100.")
		return
	}
	age := r.FormValue("max_age")
	switch age {
	case "24h", "48h", "168h", "0":
		next.Digest.MaxAge = age
	default:
		s.renderSettingsError(w, r, cfg, "Choose a valid unread window.")
		return
	}
	mode := r.FormValue("mark_read_mode")
	switch mode {
	case config.MarkReadOnFinish, config.MarkReadOnDownload, config.MarkReadOff:
		next.Digest.MarkReadMode = mode
	default:
		s.renderSettingsError(w, r, cfg, "Choose a valid mark-read mode.")
		return
	}
	next.Digest.IncludeImages = parseBool(r.FormValue("include_images"))
	next.Digest.IncludeQR = parseBool(r.FormValue("include_qr"))
	next.Digest.DatedFilenames = parseBool(r.FormValue("dated_filenames"))
	next.Views = config.Views{
		Today:      parseBool(r.FormValue("view_today")),
		Categories: parseBool(r.FormValue("view_categories")),
		Unread:     parseBool(r.FormValue("view_unread")),
		Starred:    parseBool(r.FormValue("view_starred")),
	}
	schedule := strings.TrimSpace(r.FormValue("schedule_time"))
	if _, _, err := parseClock(schedule); err != nil {
		s.renderSettingsError(w, r, next, "Build time must look like 07:30.")
		return
	}
	next.Digest.ScheduleTime = schedule
	tz := strings.TrimSpace(r.FormValue("timezone"))
	if _, err := time.LoadLocation(tz); err != nil {
		s.renderSettingsError(w, r, next, "Choose a valid timezone.")
		return
	}
	next.Digest.Timezone = tz

	m := s.manager()
	if m == nil {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if err := m.Update(func(c *config.Config) error {
		c.Digest = next.Digest
		c.Views = next.Views
		return nil
	}); err != nil {
		s.renderSettingsError(w, r, next, err.Error())
		return
	}
	s.setFlash(w, "success", "EPUB and sync settings saved.")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (s *Server) renderSettingsError(w http.ResponseWriter, r *http.Request, cfg config.Config, msg string) {
	data := s.newPage(r, "EPUB & sync", "settings")
	data.Active = "settings"
	data.Settings = s.settingsView(cfg, msg)
	s.render(w, "settings", data)
}

func (s *Server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Minute)
	defer cancel()
	res, err := s.Builder.GetEPUB(ctx, s.apiFor(cfg), cfg, "today", true, true)
	if err != nil {
		msg := "Could not build the digest."
		if errors.Is(err, digest.ErrNoContent) {
			msg = "No unread articles in the current window. Adjust the feed or window settings and try again."
		} else {
			msg = "Could not build the digest: " + err.Error()
		}
		s.setFlash(w, "error", msg)
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	if err := writeEPUBDownload(w, res); err != nil {
		return
	}
	markCtx, markCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer markCancel()
	s.Builder.MarkDelivered(markCtx, s.apiFor(cfg), cfg, res)
}

func setEPUBHeaders(w http.ResponseWriter, res *digest.EPUBResult) {
	name := res.Filename
	if name == "" {
		name = "miniflux.epub"
	}
	w.Header().Set("Content-Type", "application/epub+zip")
	w.Header().Set("Content-Length", strconv.Itoa(len(res.Data)))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("Cache-Control", "no-store")
}

// writeEPUBDownload writes the full body and reports whether it succeeded.
func writeEPUBDownload(w http.ResponseWriter, res *digest.EPUBResult) error {
	setEPUBHeaders(w, res)
	w.WriteHeader(http.StatusOK)
	n, err := w.Write(res.Data)
	if err != nil {
		return err
	}
	if n != len(res.Data) {
		return io.ErrShortWrite
	}
	return nil
}

func (s *Server) handleActivityPage(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	data := s.newPage(r, "Activity", "activity")
	data.Active = "activity"
	loc := cfg.Location()
	ad := &activityData{Timezone: cfg.Digest.Timezone}
	events := s.State.Events()
	for _, e := range events {
		row := activityRow{
			Time:  e.Time.In(loc).Format("Mon 2 Jan, 15:04"),
			Title: e.Title, Detail: e.Detail, Source: e.Source,
			Notes: e.Notes, HasNotes: len(e.Notes) > 0,
		}
		switch e.Kind {
		case "mark-read":
			row.Kind = "Mark read"
			row.Tone = "mark"
		case "sync":
			row.Kind = "Sync"
			row.Tone = "sync"
		case "error":
			row.Kind = "Error"
			row.Tone = "error"
		default:
			row.Kind = "Build"
			row.Tone = "build"
		}
		if e.Entries > 0 {
			row.Counts = append(row.Counts, fmt.Sprintf("%d %s", e.Entries, pluralWords(e.Entries, "entry", "entries")))
		}
		if e.Links > 0 {
			row.Counts = append(row.Counts, fmt.Sprintf("%d links expanded", e.Links))
		}
		if e.Chapters > 0 && e.Links > 0 {
			row.Counts = append(row.Counts, fmt.Sprintf("%d chapters", e.Chapters))
		}
		if e.Skipped > 0 {
			row.Counts = append(row.Counts, fmt.Sprintf("%d links skipped", e.Skipped))
		}
		if e.Images > 0 {
			row.Counts = append(row.Counts, fmt.Sprintf("%d images", e.Images))
		}
		if d := durationText(e.Duration); d != "" {
			row.Counts = append(row.Counts, d)
		}
		ad.Rows = append(ad.Rows, row)
	}
	ad.Empty = len(ad.Rows) == 0
	data.Activity = ad
	s.render(w, "activity", data)
}

func pluralWords(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (s *Server) handleActivityClear(w http.ResponseWriter, r *http.Request) {
	if err := s.State.ClearEvents(); err != nil {
		s.setFlash(w, "error", "Could not clear the activity log.")
	} else {
		s.setFlash(w, "success", "Activity log cleared.")
	}
	http.Redirect(w, r, "/activity", http.StatusSeeOther)
}
