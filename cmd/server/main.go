package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/manikbillawria/song-setu/internal/api"
	"github.com/manikbillawria/song-setu/internal/auth"
	"github.com/manikbillawria/song-setu/internal/config"
	"github.com/manikbillawria/song-setu/internal/matcher"
	"github.com/manikbillawria/song-setu/internal/provider"
	"github.com/manikbillawria/song-setu/internal/provider/jiosaavn"
	"github.com/manikbillawria/song-setu/internal/provider/ytmusic"
	"github.com/manikbillawria/song-setu/internal/transfer"
)

func main() {
	cfg := config.Load()
	logger := newLogger(cfg.LogLevel)

	httpClient := &http.Client{
		Timeout: cfg.HTTPTimeout,
		Transport: &http.Transport{
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 20,
			IdleConnTimeout:     90 * time.Second,
		},
	}

	registry := provider.NewRegistry()
	if err := registry.Register(jiosaavn.New(cfg.JioSaavnBaseURL, httpClient)); err != nil {
		logger.Error("failed to register jiosaavn provider", "error", err)
		os.Exit(1)
	}
	ytClient := ytmusic.New(cfg.YTMusicDataAPIBaseURL, cfg.YTMusicInnerTubeURL, httpClient).WithOAuth(ytmusic.OAuthConfig{
		ClientID:     cfg.YTMusicOAuthClientID,
		ClientSecret: cfg.YTMusicOAuthClientSecret,
		RedirectURL:  cfg.YTMusicOAuthRedirectURL,
		AuthURL:      cfg.YTMusicOAuthAuthURL,
		TokenURL:     cfg.YTMusicOAuthTokenURL,
	})
	if err := registry.Register(ytClient); err != nil {
		logger.Error("failed to register ytmusic provider", "error", err)
		os.Exit(1)
	}

	authMgr := auth.NewManager(registry, cfg.AuthSessionTTL)
	trackMatcher := matcher.New(cfg.MatchThreshold)
	jobStore := transfer.NewMemoryStoreWithOptions(cfg.JobMaxItems, cfg.JobTTL)
	svc := transfer.NewService(registry, trackMatcher, jobStore, logger, cfg.MaxConcurrentMatches, cfg.JobTimeout).
		WithAuthResolver(authMgr)
	srv := api.NewServerWithAuth(svc, authMgr, logger)

	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("song-setu microservice listening", "port", cfg.Port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("http server stopped unexpectedly", "error", err)
			os.Exit(1)
		}
	case <-sigCtx.Done():
		logger.Info("shutting down song-setu microservice")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("http server shutdown error", "error", err)
		}
		if err := svc.Shutdown(shutdownCtx); err != nil {
			logger.Warn("transfer service shutdown timed out; cancelled remaining jobs", "error", err)
		}
	}
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}
