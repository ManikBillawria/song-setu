package ytmusic

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/provider"
)

const (
	ytMusicOrigin       = "https://music.youtube.com"
	innerTubeSongsParam = "EgWKAQIIAWoKEAMQBBAJEAoQBQ%3D%3D"
)

var (
	isoDurationPattern = regexp.MustCompile(`PT(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?`)
	clockDurPattern    = regexp.MustCompile(`^(?:(\d+):)?(\d{1,2}):(\d{2})$`)
)

// Client implements provider.Provider, PlaylistReader, PlaylistLister, TrackSearcher, PlaylistWriter, and OAuthProvider for YouTube Music.
// It supports YouTube Data API v3 (OAuth AccessToken or APIKey) and YouTube Music InnerTube (Cookie or public).
type Client struct {
	dataAPIBaseURL   string
	innerTubeBaseURL string
	httpClient       *http.Client
	retryConfig      provider.RetryConfig
	oauth            OAuthConfig
	nowFunc          func() time.Time
}

var (
	_ provider.Provider       = (*Client)(nil)
	_ provider.PlaylistReader = (*Client)(nil)
	_ provider.PlaylistLister = (*Client)(nil)
	_ provider.TrackSearcher  = (*Client)(nil)
	_ provider.PlaylistWriter = (*Client)(nil)
	_ provider.OAuthProvider  = (*Client)(nil)
)

// New creates a new YouTube Music provider client.
func New(dataAPIBaseURL, innerTubeBaseURL string, httpClient *http.Client) *Client {
	dataAPIBaseURL = strings.TrimRight(dataAPIBaseURL, "/")
	if dataAPIBaseURL == "" {
		dataAPIBaseURL = "https://www.googleapis.com/youtube/v3"
	}
	innerTubeBaseURL = strings.TrimRight(innerTubeBaseURL, "/")
	if innerTubeBaseURL == "" {
		innerTubeBaseURL = "https://music.youtube.com/youtubei/v1"
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{
		dataAPIBaseURL:   dataAPIBaseURL,
		innerTubeBaseURL: innerTubeBaseURL,
		httpClient:       httpClient,
		retryConfig:      provider.DefaultRetryConfig(),
		nowFunc:          time.Now,
	}
}

func (c *Client) Info() provider.Info {
	return provider.Info{
		Platform:    domain.PlatformYTMusic,
		DisplayName: "YouTube Music",
		Capabilities: provider.Capabilities{
			CanReadPlaylist:   true,
			CanListPlaylists:  true,
			CanWritePlaylist:  true,
			CanSearchTrack:    true,
			RequiresWriteAuth: true,
		},
		AuthMethods: []string{
			"oauth2 browser login (connection_id)",
			"oauth2 access_token (YouTube Data API v3)",
			"cookie (YouTube Music InnerTube SAPISID)",
			"api_key (public read/search)",
		},
	}
}

func (c *Client) GetPlaylist(ctx context.Context, auth domain.PlatformAuth, playlistRef string) (*domain.Playlist, error) {
	playlistID, err := extractPlaylistID(playlistRef)
	if err != nil {
		return nil, err
	}

	if useDataAPI(auth) {
		return c.getPlaylistDataAPI(ctx, auth, playlistID)
	}
	return c.getPlaylistInnerTube(ctx, auth, playlistID)
}

func (c *Client) ListPlaylists(ctx context.Context, auth domain.PlatformAuth) ([]domain.Playlist, error) {
	switch {
	case auth.AccessToken != "":
		return c.listPlaylistsDataAPI(ctx, auth)
	case auth.Cookie != "":
		return c.listPlaylistsInnerTube(ctx, auth)
	default:
		return nil, fmt.Errorf("%w: YouTube Music requires access_token or cookie to list user playlists", provider.ErrUnauthorized)
	}
}

func (c *Client) SearchTrack(ctx context.Context, auth domain.PlatformAuth, track domain.Track) ([]domain.Track, error) {
	query := buildSearchQuery(track)
	if query == "" {
		return nil, fmt.Errorf("%w: empty search query", provider.ErrInvalidInput)
	}

	if useDataAPI(auth) {
		return c.searchTrackDataAPI(ctx, auth, query)
	}
	return c.searchTrackInnerTube(ctx, auth, query)
}

func (c *Client) CreatePlaylist(ctx context.Context, auth domain.PlatformAuth, name, description string, public bool) (*domain.Playlist, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: playlist name cannot be empty", provider.ErrInvalidInput)
	}

	switch {
	case auth.AccessToken != "":
		return c.createPlaylistDataAPI(ctx, auth, name, description, public)
	case auth.Cookie != "":
		return c.createPlaylistInnerTube(ctx, auth, name, description, public)
	default:
		return nil, fmt.Errorf("%w: YouTube Music requires access_token or cookie to create playlists", provider.ErrUnauthorized)
	}
}

