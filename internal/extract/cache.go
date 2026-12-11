package extract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Cache is a small atomic on-disk cache for scraped pages and images.
type Cache struct {
	dir string
}

// NewCache creates the cache directories.
func NewCache(dir string) (*Cache, error) {
	for _, sub := range []string{"articles", "images"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	return &Cache{dir: dir}, nil
}

// Dir returns the cache root.
func (c *Cache) Dir() string { return c.dir }

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (c *Cache) path(kind, key, ext string) string {
	return filepath.Join(c.dir, kind, hashKey(key)+ext)
}

// GetJSON decodes a cached JSON value if it is younger than ttl.
func (c *Cache) GetJSON(kind, key string, ttl time.Duration, v any) bool {
	if c == nil {
		return false
	}
	info, err := os.Stat(c.path(kind, key, ".json"))
	if err != nil || (ttl > 0 && time.Since(info.ModTime()) > ttl) {
		return false
	}
	raw, err := os.ReadFile(c.path(kind, key, ".json"))
	if err != nil {
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return false
	}
	return true
}

// PutJSON atomically stores a JSON value.
func (c *Cache) PutJSON(kind, key string, v any) error {
	if c == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicWrite(c.path(kind, key, ".json"), raw)
}

// HasBytes reports a cached object exists without reading it.
func (c *Cache) HasBytes(kind, key, ext string) bool {
	if c == nil {
		return false
	}
	info, err := os.Stat(c.path(kind, key, ext))
	return err == nil && info.Size() > 0
}

// GetBytes returns cached bytes if younger than ttl. A zero ttl never expires.
func (c *Cache) GetBytes(kind, key, ext string, ttl time.Duration) ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	p := c.path(kind, key, ext)
	info, err := os.Stat(p)
	if err != nil || (ttl > 0 && time.Since(info.ModTime()) > ttl) {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	return raw, true
}

// PutBytes atomically stores bytes.
func (c *Cache) PutBytes(kind, key, ext string, raw []byte) error {
	if c == nil {
		return nil
	}
	return atomicWrite(c.path(kind, key, ext), raw)
}

// Delete removes a cached object, ignoring absence.
func (c *Cache) Delete(kind, key, ext string) {
	if c == nil {
		return
	}
	_ = os.Remove(c.path(kind, key, ext))
}

func atomicWrite(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cache-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ErrCache is returned when a cache directory cannot be prepared.
var ErrCache = errors.New("cache unavailable")
