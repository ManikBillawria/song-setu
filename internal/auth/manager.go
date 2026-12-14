package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/provider"
)

const (
	pendingStateTTL     = 10 * time.Minute
	defaultSessionTTL   = 7 * 24 * time.Hour
	defaultMaxSessions  = 1000
	refreshSafetyWindow = 60 * time.Second
)

// ConnectionInfo is the non-secret summary of an authenticated platform connection.
type ConnectionInfo struct {
	ConnectionID    string          `json:"connection_id"`
	Platform        domain.Platform `json:"platform"`
	Scope           string          `json:"scope,omitempty"`
	ExpiresAt       time.Time       `json:"expires_at,omitempty"`
	HasRefreshToken bool            `json:"has_refresh_token"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type storedConnection struct {
	info  ConnectionInfo
	token provider.OAuthToken
}

type pendingAuth struct {
	platform     domain.Platform
	codeVerifier string
	redirectURI  string
	expiresAt    time.Time
}

// Manager coordinates OAuth 2.0 PKCE logins, connection storage, and token refresh.
type Manager struct {
	registry    *provider.Registry
	sessionTTL  time.Duration
	maxSessions int
	nowFunc     func() time.Time

	mu          sync.Mutex
	pending     map[string]pendingAuth
	connections map[string]*storedConnection
	refreshMu   sync.Mutex
}

// NewManager constructs an OAuth auth Manager backed by an in-memory connection store.
func NewManager(registry *provider.Registry, sessionTTL time.Duration) *Manager {
	if sessionTTL <= 0 {
		sessionTTL = defaultSessionTTL
	}
	return &Manager{
		registry:    registry,
		sessionTTL:  sessionTTL,
		maxSessions: defaultMaxSessions,
		nowFunc:     func() time.Time { return time.Now().UTC() },
		pending:     make(map[string]pendingAuth),
		connections: make(map[string]*storedConnection),
	}
}

// BeginLogin creates a PKCE challenge + CSRF state and returns the provider's login URL.
func (m *Manager) BeginLogin(platform domain.Platform, redirectURI string) (authURL, state string, err error) {
	oauthProvider, err := m.oauthProvider(platform)
	if err != nil {
		return "", "", err
	}

	state, err = randomBase64URL(24)
	if err != nil {
		return "", "", fmt.Errorf("generate oauth state: %w", err)
	}
	verifier, err := randomBase64URL(32)
	if err != nil {
		return "", "", fmt.Errorf("generate pkce verifier: %w", err)
	}
	challenge := pkceChallengeS256(verifier)

	urlStr, err := oauthProvider.AuthURL(state, challenge, redirectURI)
	if err != nil {
		return "", "", err
	}

	now := m.nowFunc()
	m.mu.Lock()
	m.prunePendingLocked(now)
	m.pending[state] = pendingAuth{
		platform:     platform,
		codeVerifier: verifier,
		redirectURI:  strings.TrimSpace(redirectURI),
		expiresAt:    now.Add(pendingStateTTL),
	}
	m.mu.Unlock()

	return urlStr, state, nil
}

// CompleteCallback verifies state, exchanges the authorization code, and stores the connection.
func (m *Manager) CompleteCallback(ctx context.Context, platform domain.Platform, state, code, oauthErr string) (*ConnectionInfo, error) {
	if strings.TrimSpace(oauthErr) != "" {
		return nil, fmt.Errorf("%w: oauth provider denied login: %s", provider.ErrUnauthorized, oauthErr)
	}
	if strings.TrimSpace(state) == "" || strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("%w: missing state or authorization code", provider.ErrInvalidInput)
	}

	oauthProvider, err := m.oauthProvider(platform)
	if err != nil {
		return nil, err
	}

	now := m.nowFunc()
	m.mu.Lock()
	m.prunePendingLocked(now)
	pending, ok := m.pending[state]
	if ok {
		delete(m.pending, state)
	}
	m.mu.Unlock()

	if !ok || pending.platform != platform || now.After(pending.expiresAt) {
		return nil, fmt.Errorf("%w: invalid or expired oauth state", provider.ErrUnauthorized)
	}

	tok, err := oauthProvider.ExchangeCode(ctx, code, pending.codeVerifier, pending.redirectURI)
	if err != nil {
		return nil, err
	}

	connID := newConnectionID()
	stored := &storedConnection{
		info: ConnectionInfo{
			ConnectionID:    connID,
			Platform:        platform,
			Scope:           tok.Scope,
			ExpiresAt:       tok.ExpiresAt,
			HasRefreshToken: tok.RefreshToken != "",
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		token: *tok,
	}

	m.mu.Lock()
	m.pruneConnectionsLocked(now)
	if len(m.connections) >= m.maxSessions {
		m.evictOldestConnectionLocked()
	}
	m.connections[connID] = stored
	m.mu.Unlock()

	infoCopy := stored.info
	return &infoCopy, nil
}

// ResolveAuth resolves ConnectionID references into an active AccessToken, refreshing if needed.
func (m *Manager) ResolveAuth(ctx context.Context, platform domain.Platform, auth domain.PlatformAuth) (domain.PlatformAuth, error) {
	connID := strings.TrimSpace(auth.ConnectionID)
	if connID == "" {
		return auth, nil
	}

	now := m.nowFunc()
	m.mu.Lock()
	m.pruneConnectionsLocked(now)
	sc, ok := m.connections[connID]
	var connPlatform domain.Platform
	var tok provider.OAuthToken
	if ok {
		connPlatform = sc.info.Platform
		tok = sc.token
	}
	m.mu.Unlock()

	if !ok {
		return domain.PlatformAuth{}, fmt.Errorf("%w: unknown or expired connection_id %q", provider.ErrUnauthorized, connID)
	}
	if connPlatform != platform {
		return domain.PlatformAuth{}, fmt.Errorf("%w: connection_id %q belongs to %q, not %q", provider.ErrInvalidInput, connID, connPlatform, platform)
	}

	if needsRefresh(tok, now) {
		refreshed, err := m.refreshConnection(ctx, platform, connID)
		if err != nil {
			return domain.PlatformAuth{}, err
		}
		tok = refreshed
	}

	resolved := auth
	resolved.AccessToken = tok.AccessToken
	return resolved, nil
}

// ListConnections returns non-secret metadata for active stored connections.
func (m *Manager) ListConnections() []ConnectionInfo {
	now := m.nowFunc()
	m.mu.Lock()
	m.pruneConnectionsLocked(now)
	out := make([]ConnectionInfo, 0, len(m.connections))
	for _, sc := range m.connections {
		out = append(out, sc.info)
	}
	m.mu.Unlock()

	slices.SortFunc(out, func(a, b ConnectionInfo) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	return out
}

// DeleteConnection removes a stored connection by ID.
func (m *Manager) DeleteConnection(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.connections[id]; !ok {
		return false
	}
	delete(m.connections, id)
	return true
}

func (m *Manager) refreshConnection(ctx context.Context, platform domain.Platform, connID string) (provider.OAuthToken, error) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	now := m.nowFunc()
	m.mu.Lock()
	sc, ok := m.connections[connID]
	if !ok {
		m.mu.Unlock()
		return provider.OAuthToken{}, fmt.Errorf("%w: connection_id %q expired", provider.ErrUnauthorized, connID)
	}
	tok := sc.token
	m.mu.Unlock()

	// Another goroutine may have already refreshed it while waiting for refreshMu.
	if !needsRefresh(tok, now) {
		return tok, nil
	}
	if tok.RefreshToken == "" {
		return provider.OAuthToken{}, fmt.Errorf("%w: access token expired and no refresh_token is available", provider.ErrUnauthorized)
	}

	oauthProvider, err := m.oauthProvider(platform)
	if err != nil {
		return provider.OAuthToken{}, err
	}

	newTok, err := oauthProvider.RefreshToken(ctx, tok.RefreshToken)
	if err != nil {
		return provider.OAuthToken{}, err
	}

	m.mu.Lock()
	if existing, stillExists := m.connections[connID]; stillExists {
		existing.token = *newTok
		existing.info.ExpiresAt = newTok.ExpiresAt
		existing.info.Scope = newTok.Scope
		existing.info.HasRefreshToken = newTok.RefreshToken != ""
		existing.info.UpdatedAt = m.nowFunc()
	}
	m.mu.Unlock()

	return *newTok, nil
}

func (m *Manager) oauthProvider(platform domain.Platform) (provider.OAuthProvider, error) {
	p, ok := m.registry.Get(platform)
	if !ok {
		return nil, fmt.Errorf("%w: unknown platform %q", provider.ErrInvalidInput, platform)
	}
	op, ok := p.(provider.OAuthProvider)
	if !ok || !op.OAuthConfigured() {
		return nil, fmt.Errorf("%w: interactive OAuth login is not configured for %q", provider.ErrUnsupported, platform)
	}
	return op, nil
}

func (m *Manager) prunePendingLocked(now time.Time) {
	for state, p := range m.pending {
		if now.After(p.expiresAt) {
			delete(m.pending, state)
		}
	}
}

func (m *Manager) pruneConnectionsLocked(now time.Time) {
	for id, sc := range m.connections {
		if now.Sub(sc.info.UpdatedAt) > m.sessionTTL {
			delete(m.connections, id)
		}
	}
}

func (m *Manager) evictOldestConnectionLocked() {
	var oldestID string
	var oldestAt time.Time
	for id, sc := range m.connections {
		if oldestID == "" || sc.info.UpdatedAt.Before(oldestAt) {
			oldestID = id
			oldestAt = sc.info.UpdatedAt
		}
	}
	if oldestID != "" {
		delete(m.connections, oldestID)
	}
}

func needsRefresh(tok provider.OAuthToken, now time.Time) bool {
	return !tok.ExpiresAt.IsZero() && now.Add(refreshSafetyWindow).After(tok.ExpiresAt)
}

func pkceChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func randomBase64URL(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func newConnectionID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("conn-%d", time.Now().UnixNano())
	}
	return "conn_" + hex.EncodeToString(b[:])
}