func (c *Client) AddTracks(ctx context.Context, auth domain.PlatformAuth, playlistID string, trackIDs []string) error {
	id, err := extractPlaylistID(playlistID)
	if err != nil {
		return err
	}
	if len(trackIDs) == 0 {
		return nil
	}

	switch {
	case auth.AccessToken != "":
		return c.addTracksDataAPI(ctx, auth, id, trackIDs)
	case auth.Cookie != "":
		return c.addTracksInnerTube(ctx, auth, id, trackIDs)
	default:
		return fmt.Errorf("%w: YouTube Music requires access_token or cookie to add tracks", provider.ErrUnauthorized)
	}
}

func useDataAPI(auth domain.PlatformAuth) bool {
	return auth.AccessToken != "" || (auth.APIKey != "" && auth.Cookie == "")
}

func buildSearchQuery(track domain.Track) string {
	parts := make([]string, 0, 2)
	if strings.TrimSpace(track.Title) != "" {
		parts = append(parts, strings.TrimSpace(track.Title))
	}
	if len(track.Artists) > 0 && strings.TrimSpace(track.Artists[0]) != "" {
		parts = append(parts, strings.TrimSpace(track.Artists[0]))
	}
	return strings.Join(parts, " ")
}

func extractPlaylistID(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("%w: playlist reference is required", provider.ErrInvalidInput)
	}

	if strings.Contains(ref, "://") || strings.Contains(ref, "list=") {
		u, err := url.Parse(ref)
		if err != nil {
			return "", fmt.Errorf("%w: invalid YouTube Music playlist URL %q", provider.ErrInvalidInput, ref)
		}
		listID := strings.TrimSpace(u.Query().Get("list"))
		if listID == "" {
			return "", fmt.Errorf("%w: YouTube URL missing 'list' query parameter", provider.ErrInvalidInput)
		}
		return strings.TrimPrefix(listID, "VL"), nil
	}

	return strings.TrimPrefix(ref, "VL"), nil
}

// --- YouTube Data API v3 ---

