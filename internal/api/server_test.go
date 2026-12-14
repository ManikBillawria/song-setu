package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/manikbillawria/song-setu/internal/auth"
	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/matcher"
	"github.com/manikbillawria/song-setu/internal/provider"
	"github.com/manikbillawria/song-setu/internal/provider/jiosaavn"
	"github.com/manikbillawria/song-setu/internal/provider/ytmusic"
	"github.com/manikbillawria/song-setu/internal/transfer"
)

type handlerTransport struct {
	handler http.Handler
}

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func doRequest(h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newTestServer(t *testing.T) (*Server, *transfer.Service) {
	t.Helper()
	saavnClient := jiosaavn.New("https://jiosaavn.test", &http.Client{
		Transport: handlerTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("__call") == "webapi.get" {
				_, _ = w.Write([]byte(`{
					"id": "1001",
					"title": "Bollywood Vibes",
					"list": [{
						"id": "js-1",
						"title": "Kun Faya Kun",
						"more_info": {
							"album": "Rockstar",
							"duration": "473",
							"artistMap": {"primary_artists": [{"name": "A.R. Rahman"}]}
						}
					}]
				}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})},
	})

	ytClient := ytmusic.New("https://ytdata.test", "https://ytinnertube.test", &http.Client{
		Transport: handlerTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
				_, _ = w.Write([]byte(`{
					"access_token": "oauth-from-login",
					"refresh_token": "refresh-tok",
					"token_type": "Bearer",
					"scope": "https://www.googleapis.com/auth/youtube",
					"expires_in": 3600
				}`))
			case r.Method == http.MethodGet && r.URL.Path == "/playlists" && r.URL.Query().Get("mine") == "true":
				_, _ = w.Write([]byte(`{
					"items": [{
						"id": "PL_EXISTING",
						"snippet": {"title": "My Existing Mix"},
						"status": {"privacyStatus": "private"},
						"contentDetails": {"itemCount": 1}
					}]
				}`))
			case r.Method == http.MethodGet && r.URL.Path == "/playlists":
				_, _ = w.Write([]byte(`{
					"items": [{
						"id": "PL_EXISTING",
						"snippet": {"title": "My Existing Mix"},
						"status": {"privacyStatus": "private"}
					}]
				}`))
			case r.Method == http.MethodGet && r.URL.Path == "/playlistItems":
				_, _ = w.Write([]byte(`{"items": []}`))
			case r.Method == http.MethodGet && r.URL.Path == "/search":
				_, _ = w.Write([]byte(`{
					"items": [{
						"id": {"videoId": "yt-kfk"},
						"snippet": {"title": "Kun Faya Kun", "channelTitle": "A.R. Rahman - Topic"}
					}]
				}`))
			case r.Method == http.MethodGet && r.URL.Path == "/videos":
				_, _ = w.Write([]byte(`{
					"items": [{"id": "yt-kfk", "contentDetails": {"duration": "PT7M53S"}}]
				}`))
			case r.Method == http.MethodPost && r.URL.Path == "/playlists":
				_, _ = w.Write([]byte(`{
					"id": "PL_CREATED",
					"snippet": {"title": "Bollywood Vibes"},
					"status": {"privacyStatus": "private"}
				}`))
			case r.Method == http.MethodPost && r.URL.Path == "/playlistItems":
				_, _ = w.Write([]byte(`{"id": "item-1"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})},
	}).WithOAuth(ytmusic.OAuthConfig{
		ClientID:     "test-cid",
		ClientSecret: "test-csec",
		RedirectURL:  "http://localhost:8080/api/v1/auth/ytmusic/callback",
		AuthURL:      "https://accounts.google.test/o/oauth2/v2/auth",
		TokenURL:     "https://ytdata.test/oauth/token",
	})

	reg := provider.NewRegistry()
	_ = reg.Register(saavnClient)
	_ = reg.Register(ytClient)

	authMgr := auth.NewManager(reg, time.Hour)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := transfer.NewService(reg, matcher.New(0.55), transfer.NewMemoryStore(), logger, 4, time.Minute).
		WithAuthResolver(authMgr)
	return NewServerWithAuth(svc, authMgr, logger), svc
}

func TestAPI_EndToEndJioSaavnToYTMusic(t *testing.T) {
	srv, svc := newTestServer(t)
	h := srv.Handler()

	// 1. Health & Request ID propagation
	healthRec := doRequest(h, http.MethodGet, "/healthz", "", map[string]string{"X-Request-ID": "trace-123"})
	if healthRec.Code != http.StatusOK || healthRec.Header().Get("X-Request-ID") != "trace-123" {
		t.Fatalf("unexpected health response: code=%d reqID=%s", healthRec.Code, healthRec.Header().Get("X-Request-ID"))
	}

	// 2. Providers list derives capabilities dynamically
	provRec := doRequest(h, http.MethodGet, "/api/v1/providers", "", nil)
	if provRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /providers, got %d: %s", provRec.Code, provRec.Body.String())
	}

	// 3. Preview playlist
	previewBody := `{"platform":"jiosaavn","playlist":"https://www.jiosaavn.com/featured/bollywood/abc123"}`
	rec2 := doRequest(h, http.MethodPost, "/api/v1/playlists/preview", previewBody, nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for /playlists/preview, got %d: %s", rec2.Code, rec2.Body.String())
	}

	// 4. Synchronous transfer
	transferBody := `{
		"source_platform": "jiosaavn",
		"target_platform": "ytmusic",
		"source_playlist": "https://www.jiosaavn.com/featured/bollywood/abc123",
		"target_auth": {"access_token": "oauth-tok"}
	}`
	rec3 := doRequest(h, http.MethodPost, "/api/v1/transfers?sync=true", transferBody, nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 for sync /transfers, got %d: %s", rec3.Code, rec3.Body.String())
	}

	var job domain.TransferJob
	if err := json.NewDecoder(rec3.Body).Decode(&job); err != nil {
		t.Fatalf("decode job: %v", err)
	}
	if job.Status != domain.TransferStatusCompleted || job.TargetPlaylistID != "PL_CREATED" || job.Summary.AddedTracks != 1 {
		t.Fatalf("unexpected transfer job: %+v", job)
	}

	// 5. Async transfer returns 202 and completes
	asyncBody := `{
		"source_platform": "jiosaavn",
		"target_platform": "ytmusic",
		"source_playlist": "https://www.jiosaavn.com/featured/bollywood/abc123",
		"dry_run": true
	}`
	recAsync := doRequest(h, http.MethodPost, "/api/v1/transfers", asyncBody, nil)
	if recAsync.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for async /transfers, got %d: %s", recAsync.Code, recAsync.Body.String())
	}
	svc.Wait()

	// 6. List and fetch job
	recList := doRequest(h, http.MethodGet, "/api/v1/transfers", "", nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET /transfers, got %d", recList.Code)
	}
	rec4 := doRequest(h, http.MethodGet, "/api/v1/transfers/"+job.ID, "", nil)
	if rec4.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET job, got %d", rec4.Code)
	}

	// 7. List user playlists on target platform and transfer into chosen existing playlist
	listReq := `{"platform":"ytmusic","auth":{"access_token":"oauth-tok"}}`
	recUserPls := doRequest(h, http.MethodPost, "/api/v1/playlists/list", listReq, nil)
	if recUserPls.Code != http.StatusOK {
		t.Fatalf("expected 200 for POST /playlists/list, got %d: %s", recUserPls.Code, recUserPls.Body.String())
	}
	var listResp struct {
		Playlists []domain.Playlist `json:"playlists"`
	}
	if err := json.NewDecoder(recUserPls.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode /playlists/list: %v", err)
	}
	if len(listResp.Playlists) != 1 || listResp.Playlists[0].ID != "PL_EXISTING" {
		t.Fatalf("unexpected listed playlists: %+v", listResp.Playlists)
	}

	existingBody := `{
		"source_platform": "jiosaavn",
		"target_platform": "ytmusic",
		"source_playlist": "https://www.jiosaavn.com/featured/bollywood/abc123",
		"target_playlist_id": "PL_EXISTING",
		"target_auth": {"access_token": "oauth-tok"}
	}`
	recExisting := doRequest(h, http.MethodPost, "/api/v1/transfers?sync=true", existingBody, nil)
	if recExisting.Code != http.StatusOK {
		t.Fatalf("expected 200 for transfer to existing playlist, got %d: %s", recExisting.Code, recExisting.Body.String())
	}
	var existingJob domain.TransferJob
	if err := json.NewDecoder(recExisting.Body).Decode(&existingJob); err != nil {
		t.Fatalf("decode existingJob: %v", err)
	}
	if existingJob.TargetPlaylistID != "PL_EXISTING" || existingJob.TargetPlaylist != "My Existing Mix" || existingJob.Summary.AddedTracks != 1 {
		t.Fatalf("unexpected existingJob: %+v", existingJob)
	}
}

