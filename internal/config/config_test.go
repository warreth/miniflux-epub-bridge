package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveLoadAtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	cfg := Defaults()
	cfg.Miniflux.URL = "http://miniflux.local/"
	cfg.Miniflux.APIKey = "secret-key"
	cfg.Bridge.Token = "bridge-token"
	cfg.Access.PasswordHash = "hash"
	hash, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Access.PasswordHash = hash
	cfg.Feeds[3] = Feed{Include: true, Expand: true}

	if err := Save(dir, cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	info, err := os.Stat(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config perm = %o, want 600", perm)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.Miniflux.URL != "http://miniflux.local" {
		t.Errorf("url = %q", loaded.Miniflux.URL)
	}
	if !loaded.Feeds[3].Expand {
		t.Error("feed settings lost")
	}
	if !CheckPassword(loaded.Access.PasswordHash, "correct horse battery") {
		t.Error("password hash did not round-trip")
	}
	if CheckPassword(loaded.Access.PasswordHash, "wrong password") {
		t.Error("wrong password accepted")
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" && e.Name() != "config.json" {
			t.Errorf("leftover file %s", e.Name())
		}
	}
}

func TestValidate(t *testing.T) {
	cfg := Defaults()
	cfg.Access.LoginDisabled = true
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected missing miniflux url error")
	}
	cfg.Miniflux.URL = "miniflux.local"
	cfg.Miniflux.APIKey = "key"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected scheme error")
	}
	cfg.Miniflux.URL = "https://miniflux.local"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	cfg.Digest.Timezone = "Not/AZone"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected timezone error")
	}
}

func TestMaxAgeAndFingerprint(t *testing.T) {
	cfg := Defaults()
	cfg.Access.LoginDisabled = true
	cfg.Miniflux.URL = "https://m.example"
	cfg.Miniflux.APIKey = "k"
	if got := cfg.MaxAgeDuration(); got != 24*time.Hour {
		t.Errorf("default max age = %v", got)
	}
	cfg.Digest.MaxAge = "168h"
	if got := cfg.MaxAgeDuration(); got != 7*24*time.Hour {
		t.Errorf("week max age = %v", got)
	}
	fp := cfg.Fingerprint()
	cfg.Digest.IncludeQR = !cfg.Digest.IncludeQR
	if cfg.Fingerprint() == fp {
		t.Error("fingerprint ignored a digest option")
	}
}

func TestManagerUpdateRollsBack(t *testing.T) {
	dir := t.TempDir()
	cfg := Defaults()
	cfg.Access.LoginDisabled = true
	cfg.Miniflux.URL = "https://m.example"
	cfg.Miniflux.APIKey = "k"
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	m, err := OpenManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := m.Get().Digest.MaxEntries
	err = m.Update(func(c *Config) error {
		c.Digest.MaxEntries = 99
		return os.ErrPermission
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if got := m.Get().Digest.MaxEntries; got != want {
		t.Fatalf("update leaked: %d", got)
	}
}

func TestManagerPicksUpExternalEdit(t *testing.T) {
	dir := t.TempDir()
	cfg := Defaults()
	cfg.Access.LoginDisabled = true
	cfg.Miniflux.URL = "https://m.example"
	cfg.Miniflux.APIKey = "old-key"
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	m, err := OpenManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Get().Miniflux.APIKey; got != "old-key" {
		t.Fatalf("key = %q", got)
	}
	// Simulate `docker exec ... --reset-password` writing the file from another process.
	cfg.Miniflux.APIKey = "new-key"
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if got := m.Get().Miniflux.APIKey; got != "new-key" {
		t.Fatalf("external edit was not picked up: %q", got)
	}
}

func TestResetPassword(t *testing.T) {
	dir := t.TempDir()
	cfg := Defaults()
	cfg.Access.LoginDisabled = true
	cfg.Miniflux.URL = "https://m.example"
	cfg.Miniflux.APIKey = "key"
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	password, err := ResetPassword(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(password) < 12 {
		t.Fatalf("password = %q", password)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Access.LoginDisabled {
		t.Fatal("reset did not enable login")
	}
	if !CheckPassword(loaded.Access.PasswordHash, password) {
		t.Fatal("new password does not verify")
	}
}

func TestMaskAPIKey(t *testing.T) {
	if got := MaskAPIKey("abcdefghijklmnop"); got == "abcdefghijklmnop" {
		t.Fatal("key not masked")
	}
	if got := MaskAPIKey("abc"); got != "•••" {
		t.Fatalf("short mask = %q", got)
	}
}