func (c *Client) getPlaylistDataAPI(ctx context.Context, auth domain.PlatformAuth, playlistID string) (*domain.Playlist, error) {
	metaParams := url.Values{
		"part": {"snippet,status"},
		"id":   {playlistID},
	}
	var metaResp ytPlaylistListResponse
	if err := c.doDataAPI(ctx, http.MethodGet, "/playlists", metaParams, auth, nil, &metaResp); err != nil {
		return nil, err
	}
	if len(metaResp.Items) == 0 {
		return nil, fmt.Errorf("%w: playlist %q not found", provider.ErrNotFound, playlistID)
	}

	meta := metaResp.Items[0]
	tracks := make([]domain.Track, 0)
	videoIDs := make([]string, 0)

	pageToken := ""
	for {
		itemParams := url.Values{
			"part":       {"snippet,contentDetails"},
			"playlistId": {playlistID},
			"maxResults": {"50"},
		}
		if pageToken != "" {
			itemParams.Set("pageToken", pageToken)
		}

		var itemsResp ytPlaylistItemsResponse
		if err := c.doDataAPI(ctx, http.MethodGet, "/playlistItems", itemParams, auth, nil, &itemsResp); err != nil {
			return nil, err
		}

		for _, item := range itemsResp.Items {
			vid := item.ContentDetails.VideoID
			if vid == "" {
				vid = item.Snippet.ResourceID.VideoID
			}
			if vid == "" {
				continue
			}
			artist := cleanArtistName(item.Snippet.VideoOwnerChannelTitle)
			var artists []string
			if artist != "" {
				artists = []string{artist}
			}
			tracks = append(tracks, domain.Track{
				ID:       vid,
				Platform: domain.PlatformYTMusic,
				Title:    item.Snippet.Title,
				Artists:  artists,
				URL:      ytMusicOrigin + "/watch?v=" + vid,
			})
			videoIDs = append(videoIDs, vid)
		}

		if itemsResp.NextPageToken == "" {
			break
		}
		pageToken = itemsResp.NextPageToken
	}

	if err := c.enrichVideoDurationsDataAPI(ctx, auth, tracks, videoIDs); err != nil {
		// Duration enrichment is best-effort; do not fail playlist read.
		_ = err
	}

	return &domain.Playlist{
		ID:          meta.ID,
		Platform:    domain.PlatformYTMusic,
		Name:        meta.Snippet.Title,
		Description: meta.Snippet.Description,
		Owner:       meta.Snippet.ChannelTitle,
		Public:      meta.Status.PrivacyStatus == "public",
		URL:         ytMusicOrigin + "/playlist?list=" + meta.ID,
		TrackCount:  len(tracks),
		Tracks:      tracks,
	}, nil
}

func (c *Client) listPlaylistsDataAPI(ctx context.Context, auth domain.PlatformAuth) ([]domain.Playlist, error) {
	var playlists []domain.Playlist
	pageToken := ""
	for {
		params := url.Values{
			"part":       {"snippet,status,contentDetails"},
			"mine":       {"true"},
			"maxResults": {"50"},
		}
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}

		var resp ytPlaylistListResponse
		if err := c.doDataAPI(ctx, http.MethodGet, "/playlists", params, auth, nil, &resp); err != nil {
			return nil, err
		}

		for _, item := range resp.Items {
			playlists = append(playlists, domain.Playlist{
				ID:          item.ID,
				Platform:    domain.PlatformYTMusic,
				Name:        item.Snippet.Title,
				Description: item.Snippet.Description,
				Owner:       item.Snippet.ChannelTitle,
				Public:      item.Status.PrivacyStatus == "public",
				URL:         ytMusicOrigin + "/playlist?list=" + item.ID,
				TrackCount:  item.ContentDetails.ItemCount,
			})
		}

		if resp.NextPageToken == "" {
			break
		}
		pageToken = resp.NextPageToken
	}
	return playlists, nil
}

func (c *Client) searchTrackDataAPI(ctx context.Context, auth domain.PlatformAuth, query string) ([]domain.Track, error) {
	params := url.Values{
		"part":            {"snippet"},
		"type":            {"video"},
		"videoCategoryId": {"10"},
		"maxResults":      {"10"},
		"q":               {query},
	}

	var resp ytSearchResponse
	if err := c.doDataAPI(ctx, http.MethodGet, "/search", params, auth, nil, &resp); err != nil {
		return nil, err
	}

	tracks := make([]domain.Track, 0, len(resp.Items))
	videoIDs := make([]string, 0, len(resp.Items))
	for _, item := range resp.Items {
		if item.ID.VideoID == "" {
			continue
		}
		artist := cleanArtistName(item.Snippet.ChannelTitle)
		var artists []string
		if artist != "" {
			artists = []string{artist}
		}
		tracks = append(tracks, domain.Track{
			ID:       item.ID.VideoID,
			Platform: domain.PlatformYTMusic,
			Title:    item.Snippet.Title,
			Artists:  artists,
			URL:      ytMusicOrigin + "/watch?v=" + item.ID.VideoID,
		})
		videoIDs = append(videoIDs, item.ID.VideoID)
	}

	_ = c.enrichVideoDurationsDataAPI(ctx, auth, tracks, videoIDs)
	return tracks, nil
}