func TestAPI_ErrorMappingAndStrictJSON(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()

	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{
			name:       "unknown_json_field",
			method:     http.MethodPost,
			path:       "/api/v1/transfers",
			body:       `{"source_platform":"jiosaavn","target_platform":"ytmusic","source_playlist":"abc","unexpected":true}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "trailing_json_data",
			method:     http.MethodPost,
			path:       "/api/v1/transfers",
			body:       `{"source_platform":"jiosaavn","target_platform":"ytmusic","source_playlist":"abc","dry_run":true}{"extra":1}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing_auth_for_write",
			method:     http.MethodPost,
			path:       "/api/v1/transfers",
			body:       `{"source_platform":"jiosaavn","target_platform":"ytmusic","source_playlist":"abc"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "unsupported_target_write",
			method:     http.MethodPost,
			path:       "/api/v1/transfers",
			body:       `{"source_platform":"ytmusic","target_platform":"jiosaavn","source_playlist":"PL1","target_auth":{"access_token":"t"}}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "missing_job_404",
			method:     http.MethodGet,
			path:       "/api/v1/transfers/nonexistent",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "list_playlists_unsupported_platform",
			method:     http.MethodPost,
			path:       "/api/v1/playlists/list",
			body:       `{"platform":"jiosaavn"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(h, tc.method, tc.path, tc.body, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("expected %d, got %d (%s)", tc.wantStatus, rec.Code, rec.Body.String())
			}
			if rec.Header().Get("X-Request-ID") == "" {
				t.Fatal("expected generated X-Request-ID header")
			}
		})
	}
}

func TestAPI_OAuthLoginCallbackAndConnectionUsage(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()

	// 1. Browser redirect on /login
	recRedirect := doRequest(h, http.MethodGet, "/api/v1/auth/ytmusic/login", "", nil)
	if recRedirect.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d", recRedirect.Code)
	}
	loc := recRedirect.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://accounts.google.test/o/oauth2/v2/auth") {
		t.Fatalf("unexpected redirect location: %s", loc)
	}

	// 2. JSON mode on /login
	recLoginJSON := doRequest(h, http.MethodGet, "/api/v1/auth/ytmusic/login?format=json", "", nil)
	if recLoginJSON.Code != http.StatusOK {
		t.Fatalf("expected 200 on json login, got %d", recLoginJSON.Code)
	}
	var loginPayload struct {
		AuthURL string `json:"auth_url"`
		State   string `json:"state"`
	}
	if err := json.NewDecoder(recLoginJSON.Body).Decode(&loginPayload); err != nil {
		t.Fatalf("decode login json: %v", err)
	}

	// 3. Callback exchanges code and returns connection_id
	cbPath := "/api/v1/auth/ytmusic/callback?format=json&code=abc&state=" + url.QueryEscape(loginPayload.State)
	recCB := doRequest(h, http.MethodGet, cbPath, "", nil)
	if recCB.Code != http.StatusOK {
		t.Fatalf("expected 200 on callback, got %d: %s", recCB.Code, recCB.Body.String())
	}
	var conn auth.ConnectionInfo
	if err := json.NewDecoder(recCB.Body).Decode(&conn); err != nil {
		t.Fatalf("decode callback conn: %v", err)
	}
	if conn.ConnectionID == "" || conn.Platform != domain.PlatformYTMusic {
		t.Fatalf("unexpected connection info: %+v", conn)
	}

	// 4. Use connection_id to list playlists and transfer
	listBody := `{"platform":"ytmusic","auth":{"connection_id":"` + conn.ConnectionID + `"}}`
	recList := doRequest(h, http.MethodPost, "/api/v1/playlists/list", listBody, nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 listing playlists with connection_id, got %d: %s", recList.Code, recList.Body.String())
	}

	transferBody := `{
		"source_platform": "jiosaavn",
		"target_platform": "ytmusic",
		"source_playlist": "https://www.jiosaavn.com/featured/bollywood/abc123",
		"target_playlist_id": "PL_EXISTING",
		"target_auth": {"connection_id": "` + conn.ConnectionID + `"}
	}`
	recTr := doRequest(h, http.MethodPost, "/api/v1/transfers?sync=true", transferBody, nil)
	if recTr.Code != http.StatusOK {
		t.Fatalf("expected 200 transferring with connection_id, got %d: %s", recTr.Code, recTr.Body.String())
	}

	// 5. List and delete connections
	recConns := doRequest(h, http.MethodGet, "/api/v1/auth/connections", "", nil)
	if recConns.Code != http.StatusOK {
		t.Fatalf("expected 200 listing connections, got %d", recConns.Code)
	}
	recDel := doRequest(h, http.MethodDelete, "/api/v1/auth/connections/"+conn.ConnectionID, "", nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting connection, got %d", recDel.Code)
	}
	recListAfterDel := doRequest(h, http.MethodPost, "/api/v1/playlists/list", listBody, nil)
	if recListAfterDel.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after deleting connection, got %d", recListAfterDel.Code)
	}
}
