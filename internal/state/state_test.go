package state

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestStatePersistsCapsEventsAndTracksPregeneration(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.PutDigest(Digest{ID: "today", Type: "digest", Title: "Today's Digest", EntryIDs: []int64{1, 2, 3}, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 35; i++ {
		if err := s.AddEvent(Event{ID: fmt.Sprintf("e%d", i), Time: now.Add(time.Duration(i) * time.Second), Kind: "build", Title: fmt.Sprintf("event %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(s.Events()); got != 30 {
		t.Fatalf("events = %d, want 30", got)
	}
	if s.Events()[0].Title != "event 34" {
		t.Fatalf("newest event = %q", s.Events()[0].Title)
	}
	s.MarkPregenerated("today", "2026-12-11")
	if got := s.PregeneratedOn("today"); got != "2026-12-11" {
		t.Fatalf("pregen = %q", got)
	}
	info, err := os.Stat(dir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state permissions = %o", info.Mode().Perm())
	}

	// Re-open and verify everything survived.
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := reopened.Digest("today")
	if !ok || len(d.EntryIDs) != 3 || d.Title != "Today's Digest" {
		t.Fatalf("digest after reopen = %+v", d)
	}
	if got := len(reopened.Events()); got != 30 {
		t.Fatalf("events after reopen = %d", got)
	}
	if got := reopened.PregeneratedOn("today"); got != "2026-12-11" {
		t.Fatalf("pregen after reopen = %q", got)
	}
	if err := reopened.ClearEvents(); err != nil {
		t.Fatal(err)
	}
	if len(reopened.Events()) != 0 {
		t.Fatal("clear events failed")
	}
}
