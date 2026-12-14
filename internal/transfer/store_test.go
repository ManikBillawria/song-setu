package transfer

import (
	"fmt"
	"testing"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
)

func TestMemoryStore_TTLEvictionAndCapacity(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStoreWithOptions(2, time.Hour)
	store.nowFunc = func() time.Time { return now }

	doneAt := now.Add(-2 * time.Hour)
	expiredJob := &domain.TransferJob{
		ID:          "expired",
		Status:      domain.TransferStatusCompleted,
		CreatedAt:   now.Add(-3 * time.Hour),
		CompletedAt: &doneAt,
	}
	if err := store.Create(expiredJob); err != nil {
		t.Fatalf("Create expiredJob: %v", err)
	}

	// Expired job should be pruned on Get/List.
	if _, ok := store.Get("expired"); ok {
		t.Fatal("expected expired job to be pruned")
	}

	// Capacity = 2: add running job + finished job, then a 3rd job should evict the finished job first.
	finishedAt := now.Add(-5 * time.Minute)
	runningJob := &domain.TransferJob{
		ID:        "running",
		Status:    domain.TransferStatusRunning,
		CreatedAt: now.Add(-10 * time.Minute),
	}
	finishedJob := &domain.TransferJob{
		ID:          "finished",
		Status:      domain.TransferStatusCompleted,
		CreatedAt:   now.Add(-6 * time.Minute),
		CompletedAt: &finishedAt,
		Matches: []domain.TrackMatch{
			{SourceTrack: domain.Track{Title: "Song", Artists: []string{"Artist"}}},
		},
	}
	newestJob := &domain.TransferJob{
		ID:        "newest",
		Status:    domain.TransferStatusPending,
		CreatedAt: now,
	}

	_ = store.Create(runningJob)
	_ = store.Create(finishedJob)

	// Defensive cloning check: mutating caller struct must not affect stored copy.
	finishedJob.Matches[0].SourceTrack.Artists[0] = "Mutated"
	gotFinished, ok := store.Get("finished")
	if !ok || gotFinished.Matches[0].SourceTrack.Artists[0] != "Artist" {
		t.Fatalf("expected defensive clone on store, got %+v", gotFinished)
	}

	_ = store.Create(newestJob)

	if _, ok := store.Get("finished"); ok {
		t.Fatal("expected oldest completed job to be evicted at capacity")
	}
	if _, ok := store.Get("running"); !ok {
		t.Fatal("expected running job to be retained over completed job")
	}
	if _, ok := store.Get("newest"); !ok {
		t.Fatal("expected newest job to exist")
	}

	// List omits Matches and returns newest first.
	list := store.List()
	if len(list) != 2 || list[0].ID != "newest" || list[1].ID != "running" {
		t.Fatalf("unexpected list order: %+v", list)
	}
	for _, j := range list {
		if j.Matches != nil {
			t.Fatalf("expected Matches omitted in List, got %v", fmt.Sprintf("%+v", j.Matches))
		}
	}
}
