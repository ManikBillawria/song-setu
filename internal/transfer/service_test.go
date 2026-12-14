package transfer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/matcher"
	"github.com/manikbillawria/song-setu/internal/provider"
)

type readSearchStub struct {
	info      provider.Info
	playlists map[string]*domain.Playlist
	getFunc   func(ctx context.Context, ref string) (*domain.Playlist, error)
}

func (s *readSearchStub) Info() provider.Info { return s.info }

func (s *readSearchStub) GetPlaylist(ctx context.Context, _ domain.PlatformAuth, ref string) (*domain.Playlist, error) {
	if s.getFunc != nil {
		return s.getFunc(ctx, ref)
	}
	pl, ok := s.playlists[ref]
	if !ok {
		return nil, provider.ErrNotFound
	}
	return pl, nil
}

func (s *readSearchStub) SearchTrack(_ context.Context, _ domain.PlatformAuth, _ domain.Track) ([]domain.Track, error) {
	return nil, nil
}

type fullStub struct {
	readSearchStub
	userPlaylists []domain.Playlist
	searchFunc    func(track domain.Track) []domain.Track
	createdName   string
	addedIDs      []string
}

func (s *fullStub) ListPlaylists(_ context.Context, _ domain.PlatformAuth) ([]domain.Playlist, error) {
	return s.userPlaylists, nil
}

func (s *fullStub) SearchTrack(_ context.Context, _ domain.PlatformAuth, track domain.Track) ([]domain.Track, error) {
	if s.searchFunc == nil {
		return nil, nil
	}
	return s.searchFunc(track), nil
}

func (s *fullStub) CreatePlaylist(_ context.Context, _ domain.PlatformAuth, name, _ string, public bool) (*domain.Playlist, error) {
	s.createdName = name
	return &domain.Playlist{
		ID:       "target-pl-1",
		Platform: s.info.Platform,
		Name:     name,
		Public:   public,
		URL:      "https://example.com/playlist/target-pl-1",
	}, nil
}

func (s *fullStub) AddTracks(_ context.Context, _ domain.PlatformAuth, _ string, trackIDs []string) error {
	s.addedIDs = append(s.addedIDs, trackIDs...)
	return nil
}

func setupTestService() (*Service, *readSearchStub, *fullStub) {
	src := &readSearchStub{
		info: provider.Info{
			Platform:    domain.PlatformJioSaavn,
			DisplayName: "JioSaavn",
		},
		playlists: map[string]*domain.Playlist{
			"pl-1": {
				ID:       "pl-1",
				Platform: domain.PlatformJioSaavn,
				Name:     "Roadtrip",
				Tracks: []domain.Track{
					{ID: "s1", Platform: domain.PlatformJioSaavn, Title: "Ilahi", Artists: []string{"Arijit Singh"}, DurationSec: 229},
					{ID: "s2", Platform: domain.PlatformJioSaavn, Title: "Ilahi (Reprise)", Artists: []string{"Arijit Singh"}, DurationSec: 229},
					{ID: "s3", Platform: domain.PlatformJioSaavn, Title: "Obscure Track", Artists: []string{"Unknown"}, DurationSec: 180},
				},
			},
		},
	}

	tgt := &fullStub{
		readSearchStub: readSearchStub{
			info: provider.Info{
				Platform:    domain.PlatformYTMusic,
				DisplayName: "YouTube Music",
				Capabilities: provider.Capabilities{
					RequiresWriteAuth: true,
				},
			},
			playlists: map[string]*domain.Playlist{
				"existing-pl": {
					ID:       "existing-pl",
					Platform: domain.PlatformYTMusic,
					Name:     "Existing YT Mix",
					URL:      "https://music.youtube.com/playlist?list=existing-pl",
					Tracks: []domain.Track{
						{ID: "yt-ilahi", Title: "Ilahi"},
					},
				},
			},
		},
		userPlaylists: []domain.Playlist{
			{ID: "existing-pl", Platform: domain.PlatformYTMusic, Name: "Existing YT Mix", TrackCount: 1},
		},
		searchFunc: func(track domain.Track) []domain.Track {
			if track.ID == "s1" || track.ID == "s2" {
				return []domain.Track{
					{ID: "yt-ilahi", Platform: domain.PlatformYTMusic, Title: "Ilahi", Artists: []string{"Arijit Singh"}, DurationSec: 229},
				}
			}
			if track.ID == "s4" {
				return []domain.Track{
					{ID: "yt-new", Platform: domain.PlatformYTMusic, Title: "Nadaan Parinde", Artists: []string{"Mohit Chauhan"}, DurationSec: 386},
				}
			}
			return nil
		},
	}

	reg := provider.NewRegistry()
	_ = reg.Register(src)
	_ = reg.Register(tgt)

	svc := NewService(reg, matcher.New(0.6), NewMemoryStore(), nil, 3, 10*time.Minute)
	return svc, src, tgt
}

