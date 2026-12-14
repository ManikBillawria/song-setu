package ytmusic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
	c := New("https://ytdata.test", "https://ytinnertube.test", &http.Client{
		Transport: handlerTransport{handler: fn},
	})
	c.retryConfig = provider.RetryConfig{
		MaxRetries: 2,
		BaseDelay:  time.Millisecond,
		MaxDelay:   5 * time.Millisecond,
	}
	return c
}

func TestExtractPlaylistID(t *testing.T) {
	tests := []struct {
		name    string
		ref     string
		want    string
		wantErr error
	}{
		{name: "ytmusic_url_with_vl", ref: "https://music.youtube.com/playlist?list=VLPL123", want: "PL123"},
		{name: "youtube_url", ref: "https://www.youtube.com/playlist?list=PLabc", want: "PLabc"},
		{name: "raw_id", ref: "PLxyz", want: "PLxyz"},
		{name: "empty", ref: "", wantErr: provider.ErrInvalidInput},
		{name: "missing_list_param", ref: "https://music.youtube.com/watch?v=123", wantErr: provider.ErrInvalidInput},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := extractPlaylistID(tc.ref)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected %v, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got (%q, %v), want %q", got, err, tc.want)
			}
		})
	}
}

func TestDataAPI_ReadSearchCreateAddAndRetry(t *testing.T) {
	var addedVideos []string
	var searchAttempts atomic.Int32

	client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-oauth-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/playlists":
			_, _ = w.Write([]byte(`{
				"items": [{
					"id": "PL123",
					"snippet": {"title": "My YT Mix", "description": "Faves", "channelTitle": "Manik"},
					"status": {"privacyStatus": "public"}
				}]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/playlistItems":
			if r.URL.Query().Get("pageToken") == "" {
				_, _ = w.Write([]byte(`{
					"nextPageToken": "page2",
					"items": [{
						"snippet": {"title": "Kesariya", "videoOwnerChannelTitle": "Arijit Singh - Topic"},
						"contentDetails": {"videoId": "vid-1"}
					}]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"items": [{
					"snippet": {"title": "Ilahi", "videoOwnerChannelTitle": "Arijit Singh - Topic"},
					"contentDetails": {"videoId": "vid-2"}
				}]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/videos":
			_, _ = w.Write([]byte(`{
				"items": [
					{"id": "vid-1", "contentDetails": {"duration": "PT4M28S"}},
					{"id": "vid-2", "contentDetails": {"duration": "PT3M49S"}}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/search":
			if searchAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{
				"items": [{
					"id": {"videoId": "vid-1"},
					"snippet": {"title": "Kesariya", "channelTitle": "Sony Music India"}
				}]
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/playlists":
			_, _ = w.Write([]byte(`{
				"id": "PL_NEW",
				"snippet": {"title": "Transferred", "description": "Desc"},
				"status": {"privacyStatus": "private"}
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/playlistItems":
			var body struct {
				Snippet struct {
					PlaylistID string `json:"playlistId"`
					ResourceID struct {
						VideoID string `json:"videoId"`
					} `json:"resourceId"`
				} `json:"snippet"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode playlistItems body: %v", err)
			}
			addedVideos = append(addedVideos, body.Snippet.PlaylistID+":"+body.Snippet.ResourceID.VideoID)
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	auth := domain.PlatformAuth{AccessToken: "test-oauth-token"}

	pl, err := client.GetPlaylist(context.Background(), auth, "https://music.youtube.com/playlist?list=VLPL123")
	if err != nil {
		t.Fatalf("GetPlaylist failed: %v", err)
	}
	if pl.ID != "PL123" || pl.Name != "My YT Mix" || !pl.Public || len(pl.Tracks) != 2 {
		t.Fatalf("unexpected paginated playlist: %+v", pl)
	}
	if pl.Tracks[0].DurationSec != 268 || pl.Tracks[1].DurationSec != 229 {
		t.Fatalf("unexpected durations: %+v", pl.Tracks)
	}

	results, err := client.SearchTrack(context.Background(), auth, domain.Track{Title: "Kesariya", Artists: []string{"Arijit Singh"}})
	if err != nil {
		t.Fatalf("SearchTrack failed after 503 retry: %v", err)
	}
	if searchAttempts.Load() != 2 || len(results) != 1 || results[0].ID != "vid-1" {
		t.Fatalf("unexpected search results: attempts=%d results=%+v", searchAttempts.Load(), results)
	}

	created, err := client.CreatePlaylist(context.Background(), auth, "Transferred", "Desc", false)
	if err != nil || created.ID != "PL_NEW" {
		t.Fatalf("CreatePlaylist failed: pl=%+v err=%v", created, err)
	}

	if err := client.AddTracks(context.Background(), auth, created.ID, []string{"vid-1", "vid-2"}); err != nil {
		t.Fatalf("AddTracks failed: %v", err)
	}
	if len(addedVideos) != 2 {
		t.Fatalf("unexpected addedVideos: %v", addedVideos)
	}
}

func TestInnerTube_CookieAuthAndParsing(t *testing.T) {
	var seenAuthHeader string
	var editedTracks []string

	client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		seenAuthHeader = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{
				"contents": {
					"tabbedSearchResultsRenderer": {
						"tabs": [{
							"tabRenderer": {
								"content": {
									"sectionListRenderer": {
										"contents": [{
											"musicShelfRenderer": {
												"contents": [{
													"musicResponsiveListItemRenderer": {
														"playlistItemData": {"videoId": "yt-song-1"},
														"flexColumns": [
															{"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [{"text": "Kun Faya Kun"}]}}},
															{"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [
																{"text": "A. R. Rahman", "navigationEndpoint": {"browseEndpoint": {"browseEndpointContextSupportedConfigs": {"browseEndpointContextMusicConfig": {"pageType": "MUSIC_PAGE_TYPE_ARTIST"}}}}},
																{"text": " • "},
																{"text": "Rockstar", "navigationEndpoint": {"browseEndpoint": {"browseEndpointContextSupportedConfigs": {"browseEndpointContextMusicConfig": {"pageType": "MUSIC_PAGE_TYPE_ALBUM"}}}}},
																{"text": " • "},
																{"text": "7:53"}
															]}}}
														]
													}
												}]
											}
										}]
									}
								}
							}
						}]
					}
				}
			}`))
		case "/playlist/create":
			_, _ = w.Write([]byte(`{"playlistId": "PL_INNER_1"}`))
		case "/browse/edit_playlist":
			var body struct {
				Actions []struct {
					AddedVideoID string `json:"addedVideoId"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, a := range body.Actions {
				editedTracks = append(editedTracks, a.AddedVideoID)
			}
			_, _ = w.Write([]byte(`{"status": "STATUS_SUCCEEDED"}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})

	client.nowFunc = func() time.Time { return time.Unix(1700000000, 0) }
	auth := domain.PlatformAuth{Cookie: "SAPISID=secret123; SID=abc"}

	tracks, err := client.SearchTrack(context.Background(), auth, domain.Track{Title: "Kun Faya Kun"})
	if err != nil {
		t.Fatalf("InnerTube SearchTrack failed: %v", err)
	}
	if !strings.HasPrefix(seenAuthHeader, "SAPISIDHASH 1700000000_") {
		t.Fatalf("expected SAPISIDHASH authorization header, got %q", seenAuthHeader)
	}
	if len(tracks) != 1 || tracks[0].ID != "yt-song-1" || tracks[0].DurationSec != 473 || tracks[0].Album != "Rockstar" {
		t.Fatalf("unexpected InnerTube parsed track: %+v", tracks)
	}

	pl, err := client.CreatePlaylist(context.Background(), auth, "Sufi", "Desc", true)
	if err != nil || pl.ID != "PL_INNER_1" {
		t.Fatalf("CreatePlaylist InnerTube failed: pl=%+v err=%v", pl, err)
	}
	if err := client.AddTracks(context.Background(), auth, pl.ID, []string{"yt-song-1"}); err != nil {
		t.Fatalf("AddTracks InnerTube failed: %v", err)
	}
	if len(editedTracks) != 1 || editedTracks[0] != "yt-song-1" {
		t.Fatalf("unexpected editedTracks: %v", editedTracks)
	}

	if _, err := client.CreatePlaylist(context.Background(), domain.PlatformAuth{}, "NoAuth", "", false); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized without auth, got %v", err)
	}
}

func TestListPlaylists_DataAPIAndInnerTube(t *testing.T) {
	t.Run("data_api_paginated", func(t *testing.T) {
		client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/playlists" || r.URL.Query().Get("mine") != "true" {
				t.Fatalf("unexpected request: %s?%s", r.URL.Path, r.URL.RawQuery)
			}
			if r.URL.Query().Get("pageToken") == "" {
				_, _ = w.Write([]byte(`{
					"nextPageToken": "p2",
					"items": [{
						"id": "PL_ONE",
						"snippet": {"title": "Workout", "description": "Gym", "channelTitle": "Manik"},
						"status": {"privacyStatus": "private"},
						"contentDetails": {"itemCount": 14}
					}]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"items": [{
					"id": "PL_TWO",
					"snippet": {"title": "Chill", "channelTitle": "Manik"},
					"status": {"privacyStatus": "public"},
					"contentDetails": {"itemCount": 8}
				}]
			}`))
		})

		pls, err := client.ListPlaylists(context.Background(), domain.PlatformAuth{AccessToken: "tok"})
		if err != nil {
			t.Fatalf("ListPlaylists DataAPI failed: %v", err)
		}
		if len(pls) != 2 || pls[0].ID != "PL_ONE" || pls[0].TrackCount != 14 || pls[1].ID != "PL_TWO" || !pls[1].Public {
			t.Fatalf("unexpected playlists: %+v", pls)
		}
	})

	t.Run("innertube_library", func(t *testing.T) {
		client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/browse" {
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
			_, _ = w.Write([]byte(`{
				"contents": {
					"singleColumnBrowseResultsRenderer": {
						"tabs": [{
							"tabRenderer": {
								"content": {
									"sectionListRenderer": {
										"contents": [{
											"gridRenderer": {
												"items": [
													{
														"musicTwoRowItemRenderer": {
															"title": {"runs": [{"text": "Liked Music"}]},
															"navigationEndpoint": {"browseEndpoint": {"browseId": "VLLM"}}
														}
													},
													{
														"musicTwoRowItemRenderer": {
															"title": {"runs": [{"text": "Late Night Drives"}]},
															"subtitle": {"runs": [{"text": "Playlist • 23 songs"}]},
															"navigationEndpoint": {"browseEndpoint": {"browseId": "VLPL_DRIVE"}}
														}
													}
												]
											}
										}]
									}
								}
							}
						}]
					}
				}
			}`))
		})

		pls, err := client.ListPlaylists(context.Background(), domain.PlatformAuth{Cookie: "SAPISID=abc"})
		if err != nil {
			t.Fatalf("ListPlaylists InnerTube failed: %v", err)
		}
		if len(pls) != 1 || pls[0].ID != "PL_DRIVE" || pls[0].Name != "Late Night Drives" || pls[0].TrackCount != 23 {
			t.Fatalf("unexpected InnerTube playlists: %+v", pls)
		}
	})

	t.Run("missing_auth", func(t *testing.T) {
		client := newTestClient(func(http.ResponseWriter, *http.Request) {})
		if _, err := client.ListPlaylists(context.Background(), domain.PlatformAuth{}); !errors.Is(err, provider.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized, got %v", err)
		}
	})
}
