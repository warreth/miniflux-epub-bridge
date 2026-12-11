// Package config stores the bridge settings in a single atomic JSON file.
package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const Version = 1

const (
	MarkReadOnFinish   = "on_finish"
	MarkReadOnDownload = "on_download"
	MarkReadOff        = "off"
)

// ErrNotConfigured is returned when /data/config.json does not exist yet.
var ErrNotConfigured = errors.New("bridge is not configured")

// Config is the complete persistent bridge configuration.
type Config struct {
	Version  int            `json:"version"`
	Access   Access         `json:"access"`
	Miniflux Miniflux       `json:"miniflux"`
	Bridge   Bridge         `json:"bridge"`
	Views    Views          `json:"views"`
	Digest   Digest         `json:"digest"`
	Feeds    map[int64]Feed `json:"feeds,omitempty"`
	Created  time.Time      `json:"created_at"`
	Updated  time.Time      `json:"updated_at"`
}

// Access controls the web UI login and password.
type Access struct {
	PasswordHash  string `json:"password_hash,omitempty"`
	LoginDisabled bool   `json:"login_disabled"`
}

// Miniflux holds the Miniflux instance connection.
type Miniflux struct {
	URL    string `json:"url"`
	APIKey string `json:"api_key"`
}

// Bridge holds the token devices send in X-Bridge-Token.
type Bridge struct {
	Token string `json:"token"`
}

// Views selects which CrossPoint lists the bridge advertises.
type Views struct {
	Today      bool `json:"today"`
	Categories bool `json:"categories"`
	Unread     bool `json:"unread"`
	Starred    bool `json:"starred"`
}

// Digest holds EPUB and sync behavior.
type Digest struct {
	MaxEntries     int    `json:"max_entries"`
	MaxAge         string `json:"max_age"`
	MarkReadMode   string `json:"mark_read_mode"`
	IncludeImages  bool   `json:"include_images"`
	IncludeQR      bool   `json:"include_qr"`
	DatedFilenames bool   `json:"dated_filenames"`
	ScheduleTime   string `json:"schedule_time"`
	Timezone       string `json:"timezone"`
}

// Feed is the per-feed digest behavior.
type Feed struct {
	Include     bool `json:"include"`
	Expand      bool `json:"expand"`
	FullContent bool `json:"full_content"`
}

// Defaults returns the configuration a first-run install starts from.
func Defaults() *Config {
	now := time.Now().UTC()
	return &Config{
		Version: Version,
		Views: Views{
			Today:      true,
			Categories: true,
			Unread:     true,
			Starred:    true,
		},
		Digest: Digest{
			MaxEntries:     25,
			MaxAge:         "24h",
			MarkReadMode:   MarkReadOnFinish,
			IncludeImages:  false,
			IncludeQR:      true,
			DatedFilenames: true,
			ScheduleTime:   "06:30",
			Timezone:       "Europe/Brussels",
		},
		Feeds:   map[int64]Feed{},
		Created: now,
		Updated: now,
	}
}

// Normalize fills defaults and strips whitespace from user-editable values.
func (c *Config) Normalize() {
	d := Defaults()
	if c.Version == 0 {
		c.Version = Version
	}
	c.Miniflux.URL = strings.TrimRight(strings.TrimSpace(c.Miniflux.URL), "/")
	c.Miniflux.APIKey = strings.TrimSpace(c.Miniflux.APIKey)
	c.Bridge.Token = strings.TrimSpace(c.Bridge.Token)

	if c.Digest.MaxEntries <= 0 {
		c.Digest.MaxEntries = d.Digest.MaxEntries
	}
	if c.Digest.MaxEntries > 100 {
		c.Digest.MaxEntries = 100
	}
	switch c.Digest.MaxAge {
	case "", "24h", "48h", "168h", "0":
	default:
		c.Digest.MaxAge = d.Digest.MaxAge
	}
	switch c.Digest.MarkReadMode {
	case MarkReadOnFinish, MarkReadOnDownload, MarkReadOff:
	default:
		c.Digest.MarkReadMode = d.Digest.MarkReadMode
	}
	if c.Digest.ScheduleTime == "" {
		c.Digest.ScheduleTime = d.Digest.ScheduleTime
	}
	if c.Digest.Timezone == "" {
		c.Digest.Timezone = d.Digest.Timezone
	}
	if c.Feeds == nil {
		c.Feeds = map[int64]Feed{}
	}
	if c.Created.IsZero() {
		c.Created = time.Now().UTC()
	}
	c.Updated = time.Now().UTC()
}

// FeedSettings returns the stored settings, defaulting to "included".
func (c *Config) FeedSettings(feedID int64) Feed {
	if f, ok := c.Feeds[feedID]; ok {
		return f
	}
	return Feed{Include: true}
}

// MarkReadMode returns the normalized mode.
func (c *Config) MarkReadMode() string {
	switch c.Digest.MarkReadMode {
	case MarkReadOnFinish, MarkReadOnDownload, MarkReadOff:
		return c.Digest.MarkReadMode
	default:
		return MarkReadOnFinish
	}
}

// MaxAgeDuration returns the digest window. Zero means all unread.
func (c *Config) MaxAgeDuration() time.Duration {
	switch c.Digest.MaxAge {
	case "48h":
		return 48 * time.Hour
	case "168h":
		return 7 * 24 * time.Hour
	case "0", "all":
		return 0
	default:
		return 24 * time.Hour
	}
}

