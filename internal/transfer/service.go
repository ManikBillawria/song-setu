package transfer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/matcher"
	"github.com/manikbillawria/song-setu/internal/provider"
)

var (
	// ErrValidation indicates an invalid transfer request.
	ErrValidation = errors.New("invalid transfer request")
	// ErrJobNotFound indicates no job exists for the supplied ID.
	ErrJobNotFound = errors.New("transfer job not found")
)

const addTracksBatchSize = 50

// AuthResolver resolves stored connection references into active platform credentials.
type AuthResolver interface {
	ResolveAuth(ctx context.Context, platform domain.Platform, auth domain.PlatformAuth) (domain.PlatformAuth, error)
}

// Service orchestrates playlist reads, track matching, and target playlist writes.
type Service struct {
	registry       *provider.Registry
	matcher        *matcher.Matcher
	store          JobStore
	authResolver   AuthResolver
	logger         *slog.Logger
	maxConcurrency int
	jobTimeout     time.Duration
	baseCtx        context.Context
	cancelBase     context.CancelFunc
	wg             sync.WaitGroup
}

// NewService constructs a transfer Service.
func NewService(registry *provider.Registry, m *matcher.Matcher, store JobStore, logger *slog.Logger, maxConcurrency int, jobTimeout time.Duration) *Service {
	if maxConcurrency <= 0 {
		maxConcurrency = 5
	}
	if jobTimeout <= 0 {
		jobTimeout = 10 * time.Minute
	}
	if logger == nil {
		logger = slog.Default()
	}
	baseCtx, cancelBase := context.WithCancel(context.Background())
	return &Service{
		registry:       registry,
		matcher:        m,
		store:          store,
		logger:         logger,
		maxConcurrency: maxConcurrency,
		jobTimeout:     jobTimeout,
		baseCtx:        baseCtx,
		cancelBase:     cancelBase,
	}
}

// WithAuthResolver attaches an AuthResolver for resolving stored OAuth connection IDs.
func (s *Service) WithAuthResolver(r AuthResolver) *Service {
	s.authResolver = r
	return s
}

// Wait blocks until all background async transfer jobs complete.
func (s *Service) Wait() {
	s.wg.Wait()
}

// Shutdown waits for background jobs to finish until ctx expires, then cancels
// remaining async jobs and waits for clean exit.
func (s *Service) Shutdown(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.cancelBase()
		return nil
	case <-ctx.Done():
		s.cancelBase()
		<-done
		return ctx.Err()
	}
}

// Providers returns metadata about all registered platform adapters.
func (s *Service) Providers() []provider.Info {
	return s.registry.List()
}

// PreviewPlaylist fetches a playlist from a registered provider without transferring it.
func (s *Service) PreviewPlaylist(ctx context.Context, platform domain.Platform, auth domain.PlatformAuth, playlistRef string) (*domain.Playlist, error) {
	p, ok := s.registry.Get(platform)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported platform %q", ErrValidation, platform)
	}
	reader, ok := p.(provider.PlaylistReader)
	if !ok {
		return nil, fmt.Errorf("%w: platform %q cannot read playlists", provider.ErrUnsupported, platform)
	}
	resolvedAuth, err := s.resolveAuth(ctx, platform, auth)
	if err != nil {
		return nil, err
	}
	return reader.GetPlaylist(ctx, resolvedAuth, playlistRef)
}

// ListUserPlaylists lists existing playlists on a platform for the authenticated user.
func (s *Service) ListUserPlaylists(ctx context.Context, platform domain.Platform, auth domain.PlatformAuth) ([]domain.Playlist, error) {
	p, ok := s.registry.Get(platform)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported platform %q", ErrValidation, platform)
	}
	lister, ok := p.(provider.PlaylistLister)
	if !ok {
		return nil, fmt.Errorf("%w: platform %q cannot list user playlists", provider.ErrUnsupported, platform)
	}
	resolvedAuth, err := s.resolveAuth(ctx, platform, auth)
	if err != nil {
		return nil, err
	}
	return lister.ListPlaylists(ctx, resolvedAuth)
}

