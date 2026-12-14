package provider

import (
	"context"
	"errors"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
)

var (
	// ErrUnsupported indicates a provider does not support the requested operation.
	ErrUnsupported = errors.New("operation not supported by provider")
	// ErrUnauthorized indicates missing or invalid credentials for the provider.
	ErrUnauthorized = errors.New("provider authentication required or invalid")
	// ErrNotFound indicates the requested playlist or track could not be found.
	ErrNotFound = errors.New("resource not found")
	// ErrRateLimited indicates the upstream provider rate-limited the request.
	ErrRateLimited = errors.New("provider rate limit exceeded")
	// ErrInvalidInput indicates a malformed playlist ID, URL, or parameter.
	ErrInvalidInput = errors.New("invalid provider input")
)

// Capabilities describes what operations a platform provider supports.
type Capabilities struct {
	CanReadPlaylist   bool `json:"can_read_playlist"`
	CanListPlaylists  bool `json:"can_list_playlists"`
	CanWritePlaylist  bool `json:"can_write_playlist"`
	CanSearchTrack    bool `json:"can_search_track"`
	CanOAuthLogin     bool `json:"can_oauth_login"`
	RequiresWriteAuth bool `json:"requires_write_auth"`
}

// Info describes a registered provider for discovery endpoints.
type Info struct {
	Platform     domain.Platform `json:"platform"`
	DisplayName  string          `json:"display_name"`
	Capabilities Capabilities    `json:"capabilities"`
	AuthMethods  []string        `json:"auth_methods"`
}

// Provider is the minimal contract every music platform adapter must implement.
// Adapters opt into reading, searching, and writing by implementing
// PlaylistReader, TrackSearcher, and PlaylistWriter respectively.
type Provider interface {
	Info() Info
}

// PlaylistReader reads playlist metadata and tracks from a platform.
type PlaylistReader interface {
	Provider
	GetPlaylist(ctx context.Context, auth domain.PlatformAuth, playlistRef string) (*domain.Playlist, error)
}

// PlaylistLister lists playlists available in a user's account on a platform.
type PlaylistLister interface {
	Provider
	ListPlaylists(ctx context.Context, auth domain.PlatformAuth) ([]domain.Playlist, error)
}

// TrackSearcher searches for candidate tracks on a platform.
type TrackSearcher interface {
	Provider
	SearchTrack(ctx context.Context, auth domain.PlatformAuth, track domain.Track) ([]domain.Track, error)
}

// PlaylistWriter creates playlists and appends tracks on a platform.
type PlaylistWriter interface {
	Provider
	CreatePlaylist(ctx context.Context, auth domain.PlatformAuth, name, description string, public bool) (*domain.Playlist, error)
	AddTracks(ctx context.Context, auth domain.PlatformAuth, playlistID string, trackIDs []string) error
}

// OAuthToken holds tokens issued by an OAuth 2.0 authorization server.
type OAuthToken struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	TokenType    string    `json:"token_type,omitempty"`
	Scope        string    `json:"scope,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
}

// OAuthProvider is implemented by platforms that support interactive browser OAuth 2.0 login.
type OAuthProvider interface {
	Provider
	OAuthConfigured() bool
	AuthURL(state, codeChallenge, redirectURI string) (string, error)
	ExchangeCode(ctx context.Context, code, codeVerifier, redirectURI string) (*OAuthToken, error)
	RefreshToken(ctx context.Context, refreshToken string) (*OAuthToken, error)
}

// CapabilitiesOf derives capability flags from the interfaces a provider implements.
func CapabilitiesOf(p Provider) Capabilities {
	info := p.Info()
	_, canRead := p.(PlaylistReader)
	_, canList := p.(PlaylistLister)
	_, canSearch := p.(TrackSearcher)
	_, canWrite := p.(PlaylistWriter)
	var canOAuth bool
	if op, ok := p.(OAuthProvider); ok {
		canOAuth = op.OAuthConfigured()
	}
	return Capabilities{
		CanReadPlaylist:   canRead,
		CanListPlaylists:  canList,
		CanSearchTrack:    canSearch,
		CanWritePlaylist:  canWrite,
		CanOAuthLogin:     canOAuth,
		RequiresWriteAuth: info.Capabilities.RequiresWriteAuth,
	}
}