func (c *Client) enrichVideoDurationsDataAPI(ctx context.Context, auth domain.PlatformAuth, tracks []domain.Track, videoIDs []string) error {
	if len(videoIDs) == 0 {
		return nil
	}
	durations := make(map[string]int, len(videoIDs))
	for start := 0; start < len(videoIDs); start += 50 {
		end := min(start+50, len(videoIDs))
		params := url.Values{
			"part": {"contentDetails"},
			"id":   {strings.Join(videoIDs[start:end], ",")},
		}
		var resp ytVideoListResponse
		if err := c.doDataAPI(ctx, http.MethodGet, "/videos", params, auth, nil, &resp); err != nil {
			return err
		}
		for _, item := range resp.Items {
			durations[item.ID] = parseISODuration(item.ContentDetails.Duration)
		}
	}
	for i := range tracks {
		if d, ok := durations[tracks[i].ID]; ok && d > 0 {
			tracks[i].DurationSec = d
		}
	}
	return nil
}

func (c *Client) createPlaylistDataAPI(ctx context.Context, auth domain.PlatformAuth, name, description string, public bool) (*domain.Playlist, error) {
	privacy := "private"
	if public {
		privacy = "public"
	}

	payload := map[string]any{
		"snippet": map[string]string{
			"title":       name,
			"description": description,
		},
		"status": map[string]string{
			"privacyStatus": privacy,
		},
	}
	params := url.Values{"part": {"snippet,status"}}

	var created ytPlaylistItem
	if err := c.doDataAPI(ctx, http.MethodPost, "/playlists", params, auth, payload, &created); err != nil {
		return nil, err
	}

	return &domain.Playlist{
		ID:          created.ID,
		Platform:    domain.PlatformYTMusic,
		Name:        created.Snippet.Title,
		Description: created.Snippet.Description,
		Owner:       created.Snippet.ChannelTitle,
		Public:      created.Status.PrivacyStatus == "public",
		URL:         ytMusicOrigin + "/playlist?list=" + created.ID,
	}, nil
}

