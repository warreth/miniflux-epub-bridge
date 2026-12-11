package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/digest"
	"github.com/warreth/miniflux-epub-bridge/internal/state"
)

// StartScheduler runs the daily pre-generation loop until ctx ends.
func (s *Server) StartScheduler(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		s.runSchedulerTick(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.runSchedulerTick(ctx)
			}
		}
	}()
}

// runSchedulerTick isolates scheduler panics: a bad article must never
// take down the whole process (the HTTP middleware cannot recover a
// panic on this goroutine).
func (s *Server) runSchedulerTick(ctx context.Context) {
	defer func() {
		if v := recover(); v != nil {
			s.log.Error("scheduler tick panic recovered", "panic", v)
		}
	}()
	s.schedulerTick(ctx)
}

func (s *Server) schedulerTick(ctx context.Context) {
	cfg, ok := s.current()
	if !ok {
		return
	}
	loc := cfg.Location()
	now := s.now().In(loc)
	hour, minute, err := parseClock(cfg.Digest.ScheduleTime)
	if err != nil {
		return
	}
	target := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
	if now.Before(target) {
		return
	}
	date := now.Format("2006-01-02")
	if s.State.PregeneratedOn("today") == date {
		return
	}
	if !s.lastPregen.IsZero() && now.Sub(s.lastPregen) < 10*time.Minute {
		return
	}
	s.lastPregen = now

	buildCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	api := s.apiFor(cfg)
	result, err := s.Builder.GetEPUB(buildCtx, api, cfg, "today", true, false)
	if err != nil {
		if errors.Is(err, digest.ErrNoContent) {
			s.State.MarkPregenerated("today", date)
			_ = s.State.AddEvent(state.Event{
				ID: fmt.Sprintf("pregen-empty-%d", time.Now().UnixNano()), Time: time.Now(),
				Kind: "sync", Title: "Morning build found nothing new",
				Detail: "No unread articles in the current window. The reader can still build on demand.",
			})
			return
		}
		s.log.Warn("morning build failed", "error", err)
		_ = s.State.AddEvent(state.Event{
			ID: fmt.Sprintf("pregen-error-%d", time.Now().UnixNano()), Time: time.Now(),
			Kind: "error", Title: "Morning build failed", Detail: err.Error(),
		})
		return
	}
	s.State.MarkPregenerated("today", date)
	s.log.Info("morning digest ready", "entries", len(result.EntryIDs), "filename", result.Filename)

	if !cfg.Views.Categories {
		return
	}
	cats, err := s.Builder.Categories(buildCtx, api, cfg)
	if err != nil {
		s.log.Warn("category pre-generation skipped", "error", err)
		return
	}
	for i, cat := range cats {
		if i >= 20 {
			break
		}
		itemID := fmt.Sprintf("category-%d", cat.ID)
		if s.State.PregeneratedOn(itemID) == date {
			continue
		}
		if _, err := s.Builder.GetEPUB(buildCtx, api, cfg, itemID, true, false); err != nil {
			if errors.Is(err, digest.ErrNoContent) || errors.Is(err, digest.ErrUnknownItem) {
				s.State.MarkPregenerated(itemID, date)
				continue
			}
			s.log.Warn("category build failed", "category", cat.Title, "error", err)
			continue
		}
		s.State.MarkPregenerated(itemID, date)
	}
}