// Location loads the configured timezone. time/tzdata is embedded by main.
func (c *Config) Location() *time.Location {
	loc, err := time.LoadLocation(c.Digest.Timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Validate checks values that must make sense before saving.
func (c *Config) Validate() error {
	if c.Miniflux.URL == "" {
		return errors.New("Miniflux URL is required")
	}
	if !strings.HasPrefix(c.Miniflux.URL, "http://") && !strings.HasPrefix(c.Miniflux.URL, "https://") {
		return errors.New("Miniflux URL must start with http:// or https://")
	}
	if c.Miniflux.APIKey == "" {
		return errors.New("Miniflux API key is required")
	}
	if !c.Access.LoginDisabled && c.Access.PasswordHash == "" {
		return errors.New("set an admin password or disable login")
	}
	if _, err := time.Parse("15:04", c.Digest.ScheduleTime); err != nil {
		return errors.New("schedule time must look like 06:30")
	}
	if _, err := time.LoadLocation(c.Digest.Timezone); err != nil {
		return fmt.Errorf("unknown timezone %q", c.Digest.Timezone)
	}
	return nil
}

// Fingerprint hashes everything that changes the generated EPUB bytes.
func (c *Config) Fingerprint() string {
	type feedView struct {
		ID   int64 `json:"id"`
		Feed Feed  `json:"feed"`
	}
	feeds := make([]feedView, 0, len(c.Feeds))
	for id, f := range c.Feeds {
		feeds = append(feeds, feedView{ID: id, Feed: f})
	}
	sort.Slice(feeds, func(i, j int) bool { return feeds[i].ID < feeds[j].ID })
	payload := struct {
		URL     string     `json:"url"`
		Digest  Digest     `json:"digest"`
		Feeds   []feedView `json:"feeds"`
		MaxAge  string     `json:"max_age"`
		Version int        `json:"version"`
	}{
		URL: c.Miniflux.URL, Digest: c.Digest, Feeds: feeds, MaxAge: c.Digest.MaxAge, Version: c.Version,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

// MaskAPIKey renders a key without revealing it.
func MaskAPIKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if len(key) <= 8 {
		return strings.Repeat("•", len(key))
	}
	return strings.Repeat("•", 10) + key[len(key)-4:]
}

// HashPassword returns a bcrypt hash.
func HashPassword(password string) (string, error) {
	if len(password) < 8 {
		return "", errors.New("password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

// CheckPassword verifies a password against a bcrypt hash.
func CheckPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// NewToken returns a URL-safe random bridge token.
func NewToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// NewPassword returns a readable random password for --reset-password.
func NewPassword() (string, error) {
	const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, len(buf))
	for i, b := range buf {
		out[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(out), nil
}

// Path returns the config path for a data directory.
func Path(dir string) string { return filepath.Join(dir, "config.json") }

// Exists reports whether a configuration file is present.
func Exists(dir string) bool {
	_, err := os.Stat(Path(dir))
	return err == nil
}

// Load reads and normalizes config.json.
func Load(dir string) (*Config, error) {
	raw, err := os.ReadFile(Path(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotConfigured
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg.Normalize()
	return &cfg, nil
}

// Save writes config.json atomically and sets owner-only permissions.
func Save(dir string, cfg *Config) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, Path(dir)); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// ResetPassword generates a new admin password, stores its hash and re-enables login.
func ResetPassword(dir string) (string, error) {
	cfg, err := Load(dir)
	if err != nil {
		return "", err
	}
	password, err := NewPassword()
	if err != nil {
		return "", err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return "", err
	}
	cfg.Access.PasswordHash = hash
	cfg.Access.LoginDisabled = false
	if err := Save(dir, cfg); err != nil {
		return "", err
	}
	return password, nil
}

// Manager serializes reads and atomic writes of the live configuration.
type Manager struct {
	dir    string
	mu     sync.Mutex
	cfg    *Config
	digest [32]byte
}

// OpenManager loads the config or returns ErrNotConfigured.
func OpenManager(dir string) (*Manager, error) {
	cfg, err := Load(dir)
	if err != nil {
		return nil, err
	}
	m := &Manager{dir: dir, cfg: cfg}
	if sum, ok := fileDigest(dir); ok {
		m.digest = sum
	}
	return m, nil
}

// NewManager wraps an already-saved config, used by tests.
func NewManager(dir string, cfg *Config) *Manager {
	m := &Manager{dir: dir, cfg: cfg}
	if sum, ok := fileDigest(dir); ok {
		m.digest = sum
	}
	return m
}

func fileDigest(dir string) ([32]byte, bool) {
	raw, err := os.ReadFile(Path(dir))
	if err != nil {
		return [32]byte{}, false
	}
	return sha256.Sum256(raw), true
}

func (m *Manager) reloadLocked() {
	sum, ok := fileDigest(m.dir)
	if !ok || sum == m.digest {
		return
	}
	next, err := Load(m.dir)
	if err != nil {
		return
	}
	m.cfg = next
	m.digest = sum
}

// Get returns a copy of the current config and picks up external edits
// such as a password reset from `docker exec`.
func (m *Manager) Get() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reloadLocked()
	return *m.cfg
}

// Update applies fn to a copy, validates and saves it. On error nothing changes.
func (m *Manager) Update(fn func(*Config) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := *m.cfg
	next.Feeds = make(map[int64]Feed, len(m.cfg.Feeds))
	for k, v := range m.cfg.Feeds {
		next.Feeds[k] = v
	}
	if err := fn(&next); err != nil {
		return err
	}
	next.Normalize()
	if err := Save(m.dir, &next); err != nil {
		return err
	}
	m.cfg = &next
	if sum, ok := fileDigest(m.dir); ok {
		m.digest = sum
	}
	return nil
}

// Dir returns the data directory.
func (m *Manager) Dir() string { return m.dir }
