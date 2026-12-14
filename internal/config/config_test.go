package config

import (
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		for _, k := range []string{
			"PORT", "LOG_LEVEL", "HTTP_TIMEOUT", "JOB_TIMEOUT",
			"JOB_TTL", "JOB_MAX_ITEMS", "MAX_CONCURRENT_MATCHES", "MATCH_THRESHOLD",
		} {
			t.Setenv(k, "")
		}

		cfg := Load()
		if cfg.Port != "8080" || cfg.LogLevel != "info" {
			t.Fatalf("unexpected defaults: %+v", cfg)
		}
		if cfg.HTTPTimeout != 20*time.Second || cfg.JobTimeout != 10*time.Minute || cfg.JobTTL != 24*time.Hour {
			t.Fatalf("unexpected duration defaults: %+v", cfg)
		}
		if cfg.JobMaxItems != 1000 || cfg.MaxConcurrentMatches != 5 || cfg.MatchThreshold != 0.55 {
			t.Fatalf("unexpected numeric defaults: %+v", cfg)
		}
	})

	t.Run("overrides_and_invalid_fallbacks", func(t *testing.T) {
		t.Setenv("PORT", "9090")
		t.Setenv("PUBLIC_BASE_URL", "https://songsetu.example.com")
		t.Setenv("GOOGLE_CLIENT_ID", "google-cid")
		t.Setenv("GOOGLE_CLIENT_SECRET", "google-csec")
		t.Setenv("YTMUSIC_OAUTH_CLIENT_ID", "")
		t.Setenv("YTMUSIC_OAUTH_CLIENT_SECRET", "")
		t.Setenv("YTMUSIC_OAUTH_REDIRECT_URL", "")
		t.Setenv("LOG_LEVEL", "debug")
		t.Setenv("HTTP_TIMEOUT", "45s")
		t.Setenv("JOB_TIMEOUT", "3m")
		t.Setenv("JOB_TTL", "12h")
		t.Setenv("JOB_MAX_ITEMS", "250")
		t.Setenv("MAX_CONCURRENT_MATCHES", "invalid")
		t.Setenv("MATCH_THRESHOLD", "1.5") // out of [0,1], falls back to default

		cfg := Load()
		if cfg.Port != "9090" || cfg.LogLevel != "debug" {
			t.Fatalf("expected env overrides, got %+v", cfg)
		}
		if cfg.YTMusicOAuthClientID != "google-cid" || cfg.YTMusicOAuthClientSecret != "google-csec" {
			t.Fatalf("expected GOOGLE_* fallback env overrides, got %+v", cfg)
		}
		if cfg.YTMusicOAuthRedirectURL != "https://songsetu.example.com/api/v1/auth/ytmusic/callback" {
			t.Fatalf("unexpected default redirect URL: %s", cfg.YTMusicOAuthRedirectURL)
		}
		if cfg.HTTPTimeout != 45*time.Second || cfg.JobTimeout != 3*time.Minute || cfg.JobTTL != 12*time.Hour {
			t.Fatalf("unexpected duration overrides: %+v", cfg)
		}
		if cfg.JobMaxItems != 250 || cfg.MaxConcurrentMatches != 5 || cfg.MatchThreshold != 0.55 {
			t.Fatalf("unexpected numeric/fallback values: %+v", cfg)
		}
	})
}
