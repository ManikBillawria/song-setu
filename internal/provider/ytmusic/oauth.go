package ytmusic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/manikbillawria/song-setu/internal/provider"
)

const (
	defaultGoogleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultGoogleTokenURL = "https://oauth2.googleapis.com/token"
	defaultYouTubeScope   = "https://www.googleapis.com/auth/youtube"
)

// OAuthConfig holds OAuth 2.0 client settings for Google / YouTube Music.
type OAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AuthURL      string
	TokenURL     string
	Scopes       []string
}

// WithOAuth configures interactive OAuth 2.0 login and token refresh on the client.
func (c *Client) WithOAuth(cfg OAuthConfig) *Client {
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	cfg.ClientSecret = strings.TrimSpace(cfg.ClientSecret)
	cfg.RedirectURL = strings.TrimSpace(cfg.RedirectURL)
	if strings.TrimSpace(cfg.AuthURL) == "" {
		cfg.AuthURL = defaultGoogleAuthURL
	}
	if strings.TrimSpace(cfg.TokenURL) == "" {
		cfg.TokenURL = defaultGoogleTokenURL
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{defaultYouTubeScope}
	}
	c.oauth = cfg
	return c
}

func (c *Client) OAuthConfigured() bool {
	return c.oauth.ClientID != "" && c.oauth.RedirectURL != ""
}

func (c *Client) AuthURL(state, codeChallenge, redirectURI string) (string, error) {
	if !c.OAuthConfigured() {
		return "", fmt.Errorf("%w: YouTube Music OAuth client is not configured", provider.ErrUnsupported)
	}
	if strings.TrimSpace(state) == "" || strings.TrimSpace(codeChallenge) == "" {
		return "", fmt.Errorf("%w: state and code_challenge are required", provider.ErrInvalidInput)
	}

	redir := strings.TrimSpace(redirectURI)
	if redir == "" {
		redir = c.oauth.RedirectURL
	}

	authURL := c.oauth.AuthURL
	if authURL == "" {
		authURL = defaultGoogleAuthURL
	}

	u, err := url.Parse(authURL)
	if err != nil {
		return "", fmt.Errorf("parse oauth auth url: %w", err)
	}
	q := u.Query()
	q.Set("client_id", c.oauth.ClientID)
	q.Set("redirect_uri", redir)
	q.Set("response_type", "code")
	q.Set("scope", strings.Join(c.oauth.Scopes, " "))
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("access_type", "offline")
	q.Set("prompt", "consent")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Client) ExchangeCode(ctx context.Context, code, codeVerifier, redirectURI string) (*provider.OAuthToken, error) {
	if !c.OAuthConfigured() {
		return nil, fmt.Errorf("%w: YouTube Music OAuth client is not configured", provider.ErrUnsupported)
	}
	if strings.TrimSpace(code) == "" || strings.TrimSpace(codeVerifier) == "" {
		return nil, fmt.Errorf("%w: authorization code and code_verifier are required", provider.ErrInvalidInput)
	}

	redir := strings.TrimSpace(redirectURI)
	if redir == "" {
		redir = c.oauth.RedirectURL
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {c.oauth.ClientID},
		"redirect_uri":  {redir},
		"code_verifier": {codeVerifier},
	}
	if c.oauth.ClientSecret != "" {
		form.Set("client_secret", c.oauth.ClientSecret)
	}

	return c.postOAuthToken(ctx, form)
}

func (c *Client) RefreshToken(ctx context.Context, refreshToken string) (*provider.OAuthToken, error) {
	if !c.OAuthConfigured() {
		return nil, fmt.Errorf("%w: YouTube Music OAuth client is not configured", provider.ErrUnsupported)
	}
	if strings.TrimSpace(refreshToken) == "" {
		return nil, fmt.Errorf("%w: refresh_token is required", provider.ErrUnauthorized)
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {c.oauth.ClientID},
	}
	if c.oauth.ClientSecret != "" {
		form.Set("client_secret", c.oauth.ClientSecret)
	}

	tok, err := c.postOAuthToken(ctx, form)
	if err != nil {
		return nil, err
	}
	// Google typically omits refresh_token on refresh responses; keep the existing one.
	if tok.RefreshToken == "" {
		tok.RefreshToken = refreshToken
	}
	return tok, nil
}

func (c *Client) postOAuthToken(ctx context.Context, form url.Values) (*provider.OAuthToken, error) {
	tokenURL := c.oauth.TokenURL
	if tokenURL == "" {
		tokenURL = defaultGoogleTokenURL
	}
	encoded := form.Encode()

	resp, err := provider.DoWithRetry(ctx, c.httpClient, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(encoded))
		if err != nil {
			return nil, fmt.Errorf("build oauth token request: %w", err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		return req, nil
	}, false, c.retryConfig)
	if err != nil {
		return nil, fmt.Errorf("oauth token request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read oauth token response: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusBadRequest {
		var errResp struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		if json.Unmarshal(body, &errResp) == nil && errResp.Error != "" {
			return nil, fmt.Errorf("%w: %s (%s)", provider.ErrUnauthorized, errResp.Error, errResp.ErrorDescription)
		}
		return nil, fmt.Errorf("%w: oauth token endpoint returned %d", provider.ErrUnauthorized, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("oauth token endpoint returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var raw struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode oauth token response: %w", err)
	}
	if raw.AccessToken == "" {
		return nil, fmt.Errorf("%w: oauth response missing access_token", provider.ErrUnauthorized)
	}

	var expiresAt time.Time
	if raw.ExpiresIn > 0 {
		expiresAt = c.nowFunc().UTC().Add(time.Duration(raw.ExpiresIn) * time.Second)
	}

	return &provider.OAuthToken{
		AccessToken:  raw.AccessToken,
		RefreshToken: raw.RefreshToken,
		TokenType:    raw.TokenType,
		Scope:        raw.Scope,
		ExpiresAt:    expiresAt,
	}, nil
}
