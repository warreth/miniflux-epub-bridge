package server

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/web"
)

type templateSet struct {
	*template.Template
}

func loadTemplates() (map[string]*templateSet, error) {
	pages := []string{"setup", "login", "connection", "feeds", "settings", "activity"}
	out := make(map[string]*templateSet, len(pages))
	funcs := template.FuncMap{
		"join": strings.Join,
	}
	for _, page := range pages {
		t, err := template.New("layout").Funcs(funcs).ParseFS(web.FS,
			"templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", page, err)
		}
		out[page] = &templateSet{t}
	}
	return out, nil
}

func (s *Server) render(w http.ResponseWriter, name string, data *pageData) {
	set, ok := s.templates[name]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := set.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		s.log.Error("render template", "template", name, "error", err)
		http.Error(w, "could not render page", http.StatusInternalServerError)
		return
	}
	if data.Flash != nil {
		s.clearFlash(w)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = buf.WriteTo(w)
}

type pageData struct {
	Title         string
	Version       string
	Page          string
	Active        string
	Configured    bool
	Authed        bool
	LoginDisabled bool
	ShowNav       bool
	Flash         *flashMessage
	BridgeURL     string
	OPDSURL       string
	StatusText    string
	StatusTone    string
	BridgeToken   string
	TokenSet      bool
	Timezone      string
	Year          int

	Setup      *setupData
	Login      *loginData
	Connection *connectionData
	Feeds      *feedsData
	Settings   *settingsData
	Activity   *activityData
}

type flashMessage struct {
	Tone    string
	Message string
}

type setupData struct {
	MinifluxURL string
	APIKey      string
	LocalOnly   bool
	Error       string
	Unread      int
}

type loginData struct {
	Next  string
	Error string
}

type connectionData struct {
	MinifluxURL   string
	APIKeyValue   string
	MaskedKey     string
	Error         string
	Token         string
	TokenSet      bool
	LoginDisabled bool
	HasPassword   bool
	Connected     bool
	Unread        int
	BridgeURL     string
	OPDSURL       string
	StatusText    string
	StatusTone    string
}

type feedGroup struct {
	Title string
	Feeds []feedRow
}

type feedRow struct {
	ID           int64
	Title        string
	SiteHost     string
	ParsingError string
	Include      bool
	Expand       bool
	Full         bool
}

type feedsData struct {
	Groups  []feedGroup
	FeedIDs string
	Error   string
	Empty   bool
}

type settingsData struct {
	MaxEntries     int
	MaxAge         string
	MarkReadMode   string
	IncludeImages  bool
	IncludeQR      bool
	DatedFilenames bool
	ScheduleTime   string
	Timezone       string
	ViewToday      bool
	ViewCategories bool
	ViewUnread     bool
	ViewStarred    bool
	Timezones      []string
	NextRun        string
	DatedExample   string
	Error          string
}

type activityRow struct {
	Time     string
	Kind     string
	Tone     string
	Title    string
	Detail   string
	Source   string
	Counts   []string
	Notes    []string
	HasNotes bool
}

type activityData struct {
	Rows     []activityRow
	Empty    bool
	Error    string
	Timezone string
}

func (s *Server) newPage(r *http.Request, title, page string) *pageData {
	data := &pageData{
		Title:   title,
		Version: s.Version,
		Page:    page,
		Year:    s.now().Year(),
	}
	if cfg, ok := s.current(); ok {
		data.Configured = true
		data.LoginDisabled = cfg.Access.LoginDisabled
		data.Authed = cfg.Access.LoginDisabled || s.authed(r)
		data.Timezone = cfg.Digest.Timezone
		if m := s.manager(); m != nil {
			data.BridgeToken = cfg.Bridge.Token
			data.TokenSet = cfg.Bridge.Token != ""
			data.BridgeURL = s.externalURL(r)
			opds := data.BridgeURL + "/opds"
			if cfg.Bridge.Token != "" {
				opds += "?token=" + url.QueryEscape(cfg.Bridge.Token)
			}
			data.OPDSURL = opds
		}
		data.ShowNav = data.Authed && page != "setup" && page != "login"
		if data.ShowNav {
			data.StatusText, data.StatusTone = s.statusSnapshot(r, cfg)
		}
	}
	data.Flash = s.takeFlash(r)
	return data
}

func (s *Server) setFlash(w http.ResponseWriter, tone, message string) {
	if tone != "success" && tone != "error" && tone != "info" {
		tone = "info"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "meb_flash",
		Value:    url.QueryEscape(tone + "|" + message),
		Path:     "/",
		MaxAge:   60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) takeFlash(r *http.Request) *flashMessage {
	c, err := r.Cookie("meb_flash")
	if err != nil {
		return nil
	}
	raw, err := url.QueryUnescape(c.Value)
	if err != nil {
		return nil
	}
	tone, msg, ok := strings.Cut(raw, "|")
	if !ok || msg == "" {
		return nil
	}
	return &flashMessage{Tone: tone, Message: msg}
}

// clearFlash is called after rendering so a reload does not repeat the message.
func (s *Server) clearFlash(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: "meb_flash", Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
}

func durationText(ms int64) string {
	if ms <= 0 {
		return ""
	}
	if ms < 1000 {
		return fmt.Sprintf("%d ms", ms)
	}
	return fmt.Sprintf("%.1f s", float64(ms)/1000)
}

// timezones returns a curated list that covers the common self-hosted setups.
var commonTimezones = []string{
	"UTC",
	"Europe/Brussels",
	"Europe/London",
	"Europe/Dublin",
	"Europe/Amsterdam",
	"Europe/Paris",
	"Europe/Berlin",
	"Europe/Madrid",
	"Europe/Rome",
	"Europe/Lisbon",
	"Europe/Warsaw",
	"Europe/Stockholm",
	"Europe/Helsinki",
	"Europe/Zurich",
	"Europe/Vienna",
	"Europe/Prague",
	"Europe/Athens",
	"Europe/Istanbul",
	"America/New_York",
	"America/Chicago",
	"America/Denver",
	"America/Phoenix",
	"America/Los_Angeles",
	"America/Toronto",
	"America/Vancouver",
	"America/Sao_Paulo",
	"America/Mexico_City",
	"Asia/Tokyo",
	"Asia/Seoul",
	"Asia/Shanghai",
	"Asia/Singapore",
	"Asia/Kolkata",
	"Asia/Dubai",
	"Australia/Sydney",
	"Australia/Melbourne",
	"Australia/Perth",
	"Pacific/Auckland",
	"Africa/Johannesburg",
}

func timezoneOptions(current string) []string {
	out := make([]string, 0, len(commonTimezones)+1)
	found := false
	for _, tz := range commonTimezones {
		if tz == current {
			found = true
		}
		out = append(out, tz)
	}
	if !found && current != "" {
		out = append(out, current)
	}
	return out
}

func nextRunText(cfg config.Config, now time.Time) string {
	loc := cfg.Location()
	h, m, err := parseClock(cfg.Digest.ScheduleTime)
	if err != nil {
		return "Schedule time is invalid"
	}
	local := now.In(loc)
	next := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, loc)
	if !next.After(local) {
		next = next.AddDate(0, 0, 1)
	}
	return next.Format("Mon 2 Jan, 15:04 MST")
}

func parseClock(s string) (int, int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, 0, err
	}
	return t.Hour(), t.Minute(), nil
}