func (c *Client) addTracksDataAPI(ctx context.Context, auth domain.PlatformAuth, playlistID string, trackIDs []string) error {
	params := url.Values{"part": {"snippet"}}
	for _, vid := range trackIDs {
		if vid == "" {
			continue
		}
		payload := map[string]any{
			"snippet": map[string]any{
				"playlistId": playlistID,
				"resourceId": map[string]string{
					"kind":    "youtube#video",
					"videoId": vid,
				},
			},
		}
		if err := c.doDataAPI(ctx, http.MethodPost, "/playlistItems", params, auth, payload, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) doDataAPI(ctx context.Context, method, endpointPath string, params url.Values, auth domain.PlatformAuth, payload any, out any) error {
	if params == nil {
		params = url.Values{}
	}
	if auth.AccessToken == "" && auth.APIKey != "" {
		params.Set("key", auth.APIKey)
	}

	endpoint := c.dataAPIBaseURL + endpointPath
	if encoded := params.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}

	var rawBody []byte
	if payload != nil {
		var err error
		rawBody, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal youtube request: %w", err)
		}
	}

	buildReq := func() (*http.Request, error) {
		var bodyReader io.Reader
		if rawBody != nil {
			bodyReader = bytes.NewReader(rawBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
		if err != nil {
			return nil, fmt.Errorf("build youtube request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		if rawBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if auth.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+auth.AccessToken)
		}
		return req, nil
	}

	return c.executeJSON(ctx, buildReq, method == http.MethodGet, out, "youtube data api")
}

// --- YouTube Music InnerTube ---

func (c *Client) getPlaylistInnerTube(ctx context.Context, auth domain.PlatformAuth, playlistID string) (*domain.Playlist, error) {
	browseID := playlistID
	if !strings.HasPrefix(browseID, "VL") {
		browseID = "VL" + browseID
	}

	payload := c.innerTubeBody(map[string]any{
		"browseId": browseID,
	})

	var raw json.RawMessage
	if err := c.doInnerTube(ctx, "/browse", auth, payload, &raw); err != nil {
		return nil, err
	}

	pl, err := parseInnerTubePlaylist(raw, playlistID)
	if err != nil {
		return nil, err
	}
	pl.TrackCount = len(pl.Tracks)
	return pl, nil
}

func (c *Client) listPlaylistsInnerTube(ctx context.Context, auth domain.PlatformAuth) ([]domain.Playlist, error) {
	payload := c.innerTubeBody(map[string]any{
		"browseId": "FEmusic_liked_playlists",
	})

	var raw json.RawMessage
	if err := c.doInnerTube(ctx, "/browse", auth, payload, &raw); err != nil {
		return nil, err
	}

	return parseInnerTubeLibraryPlaylists(raw), nil
}

func (c *Client) searchTrackInnerTube(ctx context.Context, auth domain.PlatformAuth, query string) ([]domain.Track, error) {
	payload := c.innerTubeBody(map[string]any{
		"query":  query,
		"params": innerTubeSongsParam,
	})

	var raw json.RawMessage
	if err := c.doInnerTube(ctx, "/search", auth, payload, &raw); err != nil {
		return nil, err
	}

	return parseInnerTubeSearchTracks(raw), nil
}

func (c *Client) createPlaylistInnerTube(ctx context.Context, auth domain.PlatformAuth, name, description string, public bool) (*domain.Playlist, error) {
	privacy := "PRIVATE"
	if public {
		privacy = "PUBLIC"
	}
	payload := c.innerTubeBody(map[string]any{
		"title":         name,
		"description":   description,
		"privacyStatus": privacy,
	})

	var resp struct {
		PlaylistID string `json:"playlistId"`
	}
	if err := c.doInnerTube(ctx, "/playlist/create", auth, payload, &resp); err != nil {
		return nil, err
	}
	if resp.PlaylistID == "" {
		return nil, fmt.Errorf("youtube music did not return a playlistId")
	}

	return &domain.Playlist{
		ID:          resp.PlaylistID,
		Platform:    domain.PlatformYTMusic,
		Name:        name,
		Description: description,
		Public:      public,
		URL:         ytMusicOrigin + "/playlist?list=" + resp.PlaylistID,
	}, nil
}

func (c *Client) addTracksInnerTube(ctx context.Context, auth domain.PlatformAuth, playlistID string, trackIDs []string) error {
	actions := make([]map[string]string, 0, len(trackIDs))
	for _, vid := range trackIDs {
		if vid == "" {
			continue
		}
		actions = append(actions, map[string]string{
			"action":       "ACTION_ADD_VIDEO",
			"addedVideoId": vid,
		})
	}
	if len(actions) == 0 {
		return nil
	}

	payload := c.innerTubeBody(map[string]any{
		"playlistId": playlistID,
		"actions":    actions,
	})
	return c.doInnerTube(ctx, "/browse/edit_playlist", auth, payload, nil)
}

func (c *Client) innerTubeBody(extra map[string]any) map[string]any {
	body := map[string]any{
		"context": map[string]any{
			"client": map[string]any{
				"clientName":    "WEB_REMIX",
				"clientVersion": "1.20241120.01.00",
				"hl":            "en",
				"gl":            "IN",
			},
		},
	}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func (c *Client) doInnerTube(ctx context.Context, endpointPath string, auth domain.PlatformAuth, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal innertube request: %w", err)
	}

	endpoint := c.innerTubeBaseURL + endpointPath + "?prettyPrint=false"
	buildReq := func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("build innertube request: %w", err)
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", ytMusicOrigin)
		req.Header.Set("Referer", ytMusicOrigin+"/")
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; song-setu/1.0)")

		if auth.Cookie != "" {
			req.Header.Set("Cookie", auth.Cookie)
			if sapisid := extractSAPISID(auth.Cookie); sapisid != "" {
				req.Header.Set("Authorization", buildSAPISIDHash(sapisid, ytMusicOrigin, c.nowFunc()))
				req.Header.Set("X-Origin", ytMusicOrigin)
			}
		}

		for k, v := range auth.Headers {
			req.Header.Set(k, v)
		}
		return req, nil
	}

	idempotent := endpointPath == "/browse" || endpointPath == "/search"
	return c.executeJSON(ctx, buildReq, idempotent, out, "youtube music innertube")
}

func (c *Client) executeJSON(ctx context.Context, buildReq func() (*http.Request, error), retryOn5xx bool, out any, label string) error {
	resp, err := provider.DoWithRetry(ctx, c.httpClient, buildReq, retryOn5xx, c.retryConfig)
	if err != nil {
		return fmt.Errorf("%s request failed: %w", label, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return fmt.Errorf("read %s response: %w", label, err)
	}

	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %s status %d: %s", provider.ErrUnauthorized, label, resp.StatusCode, strings.TrimSpace(string(body)))
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s returned 404", provider.ErrNotFound, label)
	case http.StatusTooManyRequests:
		return provider.ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s returned status %d: %s", label, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode %s response: %w", label, err)
		}
	}
	return nil
}

