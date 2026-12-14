package transfer

import (
	"slices"
	"sync"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
)

const (
	defaultMaxJobs = 1000
	defaultJobTTL  = 24 * time.Hour
)

// JobStore persists and retrieves playlist transfer jobs.
type JobStore interface {
	Create(job *domain.TransferJob) error
	Update(job *domain.TransferJob) error
	Get(id string) (*domain.TransferJob, bool)
	List() []*domain.TransferJob
}

// MemoryStore is a thread-safe in-memory JobStore with TTL and max-capacity eviction.
type MemoryStore struct {
	mu       sync.RWMutex
	jobs     map[string]*domain.TransferJob
	maxItems int
	ttl      time.Duration
	nowFunc  func() time.Time
}

// NewMemoryStore creates an in-memory JobStore with default retention (1000 jobs, 24h TTL).
func NewMemoryStore() *MemoryStore {
	return NewMemoryStoreWithOptions(defaultMaxJobs, defaultJobTTL)
}

// NewMemoryStoreWithOptions creates an in-memory JobStore with custom capacity and TTL.
func NewMemoryStoreWithOptions(maxItems int, ttl time.Duration) *MemoryStore {
	if maxItems <= 0 {
		maxItems = defaultMaxJobs
	}
	if ttl <= 0 {
		ttl = defaultJobTTL
	}
	return &MemoryStore{
		jobs:     make(map[string]*domain.TransferJob),
		maxItems: maxItems,
		ttl:      ttl,
		nowFunc:  func() time.Time { return time.Now().UTC() },
	}
}

func (s *MemoryStore) Create(job *domain.TransferJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFunc()
	s.pruneExpiredLocked(now)
	if _, exists := s.jobs[job.ID]; !exists && len(s.jobs) >= s.maxItems {
		s.evictOldestLocked()
	}

	s.jobs[job.ID] = cloneJob(job)
	return nil
}

func (s *MemoryStore) Update(job *domain.TransferJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[job.ID] = cloneJob(job)
	return nil
}

func (s *MemoryStore) Get(id string) (*domain.TransferJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.pruneExpiredLocked(s.nowFunc())
	job, ok := s.jobs[id]
	if !ok {
		return nil, false
	}
	return cloneJob(job), true
}

func (s *MemoryStore) List() []*domain.TransferJob {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.pruneExpiredLocked(s.nowFunc())
	out := make([]*domain.TransferJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		copied := cloneJob(job)
		copied.Matches = nil // omit per-track details in list view
		out = append(out, copied)
	}
	slices.SortFunc(out, func(a, b *domain.TransferJob) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	return out
}

func (s *MemoryStore) pruneExpiredLocked(now time.Time) {
	for id, job := range s.jobs {
		if job.CompletedAt != nil && now.Sub(*job.CompletedAt) > s.ttl {
			delete(s.jobs, id)
		}
	}
}

func (s *MemoryStore) evictOldestLocked() {
	var oldestFinishedID string
	var oldestFinishedAt time.Time
	var oldestAnyID string
	var oldestAnyAt time.Time

	for id, job := range s.jobs {
		if oldestAnyID == "" || job.CreatedAt.Before(oldestAnyAt) {
			oldestAnyID = id
			oldestAnyAt = job.CreatedAt
		}
		if job.CompletedAt != nil && (oldestFinishedID == "" || job.CreatedAt.Before(oldestFinishedAt)) {
			oldestFinishedID = id
			oldestFinishedAt = job.CreatedAt
		}
	}

	if oldestFinishedID != "" {
		delete(s.jobs, oldestFinishedID)
		return
	}
	if oldestAnyID != "" {
		delete(s.jobs, oldestAnyID)
	}
}

func cloneJob(job *domain.TransferJob) *domain.TransferJob {
	if job == nil {
		return nil
	}
	cp := *job
	if job.CompletedAt != nil {
		t := *job.CompletedAt
		cp.CompletedAt = &t
	}
	if job.Matches != nil {
		cp.Matches = make([]domain.TrackMatch, len(job.Matches))
		for i, m := range job.Matches {
			cp.Matches[i] = m
			if m.SourceTrack.Artists != nil {
				cp.Matches[i].SourceTrack.Artists = slices.Clone(m.SourceTrack.Artists)
			}
			if m.TargetTrack != nil {
				tt := *m.TargetTrack
				if tt.Artists != nil {
					tt.Artists = slices.Clone(tt.Artists)
				}
				cp.Matches[i].TargetTrack = &tt
			}
		}
	}
	return &cp
}
