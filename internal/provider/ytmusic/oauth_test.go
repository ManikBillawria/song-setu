package ytmusic

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/manikbillawria/song-setu/internal/provider"
)

func TestOAuth_AuthURL_ExchangeAndRefresh(t *testing.T) {
	var seenGrantType string
	var seenVerifier string

	client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" || r.Method != http.MethodPost {
			t.Fatalf("unexpected token request: %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm: %v", err)
		}
		seenGrantType = r.Form.Get("grant_type")
		switch seenGrantType {
		case "authorization_code":
			seenVerifier = r.Form.Get("code_verifier")
			if r.Form.Get("code") != "auth-code-1" || r.Form.Get("client_id") != "cid-1" || r.Form.Get("client_secret") != "csec-1" {
				t.Fatalf("unexpected authorization_code form: %v", r.Form)
			}
			_, _ = w.Write([]byte(`{
				"access_token": "acc-1",
				"refresh_token": "ref-1",
				"token_type": "Bearer",
				"scope": "https://www.googleapis.com/auth/youtube",
				"expires_in": 3600
			}`))
		case "refresh_token":
			if r.Form.Get("refresh_token") != "ref-1" {
				t.Fatalf("unexpected refresh_token: %v", r.Form)
			}
			// Google omits refresh_token on refresh responses.
			_, _ = w.Write([]byte(`{
				"access_token": "acc-2",
				"token_type": "Bearer",
				"expires_in": 3600
			}`))
		default:
			t.Fatalf("unexpected grant_type: %s", seenGrantType)
		}
	})

	if client.OAuthConfigured() {
		t.Fatal("expected OAuthConfigured to be false before WithOAuth")
	}

	fixedNow := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	client.nowFunc = func() time.Time { return fixedNow }
	client.WithOAuth(OAuthConfig{
		ClientID:     "cid-1",
		ClientSecret: "csec-1",
		RedirectURL:  "http://localhost:8080/api/v1/auth/ytmusic/callback",
		AuthURL:      "https://accounts.example.test/auth",
		TokenURL:     "https://oauth.example.test/token",
	})

	if !client.OAuthConfigured() {
		t.Fatal("expected OAuthConfigured to be true")
	}

	authURL, err := client.AuthURL("state-xyz", "challenge-123", "")
	if err != nil {
		t.Fatalf("AuthURL failed: %v", err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse AuthURL: %v", err)
	}
	q := parsed.Query()
	if q.Get("client_id") != "cid-1" || q.Get("state") != "state-xyz" || q.Get("code_challenge") != "challenge-123" || q.Get("code_challenge_method") != "S256" || q.Get("access_type") != "offline" {
		t.Fatalf("unexpected AuthURL query: %v", q)
	}

	tok, err := client.ExchangeCode(context.Background(), "auth-code-1", "verifier-xyz", "")
	if err != nil {
		t.Fatalf("ExchangeCode failed: %v", err)
	}
	if seenVerifier != "verifier-xyz" || tok.AccessToken != "acc-1" || tok.RefreshToken != "ref-1" || !tok.ExpiresAt.Equal(fixedNow.Add(time.Hour)) {
		t.Fatalf("unexpected exchanged token: %+v", tok)
	}

	refreshed, err := client.RefreshToken(context.Background(), tok.RefreshToken)
	if err != nil {
		t.Fatalf("RefreshToken failed: %v", err)
	}
	if refreshed.AccessToken != "acc-2" || refreshed.RefreshToken != "ref-1" {
		t.Fatalf("expected acc-2 and preserved refresh_token ref-1, got %+v", refreshed)
	}
}

func TestOAuth_ErrorCases(t *testing.T) {
	client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Code was already redeemed."}`))
	}).WithOAuth(OAuthConfig{
		ClientID:    "cid",
		RedirectURL: "http://localhost:8080/callback",
		TokenURL:    "https://oauth.example.test/token",
	})

	_, err := client.ExchangeCode(context.Background(), "bad-code", "ver", "")
	if !errors.Is(err, provider.ErrUnauthorized) || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("expected ErrUnauthorized with invalid_grant, got %v", err)
	}
}