func TestStartTransfer_SyncAndDeduplicate(t *testing.T) {
	svc, _, tgt := setupTestService()

	job, err := svc.StartTransfer(context.Background(), domain.TransferRequest{
		SourcePlatform: domain.PlatformJioSaavn,
		TargetPlatform: domain.PlatformYTMusic,
		SourcePlaylist: "pl-1",
		Deduplicate:    true,
		TargetAuth:     domain.PlatformAuth{AccessToken: "tok"},
	}, true)
	if err != nil {
		t.Fatalf("StartTransfer failed: %v", err)
	}

	if job.Status != domain.TransferStatusCompleted {
		t.Fatalf("expected completed, got %s (%s)", job.Status, job.Error)
	}
	if tgt.createdName != "Roadtrip" {
		t.Fatalf("expected created playlist 'Roadtrip', got %q", tgt.createdName)
	}
	if len(tgt.addedIDs) != 1 || tgt.addedIDs[0] != "yt-ilahi" {
		t.Fatalf("expected 1 deduplicated track added, got %v", tgt.addedIDs)
	}
	if job.Summary.TotalTracks != 3 || job.Summary.MatchedTracks != 1 || job.Summary.SkippedTracks != 1 || job.Summary.UnmatchedTracks != 1 || job.Summary.AddedTracks != 1 {
		t.Fatalf("unexpected summary: %+v", job.Summary)
	}
}

func TestStartTransfer_DryRunSkipsWriteAndAuth(t *testing.T) {
	svc, _, tgt := setupTestService()

	job, err := svc.StartTransfer(context.Background(), domain.TransferRequest{
		SourcePlatform: domain.PlatformJioSaavn,
		TargetPlatform: domain.PlatformYTMusic,
		SourcePlaylist: "pl-1",
		DryRun:         true,
	}, true)
	if err != nil {
		t.Fatalf("DryRun transfer failed: %v", err)
	}
	if tgt.createdName != "" || len(tgt.addedIDs) != 0 {
		t.Fatalf("expected no writes in dry_run mode, created=%q added=%v", tgt.createdName, tgt.addedIDs)
	}
	if job.Summary.MatchedTracks != 2 || job.Summary.AddedTracks != 0 {
		t.Fatalf("unexpected dry_run summary: %+v", job.Summary)
	}
}

