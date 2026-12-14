package auth

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/provider"
)

type stubOAuthProvider struct {
	platform     domain.Platform
	configured   bool
	exchangeFn   func(code, verifier, redirectURI string) (*provider.OAuthToken, error)
	refreshFn    func(refreshToken string) (*provider.OAuthToken, error)
	refreshCalls atomic.Int32
}

func (s *stubOAuthProvider) Info() provider.Info {
	return provider.Info{Platform: s.platform, DisplayName: string(s.platform)}
}

func (s *stubOAuthProvider) OAuthConfigured() bool { return s.configured }

func (s *stubOAuthProvider) AuthURL(state, codeChallenge, redirectURI string) (string, error) {
	q := url.Values{
		"state":          {state},
		"code_challenge": {codeChallenge},
		"redirect_uri":   {redirectURI},
	}
	return "https://accounts.test/auth?" + q.Encode(), nil
}

func (s *stubOAuthProvider) ExchangeCode(_ context.Context, code, codeVerifier, redirectURI string) (*provider.OAuthToken, error) {
	return s.exchangeFn(code, codeVerifier, redirectURI)
}

func (s *stubOAuthProvider) RefreshToken(_ context.Context, refreshToken string) (*provider.OAuthToken, error) {
	s.refreshCalls.Add(1)
	return s.refreshFn(refreshToken)
}

func TestManager_PKCEFlowAndAutoRefresh(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	var capturedChallenge string
	var capturedVerifier string

	oauthStub := &stubOAuthProvider{
		platform:   domain.PlatformYTMusic,
		configured: true,
		exchangeFn: func(code, verifier, _ string) (*provider.OAuthToken, error) {
			capturedVerifier = verifier
			if code != "good-code" {
				return nil, provider.ErrUnauthorized
			}
			return &provider.OAuthToken{
				AccessToken:  "initial-access-token",
				RefreshToken: "refresh-token-1",
				Scope:        "youtube",
				ExpiresAt:    now.Add(time.Hour),
			}, nil
		},
		refreshFn: func(rt string) (*provider.OAuthToken, error) {
			return &provider.OAuthToken{
				AccessToken:  "refreshed-access-token",
				RefreshToken: rt,
				Scope:        "youtube",
				ExpiresAt:    now.Add(2 * time.Hour),
			}, nil
		},
	}

	reg := provider.NewRegistry()
	_ = reg.Register(oauthStub)
	mgr := NewManager(reg, 24*time.Hour)
	mgr.nowFunc = func() time.Time { return now }

	authURL, state, err := mgr.BeginLogin(domain.PlatformYTMusic, "")
	if err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}
	u, _ := url.Parse(authURL)
	capturedChallenge = u.Query().Get("code_challenge")
	if capturedChallenge == "" || state == "" {
		t.Fatalf("expected non-empty challenge and state")
	}

	conn, err := mgr.CompleteCallback(context.Background(), domain.PlatformYTMusic, state, "good-code", "")
	if err != nil {
		t.Fatalf("CompleteCallback failed: %v", err)
	}
	if pkceChallengeS256(capturedVerifier) != capturedChallenge {
		t.Fatalf("PKCE challenge/verifier mismatch")
	}
	if !conn.HasRefreshToken || conn.ConnectionID == "" {
		t.Fatalf("unexpected connection info: %+v", conn)
	}

	// Reusing the same state must fail (single-use CSRF protection).
	if _, err := mgr.CompleteCallback(context.Background(), domain.PlatformYTMusic, state, "good-code", ""); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on reused state, got %v", err)
	}

	// Before expiry: resolves without refresh.
	resolved, err := mgr.ResolveAuth(context.Background(), domain.PlatformYTMusic, domain.PlatformAuth{ConnectionID: conn.ConnectionID})
	if err != nil || resolved.AccessToken != "initial-access-token" {
		t.Fatalf("ResolveAuth failed: resolved=%+v err=%v", resolved, err)
	}
	if oauthStub.refreshCalls.Load() != 0 {
		t.Fatalf("expected 0 refreshes before expiry, got %d", oauthStub.refreshCalls.Load())
	}

	// Advance clock within 60s of expiry: concurrent ResolveAuth calls trigger only 1 refresh.
	now = now.Add(59*time.Minute + 30*time.Second)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, rErr := mgr.ResolveAuth(context.Background(), domain.PlatformYTMusic, domain.PlatformAuth{ConnectionID: conn.ConnectionID})
			if rErr != nil || res.AccessToken != "refreshed-access-token" {
				t.Errorf("concurrent ResolveAuth failed: res=%+v err=%v", res, rErr)
			}
		}()
	}
	wg.Wait()
	if oauthStub.refreshCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 deduplicated refresh, got %d", oauthStub.refreshCalls.Load())
	}

	// List and delete connection.
	if list := mgr.ListConnections(); len(list) != 1 || list[0].ConnectionID != conn.ConnectionID {
		t.Fatalf("unexpected ListConnections: %+v", list)
	}
	if !mgr.DeleteConnection(conn.ConnectionID) {
		t.Fatal("expected DeleteConnection to return true")
	}
	if _, err := mgr.ResolveAuth(context.Background(), domain.PlatformYTMusic, domain.PlatformAuth{ConnectionID: conn.ConnectionID}); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after DeleteConnection, got %v", err)
	}
}
