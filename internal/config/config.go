package config

import (
	"os"
	"strconv"
	"time"
)

// Config holds runtime configuration for the song-setu microservice.
type Config struct {
	Port                     string
	PublicBaseURL            string
	LogLevel                 string
	HTTPTimeout              time.Duration
	JobTimeout               time.Duration
	JobTTL                   time.Duration
	JobMaxItems              int
	AuthSessionTTL           time.Duration
	MaxConcurrentMatches     int
	MatchThreshold           float64
	JioSaavnBaseURL          string
	YTMusicDataAPIBaseURL    string
	YTMusicInnerTubeURL      string
	YTMusicOAuthClientID     string
	YTMusicOAuthClientSecret string
	YTMusicOAuthRedirectURL  string
	YTMusicOAuthAuthURL      string
	YTMusicOAuthTokenURL     string
}

// Load reads configuration from environment variables with sensible defaults.
func Load() Config {
	publicBase := getEnv("PUBLIC_BASE_URL", "http://localhost:"+getEnv("PORT", "8080"))
	return Config{
		Port:                     getEnv("PORT", "8080"),
		PublicBaseURL:            publicBase,
		LogLevel:                 getEnv("LOG_LEVEL", "info"),
		HTTPTimeout:              getDurationEnv("HTTP_TIMEOUT", 20*time.Second),
		JobTimeout:               getDurationEnv("JOB_TIMEOUT", 10*time.Minute),
		JobTTL:                   getDurationEnv("JOB_TTL", 24*time.Hour),
		JobMaxItems:              getIntEnv("JOB_MAX_ITEMS", 1000),
		AuthSessionTTL:           getDurationEnv("AUTH_SESSION_TTL", 7*24*time.Hour),
		MaxConcurrentMatches:     getIntEnv("MAX_CONCURRENT_MATCHES", 5),
		MatchThreshold:           getFloatEnv("MATCH_THRESHOLD", 0.55),
		JioSaavnBaseURL:          getEnv("JIOSAAVN_BASE_URL", "https://www.jiosaavn.com"),
		YTMusicDataAPIBaseURL:    getEnv("YTMUSIC_DATA_API_BASE_URL", "https://www.googleapis.com/youtube/v3"),
		YTMusicInnerTubeURL:      getEnv("YTMUSIC_INNERTUBE_BASE_URL", "https://music.youtube.com/youtubei/v1"),
		YTMusicOAuthClientID:     firstEnv("YTMUSIC_OAUTH_CLIENT_ID", "GOOGLE_CLIENT_ID"),
		YTMusicOAuthClientSecret: firstEnv("YTMUSIC_OAUTH_CLIENT_SECRET", "GOOGLE_CLIENT_SECRET"),
		YTMusicOAuthRedirectURL:  getEnv("YTMUSIC_OAUTH_REDIRECT_URL", publicBase+"/api/v1/auth/ytmusic/callback"),
		YTMusicOAuthAuthURL:      getEnv("YTMUSIC_OAUTH_AUTH_URL", "https://accounts.google.com/o/oauth2/v2/auth"),
		YTMusicOAuthTokenURL:     getEnv("YTMUSIC_OAUTH_TOKEN_URL", "https://oauth2.googleapis.com/token"),
	}
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getIntEnv(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func getFloatEnv(key string, fallback float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 1 {
			return f
		}
	}
	return fallback
}

func getDurationEnv(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}