func TestStartTransfer_ValidationCases(t *testing.T) {
	svc, _, _ := setupTestService()

	tests := []struct {
		name    string
		req     domain.TransferRequest
		wantErr error
	}{
		{
			name:    "missing_platforms",
			req:     domain.TransferRequest{SourcePlaylist: "pl-1"},
			wantErr: ErrValidation,
		},
		{
			name:    "missing_source_playlist",
			req:     domain.TransferRequest{SourcePlatform: domain.PlatformJioSaavn, TargetPlatform: domain.PlatformYTMusic},
			wantErr: ErrValidation,
		},
		{
			name:    "invalid_confidence",
			req:     domain.TransferRequest{SourcePlatform: domain.PlatformJioSaavn, TargetPlatform: domain.PlatformYTMusic, SourcePlaylist: "pl-1", MinConfidence: 1.2},
			wantErr: ErrValidation,
		},
		{
			name:    "missing_write_auth",
			req:     domain.TransferRequest{SourcePlatform: domain.PlatformJioSaavn, TargetPlatform: domain.PlatformYTMusic, SourcePlaylist: "pl-1"},
			wantErr: provider.ErrUnauthorized,
		},
		{
			name:    "unsupported_target_write",
			req:     domain.TransferRequest{SourcePlatform: domain.PlatformYTMusic, TargetPlatform: domain.PlatformJioSaavn, SourcePlaylist: "pl-1", TargetAuth: domain.PlatformAuth{AccessToken: "tok"}},
			wantErr: provider.ErrUnsupported,
		},
		{
			name:    "mutually_exclusive_target_id_and_name",
			req:     domain.TransferRequest{SourcePlatform: domain.PlatformJioSaavn, TargetPlatform: domain.PlatformYTMusic, SourcePlaylist: "pl-1", TargetPlaylistID: "existing-pl", TargetPlaylistName: "New Name", TargetAuth: domain.PlatformAuth{AccessToken: "tok"}},
			wantErr: ErrValidation,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.StartTransfer(context.Background(), tc.req, false)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestShutdown_CancelsHungAsyncJobs(t *testing.T) {
	svc, src, _ := setupTestService()
	started := make(chan struct{})
	src.getFunc = func(ctx context.Context, _ string) (*domain.Playlist, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	job, err := svc.StartTransfer(context.Background(), domain.TransferRequest{
		SourcePlatform: domain.PlatformJioSaavn,
		TargetPlatform: domain.PlatformYTMusic,
		SourcePlaylist: "slow",
		DryRun:         true,
	}, false)
	if err != nil {
		t.Fatalf("async StartTransfer failed: %v", err)
	}
	<-started

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := svc.Shutdown(shutdownCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on hung job shutdown, got %v", err)
	}

	got, err := svc.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if got.Status != domain.TransferStatusFailed {
		t.Fatalf("expected cancelled job to fail cleanly, got %s", got.Status)
	}
}

func TestStartTransfer_ExistingTargetPlaylistAndDedup(t *testing.T) {
	svc, src, tgt := setupTestService()
	src.playlists["pl-existing-test"] = &domain.Playlist{
		ID:       "pl-existing-test",
		Platform: domain.PlatformJioSaavn,
		Name:     "Source Mix",
		Tracks: []domain.Track{
			{ID: "s1", Platform: domain.PlatformJioSaavn, Title: "Ilahi", Artists: []string{"Arijit Singh"}, DurationSec: 229},
			{ID: "s4", Platform: domain.PlatformJioSaavn, Title: "Nadaan Parinde", Artists: []string{"Mohit Chauhan"}, DurationSec: 386},
		},
	}

	pls, err := svc.ListUserPlaylists(context.Background(), domain.PlatformYTMusic, domain.PlatformAuth{AccessToken: "tok"})
	if err != nil || len(pls) != 1 || pls[0].ID != "existing-pl" {
		t.Fatalf("ListUserPlaylists failed: pls=%+v err=%v", pls, err)
	}
	if _, err := svc.ListUserPlaylists(context.Background(), domain.PlatformJioSaavn, domain.PlatformAuth{}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported for JioSaavn ListUserPlaylists, got %v", err)
	}

	job, err := svc.StartTransfer(context.Background(), domain.TransferRequest{
		SourcePlatform:   domain.PlatformJioSaavn,
		TargetPlatform:   domain.PlatformYTMusic,
		SourcePlaylist:   "pl-existing-test",
		TargetPlaylistID: "existing-pl",
		Deduplicate:      true,
		TargetAuth:       domain.PlatformAuth{AccessToken: "tok"},
	}, true)
	if err != nil {
		t.Fatalf("StartTransfer to existing playlist failed: %v", err)
	}

	if tgt.createdName != "" {
		t.Fatalf("expected CreatePlaylist NOT to be called, got %q", tgt.createdName)
	}
	if job.TargetPlaylist != "Existing YT Mix" || job.TargetPlaylistID != "existing-pl" {
		t.Fatalf("expected existing target playlist metadata on job, got %+v", job)
	}
	if len(tgt.addedIDs) != 1 || tgt.addedIDs[0] != "yt-new" {
		t.Fatalf("expected only yt-new added (yt-ilahi already in target), got %v", tgt.addedIDs)
	}
	if job.Summary.SkippedTracks != 1 || job.Summary.MatchedTracks != 1 || job.Summary.AddedTracks != 1 {
		t.Fatalf("unexpected summary: %+v", job.Summary)
	}
	if job.Matches[0].Reason != "already exists in target playlist" {
		t.Fatalf("unexpected skip reason: %+v", job.Matches[0])
	}
}