func extractSAPISID(cookie string) string {
	for _, part := range strings.Split(cookie, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		if kv[0] == "SAPISID" || kv[0] == "__Secure-3PAPISID" {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

func buildSAPISIDHash(sapisid, origin string, now time.Time) string {
	ts := strconv.FormatInt(now.Unix(), 10)
	sum := sha1.Sum([]byte(ts + " " + sapisid + " " + origin))
	return fmt.Sprintf("SAPISIDHASH %s_%s", ts, hex.EncodeToString(sum[:]))
}

func cleanArtistName(channelTitle string) string {
	name := strings.TrimSpace(channelTitle)
	name = strings.TrimSuffix(name, " - Topic")
	return strings.TrimSpace(name)
}

func parseISODuration(iso string) int {
	m := isoDurationPattern.FindStringSubmatch(iso)
	if len(m) != 4 {
		return 0
	}
	hours, _ := strconv.Atoi(m[1])
	mins, _ := strconv.Atoi(m[2])
	secs, _ := strconv.Atoi(m[3])
	return hours*3600 + mins*60 + secs
}

func parseClockDuration(text string) int {
	m := clockDurPattern.FindStringSubmatch(strings.TrimSpace(text))
	if len(m) != 4 {
		return 0
	}
	hours, _ := strconv.Atoi(m[1])
	mins, _ := strconv.Atoi(m[2])
	secs, _ := strconv.Atoi(m[3])
	return hours*3600 + mins*60 + secs
}

// --- Data API DTOs ---

type ytPlaylistListResponse struct {
	NextPageToken string           `json:"nextPageToken"`
	Items         []ytPlaylistItem `json:"items"`
}

type ytPlaylistItem struct {
	ID      string `json:"id"`
	Snippet struct {
		Title        string `json:"title"`
		Description  string `json:"description"`
		ChannelTitle string `json:"channelTitle"`
	} `json:"snippet"`
	Status struct {
		PrivacyStatus string `json:"privacyStatus"`
	} `json:"status"`
	ContentDetails struct {
		ItemCount int `json:"itemCount"`
	} `json:"contentDetails"`
}

type ytPlaylistItemsResponse struct {
	NextPageToken string `json:"nextPageToken"`
	Items         []struct {
		Snippet struct {
			Title                  string `json:"title"`
			VideoOwnerChannelTitle string `json:"videoOwnerChannelTitle"`
			ResourceID             struct {
				VideoID string `json:"videoId"`
			} `json:"resourceId"`
		} `json:"snippet"`
		ContentDetails struct {
			VideoID string `json:"videoId"`
		} `json:"contentDetails"`
	} `json:"items"`
}

type ytSearchResponse struct {
	Items []struct {
		ID struct {
			VideoID string `json:"videoId"`
		} `json:"id"`
		Snippet struct {
			Title        string `json:"title"`
			ChannelTitle string `json:"channelTitle"`
		} `json:"snippet"`
	} `json:"items"`
}

type ytVideoListResponse struct {
	Items []struct {
		ID             string `json:"id"`
		ContentDetails struct {
			Duration string `json:"duration"`
		} `json:"contentDetails"`
	} `json:"items"`
}

// --- InnerTube JSON Walkers ---

func parseInnerTubePlaylist(raw json.RawMessage, playlistID string) (*domain.Playlist, error) {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode innertube playlist: %w", err)
	}

	pl := &domain.Playlist{
		ID:       playlistID,
		Platform: domain.PlatformYTMusic,
		Public:   true,
		URL:      ytMusicOrigin + "/playlist?list=" + playlistID,
	}

	// Extract title/description from musicResponsiveHeaderRenderer or musicDetailHeaderRenderer if present.
	walkMaps(doc, func(m map[string]any) {
		for _, headerKey := range []string{"musicResponsiveHeaderRenderer", "musicDetailHeaderRenderer"} {
			if hdr, ok := m[headerKey].(map[string]any); ok {
				if pl.Name == "" {
					pl.Name = extractRunsText(hdr["title"])
				}
				if pl.Description == "" {
					pl.Description = extractRunsText(hdr["description"])
				}
			}
		}
		if item, ok := m["musicResponsiveListItemRenderer"].(map[string]any); ok {
			if track, ok := parseMusicResponsiveListItem(item); ok {
				pl.Tracks = append(pl.Tracks, track)
			}
		}
	})

	if pl.Name == "" && len(pl.Tracks) == 0 {
		return nil, fmt.Errorf("%w: playlist %q not found on YouTube Music", provider.ErrNotFound, playlistID)
	}
	return pl, nil
}

func parseInnerTubeLibraryPlaylists(raw json.RawMessage) []domain.Playlist {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}

	var playlists []domain.Playlist
	seen := make(map[string]struct{})
	walkMaps(doc, func(m map[string]any) {
		item, ok := m["musicTwoRowItemRenderer"].(map[string]any)
		if !ok {
			return
		}
		browseID := extractString(item, "navigationEndpoint", "browseEndpoint", "browseId")
		if !strings.HasPrefix(browseID, "VL") {
			return
		}
		id := strings.TrimPrefix(browseID, "VL")
		if id == "" || id == "LM" || id == "SE" {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}

		name := extractRunsText(item["title"])
		if name == "" {
			return
		}
		subtitle := extractRunsText(item["subtitle"])
		playlists = append(playlists, domain.Playlist{
			ID:         id,
			Platform:   domain.PlatformYTMusic,
			Name:       name,
			URL:        ytMusicOrigin + "/playlist?list=" + id,
			TrackCount: parseSubtitleTrackCount(subtitle),
		})
	})
	return playlists
}

var songCountPattern = regexp.MustCompile(`(?i)(\d+)\s+(?:songs?|tracks?)`)

func parseSubtitleTrackCount(subtitle string) int {
	m := songCountPattern.FindStringSubmatch(subtitle)
	if len(m) != 2 {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func parseInnerTubeSearchTracks(raw json.RawMessage) []domain.Track {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}

	var tracks []domain.Track
	seen := make(map[string]struct{})
	walkMaps(doc, func(m map[string]any) {
		item, ok := m["musicResponsiveListItemRenderer"].(map[string]any)
		if !ok {
			return
		}
		track, ok := parseMusicResponsiveListItem(item)
		if !ok {
			return
		}
		if _, dup := seen[track.ID]; dup {
			return
		}
		seen[track.ID] = struct{}{}
		tracks = append(tracks, track)
	})
	return tracks
}

func parseMusicResponsiveListItem(item map[string]any) (domain.Track, bool) {
	videoID := extractString(item, "playlistItemData", "videoId")
	if videoID == "" {
		videoID = extractString(item, "overlay", "musicItemThumbnailOverlayRenderer", "content", "musicPlayButtonRenderer", "playNavigationEndpoint", "watchEndpoint", "videoId")
	}
	if videoID == "" {
		return domain.Track{}, false
	}

	cols, _ := item["flexColumns"].([]any)
	var title string
	var artists []string
	var album string
	var durSec int

	if len(cols) > 0 {
		title = extractFlexColumnText(cols[0])
	}
	if len(cols) > 1 {
		metaRuns := extractFlexColumnRuns(cols[1])
		for _, run := range metaRuns {
			text := strings.TrimSpace(run.text)
			if text == "" || text == "•" || text == "·" || strings.EqualFold(text, "Song") || strings.EqualFold(text, "Video") {
				continue
			}
			if d := parseClockDuration(text); d > 0 {
				durSec = d
				continue
			}
			switch run.pageType {
			case "MUSIC_PAGE_TYPE_ARTIST", "MUSIC_PAGE_TYPE_USER_CHANNEL":
				artists = append(artists, text)
			case "MUSIC_PAGE_TYPE_ALBUM":
				album = text
			default:
				if len(artists) == 0 && !strings.Contains(strings.ToLower(text), "views") && !strings.Contains(strings.ToLower(text), "plays") {
					artists = append(artists, text)
				}
			}
		}
	}

	if durSec == 0 {
		if fixedCols, ok := item["fixedColumns"].([]any); ok && len(fixedCols) > 0 {
			if fc, ok := fixedCols[0].(map[string]any); ok {
				if r, ok := fc["musicResponsiveListItemFixedColumnRenderer"].(map[string]any); ok {
					durSec = parseClockDuration(extractRunsText(r["text"]))
				}
			}
		}
	}

	if title == "" {
		return domain.Track{}, false
	}

	return domain.Track{
		ID:          videoID,
		Platform:    domain.PlatformYTMusic,
		Title:       title,
		Artists:     artists,
		Album:       album,
		DurationSec: durSec,
		URL:         ytMusicOrigin + "/watch?v=" + videoID,
	}, true
}

type ytRun struct {
	text     string
	pageType string
}

func extractFlexColumnText(col any) string {
	m, ok := col.(map[string]any)
	if !ok {
		return ""
	}
	r, ok := m["musicResponsiveListItemFlexColumnRenderer"].(map[string]any)
	if !ok {
		return ""
	}
	return extractRunsText(r["text"])
}

func extractFlexColumnRuns(col any) []ytRun {
	m, ok := col.(map[string]any)
	if !ok {
		return nil
	}
	r, ok := m["musicResponsiveListItemFlexColumnRenderer"].(map[string]any)
	if !ok {
		return nil
	}
	textMap, ok := r["text"].(map[string]any)
	if !ok {
		return nil
	}
	runs, ok := textMap["runs"].([]any)
	if !ok {
		return nil
	}
	out := make([]ytRun, 0, len(runs))
	for _, rawRun := range runs {
		rm, ok := rawRun.(map[string]any)
		if !ok {
			continue
		}
		txt, _ := rm["text"].(string)
		pageType := extractString(rm, "navigationEndpoint", "browseEndpoint", "browseEndpointContextSupportedConfigs", "browseEndpointContextMusicConfig", "pageType")
		out = append(out, ytRun{text: txt, pageType: pageType})
	}
	return out
}

func extractRunsText(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if simple, ok := m["simpleText"].(string); ok {
		return strings.TrimSpace(simple)
	}
	runs, ok := m["runs"].([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, rawRun := range runs {
		if rm, ok := rawRun.(map[string]any); ok {
			if txt, ok := rm["text"].(string); ok {
				b.WriteString(txt)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func extractString(root map[string]any, keys ...string) string {
	var cur any = root
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[k]
	}
	s, _ := cur.(string)
	return s
}

func walkMaps(node any, fn func(map[string]any)) {
	switch v := node.(type) {
	case map[string]any:
		fn(v)
		for _, child := range v {
			walkMaps(child, fn)
		}
	case []any:
		for _, child := range v {
			walkMaps(child, fn)
		}
	}
}
