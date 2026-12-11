package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/digest"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "bridge is not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	unread, err := s.apiFor(cfg).UnreadCount(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":             "ok",
		"version":            s.Version,
		"miniflux_connected": err == nil,
		"unread_count":       unread,
	})
}

func (s *Server) handleLists(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "bridge is not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	resp, err := s.Builder.Lists(ctx, s.apiFor(cfg), cfg)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, minifluxError(err))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "bridge is not configured")
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	resp, err := s.Builder.Catalog(ctx, s.apiFor(cfg), cfg, q.Get("list"), q.Get("q"), page, limit)
	if err != nil {
		if errors.Is(err, digest.ErrUnknownList) {
			writeAPIError(w, http.StatusNotFound, "unknown list")
			return
		}
		writeAPIError(w, http.StatusBadGateway, minifluxError(err))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleMarkRead(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "bridge is not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req digest.MarkReadRequest
	ctype := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ctype, "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	} else {
		if err := parseWebForm(r, 64<<10); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid form body")
			return
		}
		req.ItemType = firstValue(r, "item_type")
		req.ItemID = firstValue(r, "item_id")
		req.EntryIDs = firstValue(r, "entry_ids")
		req.EventID = firstValue(r, "event_id")
		if v := firstValue(r, "end_percent"); v != "" {
			req.EndPercent = json.RawMessage(strconv.Quote(v))
		}
		if v := firstValue(r, "progress"); v != "" {
			req.Progress = json.RawMessage(strconv.Quote(v))
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := s.Builder.MarkRead(ctx, s.apiFor(cfg), cfg, req)
	if err != nil {
		switch {
		case errors.Is(err, digest.ErrUnknownItem), errors.Is(err, miniflux.ErrNotFound):
			writeAPIError(w, http.StatusNotFound, "unknown digest or article")
		default:
			writeAPIError(w, http.StatusBadGateway, minifluxError(err))
		}
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleEPUBFile(w http.ResponseWriter, r *http.Request) {
	file := strings.TrimSpace(r.PathValue("file"))
	if !strings.HasSuffix(strings.ToLower(file), ".epub") {
		writeAPIError(w, http.StatusNotFound, "not an EPUB path")
		return
	}
	s.serveEPUB(w, r, strings.TrimSuffix(file, ".epub"))
}

func (s *Server) handleEPUBCategoryAlias(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimSpace(r.PathValue("id")), ".epub")
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		writeAPIError(w, http.StatusNotFound, "invalid category")
		return
	}
	s.serveEPUB(w, r, "category-"+id)
}

func (s *Server) handleEPUBEntryAlias(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimSpace(r.PathValue("id")), ".epub")
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		writeAPIError(w, http.StatusNotFound, "invalid entry")
		return
	}
	s.serveEPUB(w, r, id)
}

func (s *Server) serveEPUB(w http.ResponseWriter, r *http.Request, itemID string) {
	cfg, ok := s.current()
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "bridge is not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Minute)
	defer cancel()
	// Go's ServeMux also matches HEAD for GET patterns. A HEAD request
	// only prepares the EPUB (headers/length); it is not a delivery, so
	// it never records mark-on-download intent and never marks.
	isHead := r.Method == http.MethodHead
	res, err := s.Builder.GetEPUB(ctx, s.apiFor(cfg), cfg, itemID, false, !isHead)
	if err != nil {
		switch {
		case errors.Is(err, digest.ErrNoContent):
			writeAPIError(w, http.StatusNotFound, "no unread articles for this item")
		case errors.Is(err, digest.ErrUnknownItem), errors.Is(err, digest.ErrUnknownList), errors.Is(err, miniflux.ErrNotFound):
			writeAPIError(w, http.StatusNotFound, "unknown digest or article")
		default:
			writeAPIError(w, http.StatusBadGateway, minifluxError(err))
		}
		return
	}
	if isHead {
		setEPUBHeaders(w, res)
		w.WriteHeader(http.StatusOK)
		return
	}
	if err := writeEPUBDownload(w, res); err != nil {
		// Client disconnected or the write failed part-way: not a delivery.
		return
	}
	markCtx, markCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer markCancel()
	s.Builder.MarkDelivered(markCtx, s.apiFor(cfg), cfg, res)
}

func firstValue(r *http.Request, key string) string {
	if v := r.PostForm.Get(key); v != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(r.URL.Query().Get(key))
}

func parseBool(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on", "finished":
		return true
	default:
		return false
	}
}
