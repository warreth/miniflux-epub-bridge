package digest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
	"github.com/warreth/miniflux-epub-bridge/internal/state"
)

// MarkReadRequest is the union of the shared contract and the CrossPoint event body.
type MarkReadRequest struct {
	ItemType   string          `json:"item_type"`
	ItemID     string          `json:"item_id"`
	EntryIDs   string          `json:"entry_ids"`
	EndPercent json.RawMessage `json:"end_percent,omitempty"`
	Progress   json.RawMessage `json:"progress,omitempty"`
	EventID    string          `json:"event_id,omitempty"`
	Source     string          `json:"-"`
}

// MarkReadResult explains what happened for logs and manual checks.
type MarkReadResult struct {
	OK        bool   `json:"ok"`
	Marked    int    `json:"marked"`
	Skipped   string `json:"skipped,omitempty"`
	Duplicate bool   `json:"duplicate,omitempty"`
	ItemID    string `json:"item_id,omitempty"`
}

// MarkRead marks an item's entries read when the reader reports a finished book.
func (b *Builder) MarkRead(ctx context.Context, api miniflux.API, cfg config.Config, req MarkReadRequest) (MarkReadResult, error) {
	result := MarkReadResult{ItemID: strings.TrimSpace(req.ItemID)}
	if !isFinished(req) {
		result.OK = true
		result.Skipped = "not finished"
		return result, nil
	}
	switch cfg.MarkReadMode() {
	case config.MarkReadOff:
		result.OK = true
		result.Skipped = "mark read is off"
		return result, nil
	case config.MarkReadOnDownload:
		result.OK = true
		result.Skipped = "already marked on download"
		return result, nil
	}
	if req.EventID != "" && b.eventSeen(req.EventID) {
		result.OK = true
		result.Duplicate = true
		result.Skipped = "duplicate event"
		return result, nil
	}
	ids, digestID, err := b.resolveMarkIDs(ctx, api, req)
	if err != nil {
		return result, err
	}
	if len(ids) == 0 {
		return result, ErrUnknownItem
	}
	if len(ids) > 500 {
		ids = ids[:500]
	}
	if err := api.MarkRead(ctx, ids); err != nil {
		b.logError(cfg, digestID, "Mark read failed", err)
		return result, err
	}
	now := time.Now().UTC()
	if digestID != "" {
		b.State.SetMarked(digestID, now)
	}
	label := digestID
	if label == "" && len(ids) == 1 {
		label = strconv.FormatInt(ids[0], 10)
	}
	source := req.Source
	if source == "" {
		source = "CrossPoint"
	}
	detail := label
	if rec, ok := b.State.Digest(digestID); ok && rec.Title != "" {
		detail = rec.Title
	}
	_ = b.State.AddEvent(state.Event{
		ID: fmt.Sprintf("mark-%d", time.Now().UnixNano()), Time: time.Now(),
		Kind:   "mark-read",
		Title:  fmt.Sprintf("Marked %d %s read", len(ids), plural(len(ids), "article", "articles")),
		Detail: detail, ItemID: digestID, Source: source, Entries: len(ids),
	})
	if req.EventID != "" {
		b.rememberEvent(req.EventID)
	}
	result.OK = true
	result.Marked = len(ids)
	return result, nil
}

func (b *Builder) resolveMarkIDs(ctx context.Context, api miniflux.API, req MarkReadRequest) ([]int64, string, error) {
	itemID := strings.TrimSpace(req.ItemID)
	if strings.EqualFold(itemID, "digest") {
		itemID = "today"
	}
	itemType := strings.ToLower(strings.TrimSpace(req.ItemType))
	isDigest := itemType == "digest"
	if itemType == "" {
		if _, _, _, ok := ParseItemID(itemID); ok {
			if n, err := strconv.ParseInt(itemID, 10, 64); err == nil && n > 0 && !strings.HasPrefix(itemID, "category-") && itemID != "today" {
				isDigest = false
			} else if strings.HasPrefix(itemID, "today") || strings.HasPrefix(itemID, "category-") || itemID == "" {
				isDigest = true
			}
		}
	}
	if itemType == "entry" {
		isDigest = false
	}
	if isDigest {
		if csv := strings.TrimSpace(req.EntryIDs); csv != "" {
			ids := parseCSV(csv)
			if len(ids) > 0 {
				return ids, itemID, nil
			}
		}
		if itemID == "" {
			return nil, "", ErrUnknownItem
		}
		rec, ok := b.State.Digest(itemID)
		if !ok || len(rec.EntryIDs) == 0 {
			return nil, itemID, ErrUnknownItem
		}
		return dedupeIDs(rec.EntryIDs), itemID, nil
	}
	n, err := strconv.ParseInt(itemID, 10, 64)
	if err != nil || n <= 0 {
		return nil, "", ErrUnknownItem
	}
	if _, err := api.Entry(ctx, n); err != nil {
		if errors.Is(err, miniflux.ErrNotFound) {
			return nil, "", ErrUnknownItem
		}
		return nil, "", err
	}
	return []int64{n}, "", nil
}

func (b *Builder) eventSeen(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	b.dedupeMu.Lock()
	defer b.dedupeMu.Unlock()
	now := time.Now()
	for key, at := range b.seenEvent {
		if now.Sub(at) > 24*time.Hour {
			delete(b.seenEvent, key)
		}
	}
	_, ok := b.seenEvent[id]
	return ok
}

func (b *Builder) rememberEvent(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	b.dedupeMu.Lock()
	defer b.dedupeMu.Unlock()
	if len(b.seenEvent) > 1024 {
		b.seenEvent = map[string]time.Time{}
	}
	b.seenEvent[id] = time.Now()
}

func isFinished(req MarkReadRequest) bool {
	for _, raw := range []json.RawMessage{req.EndPercent, req.Progress} {
		if len(raw) == 0 {
			continue
		}
		if n, ok := percentValue(raw); ok {
			return n == 100
		}
		return false
	}
	return false
}

func percentValue(raw json.RawMessage) (float64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	s = strings.Trim(s, `"`)
	s = strings.TrimSuffix(s, "%")
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func parseCSV(csv string) []int64 {
	parts := strings.Split(csv, ",")
	out := make([]int64, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64)
		if err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return dedupeIDs(out)
}

func dedupeIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
