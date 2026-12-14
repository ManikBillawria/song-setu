package domain

import (
	"log/slog"
	"time"
)

// Platform identifies a music streaming service.
type Platform string

const (
	PlatformJioSaavn Platform = "jiosaavn"
	PlatformYTMusic  Platform = "ytmusic"
)

// Track is the canonical representation of a song across platforms.
type Track struct {
	ID          string   `json:"id"`
	Platform    Platform `json:"platform"`
	Title       string   `json:"title"`
	Artists     []string `json:"artists"`
	Album       string   `json:"album,omitempty"`
	DurationSec int      `json:"duration_sec,omitempty"`
	ISRC        string   `json:"isrc,omitempty"`
	URL         string   `json:"url,omitempty"`
}

// Playlist is the canonical representation of a playlist across platforms.
type Playlist struct {
	ID          string   `json:"id"`
	Platform    Platform `json:"platform"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	Public      bool     `json:"public"`
	URL         string   `json:"url,omitempty"`
	TrackCount  int      `json:"track_count,omitempty"`
	Tracks      []Track  `json:"tracks,omitempty"`
}

// MatchStatus describes the outcome of matching a single source track on the target platform.
type MatchStatus string

const (
	MatchStatusMatched   MatchStatus = "matched"
	MatchStatusUnmatched MatchStatus = "unmatched"
	MatchStatusSkipped   MatchStatus = "skipped"
)

// TrackMatch records how a source track resolved on the target platform.
type TrackMatch struct {
	SourceTrack Track       `json:"source_track"`
	TargetTrack *Track      `json:"target_track,omitempty"`
	Status      MatchStatus `json:"status"`
	Confidence  float64     `json:"confidence"`
	Reason      string      `json:"reason,omitempty"`
}

// TransferStatus represents the lifecycle state of a playlist transfer job.
type TransferStatus string

const (
	TransferStatusPending   TransferStatus = "pending"
	TransferStatusRunning   TransferStatus = "running"
	TransferStatusCompleted TransferStatus = "completed"
	TransferStatusFailed    TransferStatus = "failed"
)

// PlatformAuth carries per-request credentials or a stored OAuth connection reference.
type PlatformAuth struct {
	ConnectionID string            `json:"connection_id,omitempty"`
	AccessToken  string            `json:"access_token,omitempty"`
	APIKey       string            `json:"api_key,omitempty"`
	Cookie       string            `json:"cookie,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
}

// LogValue redacts credentials if PlatformAuth is ever passed to slog.
func (a PlatformAuth) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Bool("has_connection_id", a.ConnectionID != ""),
		slog.Bool("has_access_token", a.AccessToken != ""),
		slog.Bool("has_api_key", a.APIKey != ""),
		slog.Bool("has_cookie", a.Cookie != ""),
		slog.Int("header_count", len(a.Headers)),
	)
}

// TransferRequest specifies a playlist transfer from a source platform to a target platform.
type TransferRequest struct {
	SourcePlatform     Platform     `json:"source_platform"`
	TargetPlatform     Platform     `json:"target_platform"`
	SourcePlaylist     string       `json:"source_playlist"`
	TargetPlaylistID   string       `json:"target_playlist_id,omitempty"`
	TargetPlaylistName string       `json:"target_playlist_name,omitempty"`
	TargetDescription  string       `json:"target_description,omitempty"`
	TargetPublic       *bool        `json:"target_public,omitempty"`
	DryRun             bool         `json:"dry_run,omitempty"`
	Deduplicate        bool         `json:"deduplicate,omitempty"`
	MinConfidence      float64      `json:"min_confidence,omitempty"`
	SourceAuth         PlatformAuth `json:"source_auth,omitempty"`
	TargetAuth         PlatformAuth `json:"target_auth,omitempty"`
}

// TransferSummary aggregates counts for a transfer job.
type TransferSummary struct {
	TotalTracks     int `json:"total_tracks"`
	MatchedTracks   int `json:"matched_tracks"`
	UnmatchedTracks int `json:"unmatched_tracks"`
	SkippedTracks   int `json:"skipped_tracks"`
	AddedTracks     int `json:"added_tracks"`
}

// TransferJob tracks the state, progress, and results of a playlist transfer.
type TransferJob struct {
	ID               string          `json:"id"`
	Status           TransferStatus  `json:"status"`
	SourcePlatform   Platform        `json:"source_platform"`
	TargetPlatform   Platform        `json:"target_platform"`
	SourcePlaylistID string          `json:"source_playlist_id,omitempty"`
	SourcePlaylist   string          `json:"source_playlist"`
	TargetPlaylistID string          `json:"target_playlist_id,omitempty"`
	TargetPlaylist   string          `json:"target_playlist,omitempty"`
	TargetURL        string          `json:"target_url,omitempty"`
	DryRun           bool            `json:"dry_run"`
	Summary          TransferSummary `json:"summary"`
	Matches          []TrackMatch    `json:"matches,omitempty"`
	Error            string          `json:"error,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	CompletedAt      *time.Time      `json:"completed_at,omitempty"`
}
