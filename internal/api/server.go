package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/manikbillawria/song-setu/internal/auth"
	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/provider"
	"github.com/manikbillawria/song-setu/internal/transfer"
)

type ctxKey string

const requestIDKey ctxKey = "request_id"

// Server exposes the HTTP REST API for playlist transfers.
type Server struct {
	service *transfer.Service
	authMgr *auth.Manager
	logger  *slog.Logger
	handler http.Handler
}

// NewServer constructs an HTTP server wired to the transfer service.
func NewServer(service *transfer.Service, logger *slog.Logger) *Server {
	return NewServerWithAuth(service, nil, logger)
}

// NewServerWithAuth constructs an HTTP server wired to both transfer and OAuth services.
func NewServerWithAuth(service *transfer.Service, authMgr *auth.Manager, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		service: service,
		authMgr: authMgr,
		logger:  logger,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /api/v1/providers", s.handleListProviders)
	mux.HandleFunc("GET /api/v1/auth/{platform}/login", s.handleAuthLogin)
	mux.HandleFunc("GET /api/v1/auth/{platform}/callback", s.handleAuthCallback)
	mux.HandleFunc("GET /api/v1/auth/connections", s.handleListConnections)
	mux.HandleFunc("DELETE /api/v1/auth/connections/{id}", s.handleDeleteConnection)
	mux.HandleFunc("POST /api/v1/playlists/preview", s.handlePreviewPlaylist)
	mux.HandleFunc("POST /api/v1/playlists/list", s.handleListPlaylists)
	mux.HandleFunc("POST /api/v1/transfers", s.handleStartTransfer)
	mux.HandleFunc("GET /api/v1/transfers", s.handleListTransfers)
	mux.HandleFunc("GET /api/v1/transfers/{id}", s.handleGetTransfer)

	s.handler = s.recoverMiddleware(s.requestIDMiddleware(s.loggingMiddleware(mux)))
	return s
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleListProviders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": s.service.Providers(),
	})
}

var callbackPageTmpl = template.Must(template.New("oauth_callback").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>song-setu — Connected</title>
  <style>
    body { font-family: system-ui, sans-serif; max-width: 640px; margin: 3rem auto; padding: 0 1rem; line-height: 1.5; color: #1f2937; }
    code, pre { background: #f3f4f6; padding: 0.2rem 0.4rem; border-radius: 4px; }
    pre { padding: 0.8rem; overflow-x: auto; }
  </style>
</head>
<body>
  <h2>Connected to {{.Platform}}</h2>
  <p>Use this <code>connection_id</code> in your <code>song-setu</code> API requests (the server manages token refresh automatically):</p>
  <p><strong>connection_id:</strong> <code>{{.ConnectionID}}</code></p>
  <p>You can close this tab and return to your terminal.</p>
</body>
</html>`))

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if s.authMgr == nil {
		writeError(w, http.StatusUnprocessableEntity, "OAuth login is not enabled on this server")
		return
	}
	platform := domain.Platform(r.PathValue("platform"))
	authURL, state, err := s.authMgr.BeginLogin(platform, "")
	if err != nil {
		s.writeMappedError(w, err)
		return
	}
	if r.URL.Query().Get("format") == "json" {
		writeJSON(w, http.StatusOK, map[string]string{
			"platform": string(platform),
			"auth_url": authURL,
			"state":    state,
		})
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Server) handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	if s.authMgr == nil {
		writeError(w, http.StatusUnprocessableEntity, "OAuth login is not enabled on this server")
		return
	}
	platform := domain.Platform(r.PathValue("platform"))
	q := r.URL.Query()
	conn, err := s.authMgr.CompleteCallback(r.Context(), platform, q.Get("state"), q.Get("code"), q.Get("error"))
	if err != nil {
		s.writeMappedError(w, err)
		return
	}
	if q.Get("format") == "json" || strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, conn)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = callbackPageTmpl.Execute(w, conn)
}

func (s *Server) handleListConnections(w http.ResponseWriter, _ *http.Request) {
	if s.authMgr == nil {
		writeJSON(w, http.StatusOK, map[string]any{"connections": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connections": s.authMgr.ListConnections(),
	})
}

func (s *Server) handleDeleteConnection(w http.ResponseWriter, r *http.Request) {
	if s.authMgr == nil {
		writeError(w, http.StatusNotFound, "connection not found")
		return
	}
	if !s.authMgr.DeleteConnection(r.PathValue("id")) {
		writeError(w, http.StatusNotFound, "connection not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type previewRequest struct {
	Platform domain.Platform     `json:"platform"`
	Playlist string              `json:"playlist"`
	Auth     domain.PlatformAuth `json:"auth,omitempty"`
}

func (s *Server) handlePreviewPlaylist(w http.ResponseWriter, r *http.Request) {
	var req previewRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Platform == "" || strings.TrimSpace(req.Playlist) == "" {
		writeError(w, http.StatusBadRequest, "platform and playlist are required")
		return
	}

	pl, err := s.service.PreviewPlaylist(r.Context(), req.Platform, req.Auth, req.Playlist)
	if err != nil {
		s.writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pl)
}

type listPlaylistsRequest struct {
	Platform domain.Platform     `json:"platform"`
	Auth     domain.PlatformAuth `json:"auth"`
}

func (s *Server) handleListPlaylists(w http.ResponseWriter, r *http.Request) {
	var req listPlaylistsRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Platform == "" {
		writeError(w, http.StatusBadRequest, "platform is required")
		return
	}

	playlists, err := s.service.ListUserPlaylists(r.Context(), req.Platform, req.Auth)
	if err != nil {
		s.writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"playlists": playlists,
	})
}

func (s *Server) handleStartTransfer(w http.ResponseWriter, r *http.Request) {
	var req domain.TransferRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	syncMode := r.URL.Query().Get("sync") == "true"
	job, err := s.service.StartTransfer(r.Context(), req, syncMode)
	if err != nil {
		if job != nil && syncMode {
			status, msg := mapError(err)
			writeJSON(w, status, map[string]any{
				"error": msg,
				"job":   job,
			})
			return
		}
		s.writeMappedError(w, err)
		return
	}

	status := http.StatusAccepted
	if syncMode {
		status = http.StatusOK
	}
	writeJSON(w, status, job)
}

func (s *Server) handleListTransfers(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"transfers": s.service.ListJobs(),
	})
}

func (s *Server) handleGetTransfer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, err := s.service.GetJob(id)
	if err != nil {
		s.writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) writeMappedError(w http.ResponseWriter, err error) {
	status, msg := mapError(err)
	writeError(w, status, msg)
}

func mapError(err error) (int, string) {
	switch {
	case errors.Is(err, transfer.ErrValidation), errors.Is(err, provider.ErrInvalidInput):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, provider.ErrUnauthorized):
		return http.StatusUnauthorized, err.Error()
	case errors.Is(err, transfer.ErrJobNotFound), errors.Is(err, provider.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, provider.ErrUnsupported):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, provider.ErrRateLimited):
		return http.StatusTooManyRequests, err.Error()
	default:
		return http.StatusBadGateway, err.Error()
	}
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("invalid JSON body: unexpected trailing data")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if reqID == "" {
			reqID = newRequestID()
		}
		w.Header().Set("X-Request-ID", reqID)
		ctx := context.WithValue(r.Context(), requestIDKey, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		reqID, _ := r.Context().Value(requestIDKey).(string)
		s.logger.Info("http request",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				reqID, _ := r.Context().Value(requestIDKey).(string)
				s.logger.Error("panic recovered", "request_id", reqID, "panic", rec, "path", r.URL.Path)
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
