// Package state persists digest bookkeeping and the recent activity log.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const maxEvents = 30

// Digest records which Miniflux entries an EPUB item contained.
type Digest struct {
	ID           string    `json:"id"`
	Type         string    `json:"item_type"`
	Title        string    `json:"title"`
	Filename     string    `json:"filename,omitempty"`
	EntryIDs     []int64   `json:"entry_ids"`
	CreatedAt    time.Time `json:"created_at"`
	Fingerprint  string    `json:"fingerprint,omitempty"`
	DownloadedAt time.Time `json:"downloaded_at,omitempty"`
	MarkedAt     time.Time `json:"marked_at,omitempty"`
}

// Event is one line in the activity log.
type Event struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Kind     string    `json:"kind"`
	Title    string    `json:"title"`
	Detail   string    `json:"detail,omitempty"`
	ItemID   string    `json:"item_id,omitempty"`
	Source   string    `json:"source,omitempty"`
	Entries  int       `json:"entries,omitempty"`
	Expanded int       `json:"expanded,omitempty"`
	Links    int       `json:"links,omitempty"`
	Chapters int       `json:"chapters,omitempty"`
	Skipped  int       `json:"skipped,omitempty"`
	Images   int       `json:"images,omitempty"`
	Duration int64     `json:"duration_ms,omitempty"`
	Notes    []string  `json:"notes,omitempty"`
}

type data struct {
	Version        int               `json:"version"`
	Digests        map[string]Digest `json:"digests"`
	Events         []Event           `json:"events"`
	PregeneratedOn map[string]string `json:"pregenerated_on,omitempty"`
}

// Store is a mutex-protected state.json.
type Store struct {
	path string
	mu   sync.Mutex
	data data
}

// Open loads state.json from dir, creating an empty store if absent.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "state.json"), data: data{
		Version:        1,
		Digests:        map[string]Digest{},
		Events:         []Event{},
		PregeneratedOn: map[string]string{},
	}}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("read state: %w", err)
		}
	}
	if s.data.Digests == nil {
		s.data.Digests = map[string]Digest{}
	}
	if s.data.PregeneratedOn == nil {
		s.data.PregeneratedOn = map[string]string{}
	}
	if s.data.Events == nil {
		s.data.Events = []Event{}
	}
	if s.data.Version == 0 {
		s.data.Version = 1
	}
	return s, nil
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".state-*.json")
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
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// PutDigest inserts or replaces a digest record.
func (s *Store) PutDigest(d Digest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Digests[d.ID] = d
	return s.saveLocked()
}

// Digest looks up a digest record.
func (s *Store) Digest(id string) (Digest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data.Digests[id]
	return d, ok
}

// SetDownloaded timestamps a download.
func (s *Store) SetDownloaded(id string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data.Digests[id]
	if !ok {
		return
	}
	d.DownloadedAt = at
	s.data.Digests[id] = d
	_ = s.saveLocked()
}

// SetMarked timestamps a mark-read and keeps the entry ids for reference.
func (s *Store) SetMarked(id string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data.Digests[id]
	if !ok {
		return
	}
	d.MarkedAt = at
	s.data.Digests[id] = d
	_ = s.saveLocked()
}

// RemoveDigest forgets a digest that had no entries.
func (s *Store) RemoveDigest(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data.Digests, id)
	_ = s.saveLocked()
}

// AddEvent prepends an event and keeps the log bounded.
func (s *Store) AddEvent(e Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	s.data.Events = append([]Event{e}, s.data.Events...)
	if len(s.data.Events) > maxEvents {
		s.data.Events = s.data.Events[:maxEvents]
	}
	return s.saveLocked()
}

// Events returns a copy of the log, newest first.
func (s *Store) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Event, len(s.data.Events))
	copy(out, s.data.Events)
	return out
}

// ClearEvents empties the activity log.
func (s *Store) ClearEvents() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Events = []Event{}
	return s.saveLocked()
}

// MarkPregenerated remembers the local date an item was generated for.
func (s *Store) MarkPregenerated(itemID, date string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.PregeneratedOn[itemID] = date
	_ = s.saveLocked()
}

// PregeneratedOn returns the local date an item was last pre-generated for.
func (s *Store) PregeneratedOn(itemID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.PregeneratedOn[itemID]
}
