package server

import (
	"context"
	"testing"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/miniflux"
	"github.com/warreth/miniflux-epub-bridge/internal/testutil"
)

func newSchedulerServer(t *testing.T, now time.Time, mutate func(*config.Config)) (*Server, *testutil.Fake, string) {
	t.Helper()
	dir := t.TempDir()
	fake := testutil.NewFake()
	fake.SeedDemo(now)
	cfg := config.Defaults()
	cfg.Miniflux.URL = "http://miniflux.test"
	cfg.Miniflux.APIKey = "test-key"
	cfg.Access.LoginDisabled = true
	cfg.Digest.Timezone = "UTC"
	cfg.Digest.ScheduleTime = "06:30"
	cfg.Views.Categories = false
	cfg.Digest.IncludeImages = false
	if mutate != nil {
		mutate(cfg)
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Options{
		DataDir: dir,
		Version: "test-version",
		Now:     func() time.Time { return now },
		API:     func(config.Config) miniflux.API { return fake },
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, fake, dir
}

func TestSchedulerPregeneratesAfterScheduleTime(t *testing.T) {
	now := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	srv, _, dir := newSchedulerServer(t, now, nil)

	srv.schedulerTick(context.Background())

	if got := srv.State.PregeneratedOn("today"); got != "2026-12-11" {
		t.Fatalf("pregenerated date = %q, want 2026-12-11", got)
	}
	_ = dir
	if !srv.Cache.HasBytes("epub", "today", ".epub") {
		t.Fatal("today EPUB was not cached")
	}

	builds := 0
	for _, e := range srv.State.Events() {
		if e.Kind == "build" {
			builds++
		}
	}
	if builds != 1 {
		t.Fatalf("build events = %d, want 1", builds)
	}

	// A second tick on the same local date must not rebuild.
	srv.schedulerTick(context.Background())
	builds = 0
	for _, e := range srv.State.Events() {
		if e.Kind == "build" {
			builds++
		}
	}
	if builds != 1 {
		t.Fatalf("build events after second tick = %d, want 1", builds)
	}
}

func TestSchedulerSkipsBeforeScheduleTime(t *testing.T) {
	now := time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)
	srv, _, _ := newSchedulerServer(t, now, nil)

	srv.schedulerTick(context.Background())

	if got := srv.State.PregeneratedOn("today"); got != "" {
		t.Fatalf("pregenerated date = %q, want empty before schedule time", got)
	}
	if srv.Cache.HasBytes("epub", "today", ".epub") {
		t.Fatal("today EPUB was built before the schedule time")
	}
}
