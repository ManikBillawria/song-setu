package jiosaavn

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/provider"
)

type handlerTransport struct {
	handler http.Handler
}

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func newTestClient(fn http.HandlerFunc) *Client {
	c := New("https://jiosaavn.test", &http.Client{
		Transport: handlerTransport{handler: fn},
	})
	c.retryConfig = provider.RetryConfig{
		MaxRetries: 2,
		BaseDelay:  time.Millisecond,
		MaxDelay:   5 * time.Millisecond,
	}
	return c
}

func TestCapabilities_ReadAndSearchOnly(t *testing.T) {
	c := newTestClient(func(http.ResponseWriter, *http.Request) {})
	caps := provider.CapabilitiesOf(c)
	if !caps.CanReadPlaylist || !caps.CanSearchTrack || caps.CanWritePlaylist {
		t.Fatalf("unexpected JioSaavn capabilities: %+v", caps)
	}
	if _, ok := any(c).(provider.PlaylistWriter); ok {
		t.Fatal("jiosaavn.Client should not implement provider.PlaylistWriter")
	}
}

func TestGetPlaylist_TableCases(t *testing.T) {
	client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("__call") {
		case "webapi.get":
			if q.Get("token") == "missing" {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"id": "159470188",
				"title": "Hindi &amp; Chill",
				"header_desc": "Best tracks &quot;ever&quot;",
				"username": "JioSaavn",
				"perma_url": "https://www.jiosaavn.com/featured/hindi-chill/8MT-LQlP35c_",
				"list": [{
					"id": "song-1",
					"title": "Kesariya (From &quot;Brahmastra&quot;)",
					"more_info": {
						"album": "Brahmastra",
						"duration": "268",
						"artistMap": {"primary_artists": [{"name": "Pritam"}, {"name": "Arijit Singh"}]}
					}
				}]
			}`))
		case "playlist.getDetails":
			_, _ = w.Write([]byte(`{
				"id": "159470188",
				"listname": "Numeric Playlist",
				"list": [{
					"id": "song-2",
					"song": "Channa Mereya",
					"primary_artists": "Pritam, Arijit Singh",
					"album": "Ae Dil Hai Mushkil",
					"duration": "289"
				}]
			}`))
		default:
			t.Fatalf("unexpected __call: %s", q.Get("__call"))
		}
	})

	tests := []struct {
		name      string
		ref       string
		wantName  string
		wantTitle string
		wantErr   error
	}{
		{
			name:      "share_url",
			ref:       "https://www.jiosaavn.com/featured/hindi-chill/8MT-LQlP35c_",
			wantName:  "Hindi & Chill",
			wantTitle: `Kesariya (From "Brahmastra")`,
		},
		{
			name:      "numeric_id",
			ref:       "159470188",
			wantName:  "Numeric Playlist",
			wantTitle: "Channa Mereya",
		},
		{
			name:    "empty_ref",
			ref:     "   ",
			wantErr: provider.ErrInvalidInput,
		},
		{
			name:    "url_without_token",
			ref:     "https://www.jiosaavn.com/",
			wantErr: provider.ErrInvalidInput,
		},
		{
			name:    "not_found",
			ref:     "missing",
			wantErr: provider.ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pl, err := client.GetPlaylist(context.Background(), domain.PlatformAuth{}, tc.ref)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected %v, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetPlaylist failed: %v", err)
			}
			if pl.Name != tc.wantName || len(pl.Tracks) == 0 || pl.Tracks[0].Title != tc.wantTitle {
				t.Fatalf("unexpected playlist: %+v", pl)
			}
		})
	}
}

func TestSearchTrack_RetriesOn429(t *testing.T) {
	var attempts atomic.Int32
	client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{
			"results": [{
				"id": "saavn-99",
				"title": "Apna Bana Le",
				"more_info": {
					"album": "Bhediya",
					"duration": "261",
					"artistMap": {"primary_artists": [{"name": "Arijit Singh"}]}
				}
			}]
		}`))
	})

	results, err := client.SearchTrack(context.Background(), domain.PlatformAuth{}, domain.Track{
		Title:   "Apna Bana Le",
		Artists: []string{"Arijit Singh"},
	})
	if err != nil {
		t.Fatalf("SearchTrack failed after retry: %v", err)
	}
	if attempts.Load() != 2 || len(results) != 1 || results[0].ID != "saavn-99" {
		t.Fatalf("unexpected retry outcome: attempts=%d results=%+v", attempts.Load(), results)
	}
}