// StartTransfer validates the request and runs the transfer synchronously or asynchronously.
func (s *Service) StartTransfer(ctx context.Context, req domain.TransferRequest, synchronous bool) (*domain.TransferJob, error) {
	resolved, err := s.validateRequest(req)
	if err != nil {
		return nil, err
	}
	if _, err := s.resolveAuth(ctx, req.SourcePlatform, req.SourceAuth); err != nil {
		return nil, err
	}
	if _, err := s.resolveAuth(ctx, req.TargetPlatform, req.TargetAuth); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	job := &domain.TransferJob{
		ID:               newJobID(),
		Status:           domain.TransferStatusPending,
		SourcePlatform:   req.SourcePlatform,
		TargetPlatform:   req.TargetPlatform,
		SourcePlaylist:   req.SourcePlaylist,
		TargetPlaylistID: req.TargetPlaylistID,
		TargetPlaylist:   req.TargetPlaylistName,
		DryRun:           req.DryRun,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := s.store.Create(job); err != nil {
		return nil, fmt.Errorf("create transfer job: %w", err)
	}

	if synchronous {
		execErr := s.executeJob(ctx, job, req, resolved)
		latest, _ := s.store.Get(job.ID)
		if execErr != nil {
			return latest, execErr
		}
		return latest, nil
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		asyncCtx, cancel := context.WithTimeout(s.baseCtx, s.jobTimeout)
		defer cancel()
		if err := s.executeJob(asyncCtx, job, req, resolved); err != nil {
			s.logger.Warn("async transfer failed", "job_id", job.ID, "error", err)
		}
	}()

	latest, _ := s.store.Get(job.ID)
	return latest, nil
}

// GetJob retrieves a transfer job by ID.
func (s *Service) GetJob(id string) (*domain.TransferJob, error) {
	job, ok := s.store.Get(id)
	if !ok {
		return nil, ErrJobNotFound
	}
	return job, nil
}

// ListJobs returns all known transfer jobs ordered newest first.
func (s *Service) ListJobs() []*domain.TransferJob {
	return s.store.List()
}

type resolvedProviders struct {
	reader       provider.PlaylistReader
	search       provider.TrackSearcher
	writer       provider.PlaylistWriter
	targetReader provider.PlaylistReader
}

func (s *Service) validateRequest(req domain.TransferRequest) (resolvedProviders, error) {
	var out resolvedProviders

	if req.SourcePlatform == "" || req.TargetPlatform == "" {
		return out, fmt.Errorf("%w: source_platform and target_platform are required", ErrValidation)
	}
	if strings.TrimSpace(req.SourcePlaylist) == "" {
		return out, fmt.Errorf("%w: source_playlist is required", ErrValidation)
	}
	if strings.TrimSpace(req.TargetPlaylistID) != "" && strings.TrimSpace(req.TargetPlaylistName) != "" {
		return out, fmt.Errorf("%w: target_playlist_id and target_playlist_name cannot both be set", ErrValidation)
	}
	if req.MinConfidence < 0 || req.MinConfidence > 1 {
		return out, fmt.Errorf("%w: min_confidence must be between 0 and 1", ErrValidation)
	}

	src, ok := s.registry.Get(req.SourcePlatform)
	if !ok {
		return out, fmt.Errorf("%w: unknown source_platform %q", ErrValidation, req.SourcePlatform)
	}
	tgt, ok := s.registry.Get(req.TargetPlatform)
	if !ok {
		return out, fmt.Errorf("%w: unknown target_platform %q", ErrValidation, req.TargetPlatform)
	}

	reader, ok := src.(provider.PlaylistReader)
	if !ok {
		return out, fmt.Errorf("%w: source platform %q cannot read playlists", provider.ErrUnsupported, req.SourcePlatform)
	}
	searcher, ok := tgt.(provider.TrackSearcher)
	if !ok {
		return out, fmt.Errorf("%w: target platform %q cannot search tracks", provider.ErrUnsupported, req.TargetPlatform)
	}

	out.reader = reader
	out.search = searcher
	if tr, ok := tgt.(provider.PlaylistReader); ok {
		out.targetReader = tr
	}

	if !req.DryRun {
		writer, ok := tgt.(provider.PlaylistWriter)
		if !ok {
			return out, fmt.Errorf("%w: target platform %q does not support creating/modifying playlists", provider.ErrUnsupported, req.TargetPlatform)
		}
		if tgt.Info().Capabilities.RequiresWriteAuth && !hasAuth(req.TargetAuth) {
			return out, fmt.Errorf("%w: target_auth credentials are required for %q when dry_run is false", provider.ErrUnauthorized, req.TargetPlatform)
		}
		out.writer = writer
	}

	return out, nil
}

func (s *Service) executeJob(ctx context.Context, job *domain.TransferJob, req domain.TransferRequest, p resolvedProviders) error {
	fail := func(err error) error {
		now := time.Now().UTC()
		job.Status = domain.TransferStatusFailed
		job.Error = err.Error()
		job.UpdatedAt = now
		job.CompletedAt = &now
		_ = s.store.Update(job)
		return err
	}

	job.Status = domain.TransferStatusRunning
	job.UpdatedAt = time.Now().UTC()
	_ = s.store.Update(job)

	targetPlaylistID := strings.TrimSpace(req.TargetPlaylistID)
	existingTargetIDs := make(map[string]struct{})
	if targetPlaylistID != "" && p.targetReader != nil && (!req.DryRun || hasAuth(req.TargetAuth)) {
		targetAuth, err := s.resolveAuth(ctx, req.TargetPlatform, req.TargetAuth)
		if err != nil {
			return fail(fmt.Errorf("resolve target auth: %w", err))
		}
		existingTarget, err := p.targetReader.GetPlaylist(ctx, targetAuth, targetPlaylistID)
		if err != nil {
			return fail(fmt.Errorf("fetch target playlist: %w", err))
		}
		targetPlaylistID = existingTarget.ID
		job.TargetPlaylistID = existingTarget.ID
		job.TargetPlaylist = existingTarget.Name
		job.TargetURL = existingTarget.URL
		for _, tr := range existingTarget.Tracks {
			if tr.ID != "" {
				existingTargetIDs[tr.ID] = struct{}{}
			}
		}
		job.UpdatedAt = time.Now().UTC()
		_ = s.store.Update(job)
	}

	sourceAuth, err := s.resolveAuth(ctx, req.SourcePlatform, req.SourceAuth)
	if err != nil {
		return fail(fmt.Errorf("resolve source auth: %w", err))
	}
	sourcePlaylist, err := p.reader.GetPlaylist(ctx, sourceAuth, req.SourcePlaylist)
	if err != nil {
		return fail(fmt.Errorf("fetch source playlist: %w", err))
	}

	job.SourcePlaylistID = sourcePlaylist.ID
	if sourcePlaylist.Name != "" {
		job.SourcePlaylist = sourcePlaylist.Name
	}
	job.Summary.TotalTracks = len(sourcePlaylist.Tracks)
	job.UpdatedAt = time.Now().UTC()
	_ = s.store.Update(job)

	targetAuth, err := s.resolveAuth(ctx, req.TargetPlatform, req.TargetAuth)
	if err != nil {
		return fail(fmt.Errorf("resolve target auth: %w", err))
	}
	matches, err := s.matchTracks(ctx, p.search, targetAuth, sourcePlaylist.Tracks, req.MinConfidence)
	if err != nil {
		return fail(err)
	}

	var trackIDsToAdd []string
	seenTargetIDs := make(map[string]struct{})
	var summary domain.TransferSummary
	summary.TotalTracks = len(sourcePlaylist.Tracks)

	for i := range matches {
		m := &matches[i]
		if m.Status == domain.MatchStatusMatched && m.TargetTrack != nil {
			if req.Deduplicate {
				if _, exists := existingTargetIDs[m.TargetTrack.ID]; exists {
					m.Status = domain.MatchStatusSkipped
					m.Reason = "already exists in target playlist"
					summary.SkippedTracks++
					continue
				}
				if _, dup := seenTargetIDs[m.TargetTrack.ID]; dup {
					m.Status = domain.MatchStatusSkipped
					m.Reason = "duplicate target track"
					summary.SkippedTracks++
					continue
				}
			}
			seenTargetIDs[m.TargetTrack.ID] = struct{}{}
			summary.MatchedTracks++
			trackIDsToAdd = append(trackIDsToAdd, m.TargetTrack.ID)
		} else {
			summary.UnmatchedTracks++
		}
	}

	if !req.DryRun {
		writeAuth, err := s.resolveAuth(ctx, req.TargetPlatform, req.TargetAuth)
		if err != nil {
			return fail(fmt.Errorf("resolve target auth: %w", err))
		}
		if targetPlaylistID == "" {
			targetName := strings.TrimSpace(req.TargetPlaylistName)
			if targetName == "" {
				targetName = sourcePlaylist.Name
			}
			if targetName == "" {
				targetName = "Transferred Playlist"
			}
			targetDesc := strings.TrimSpace(req.TargetDescription)
			if targetDesc == "" {
				targetDesc = fmt.Sprintf("Transferred from %s via song-setu", req.SourcePlatform)
			}
			isPublic := false
			if req.TargetPublic != nil {
				isPublic = *req.TargetPublic
			}

			created, err := p.writer.CreatePlaylist(ctx, writeAuth, targetName, targetDesc, isPublic)
			if err != nil {
				return fail(fmt.Errorf("create target playlist: %w", err))
			}
			targetPlaylistID = created.ID
			job.TargetPlaylist = created.Name
			job.TargetURL = created.URL
		}
		job.TargetPlaylistID = targetPlaylistID

		for start := 0; start < len(trackIDsToAdd); start += addTracksBatchSize {
			end := min(start+addTracksBatchSize, len(trackIDsToAdd))
			batch := trackIDsToAdd[start:end]
			if err := p.writer.AddTracks(ctx, writeAuth, targetPlaylistID, batch); err != nil {
				return fail(fmt.Errorf("add tracks to target playlist: %w", err))
			}
			summary.AddedTracks += len(batch)
		}
	}

	now := time.Now().UTC()
	job.Status = domain.TransferStatusCompleted
	job.Summary = summary
	job.Matches = matches
	job.UpdatedAt = now
	job.CompletedAt = &now
	_ = s.store.Update(job)

	return nil
}

func (s *Service) matchTracks(ctx context.Context, searcher provider.TrackSearcher, auth domain.PlatformAuth, tracks []domain.Track, minConfidence float64) ([]domain.TrackMatch, error) {
	matches := make([]domain.TrackMatch, len(tracks))
	if len(tracks) == 0 {
		return matches, nil
	}

	sem := make(chan struct{}, s.maxConcurrency)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var fatalErr error

	for idx, tr := range tracks {
		wg.Add(1)
		go func(i int, track domain.Track) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				errMu.Lock()
				if fatalErr == nil {
					fatalErr = ctx.Err()
				}
				errMu.Unlock()
				return
			}

			candidates, err := searcher.SearchTrack(ctx, auth, track)
			if err != nil {
				if errors.Is(err, provider.ErrUnauthorized) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					errMu.Lock()
					if fatalErr == nil {
						fatalErr = fmt.Errorf("search track %q: %w", track.Title, err)
					}
					errMu.Unlock()
					return
				}
				matches[i] = domain.TrackMatch{
					SourceTrack: track,
					Status:      domain.MatchStatusUnmatched,
					Reason:      fmt.Sprintf("search error: %v", err),
				}
				return
			}

			res := s.matcher.BestMatch(track, candidates, minConfidence)
			if res.Candidate == nil {
				matches[i] = domain.TrackMatch{
					SourceTrack: track,
					Status:      domain.MatchStatusUnmatched,
					Confidence:  res.Confidence,
					Reason:      res.Reason,
				}
				return
			}

			matches[i] = domain.TrackMatch{
				SourceTrack: track,
				TargetTrack: res.Candidate,
				Status:      domain.MatchStatusMatched,
				Confidence:  res.Confidence,
				Reason:      res.Reason,
			}
		}(idx, tr)
	}

	wg.Wait()
	if fatalErr != nil {
		return nil, fatalErr
	}
	return matches, nil
}

func (s *Service) resolveAuth(ctx context.Context, platform domain.Platform, auth domain.PlatformAuth) (domain.PlatformAuth, error) {
	if strings.TrimSpace(auth.ConnectionID) == "" {
		return auth, nil
	}
	if s.authResolver == nil {
		return domain.PlatformAuth{}, fmt.Errorf("%w: connection_id authentication is not enabled", provider.ErrUnauthorized)
	}
	return s.authResolver.ResolveAuth(ctx, platform, auth)
}

func hasAuth(auth domain.PlatformAuth) bool {
	return strings.TrimSpace(auth.ConnectionID) != "" ||
		strings.TrimSpace(auth.AccessToken) != "" ||
		strings.TrimSpace(auth.Cookie) != "" ||
		strings.TrimSpace(auth.APIKey) != "" ||
		len(auth.Headers) > 0
}

func newJobID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("job-%d", time.Now().UnixNano())
	}
	return "tr_" + hex.EncodeToString(b[:])
}
