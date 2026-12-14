package jiosaavn

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/manikbillawria/song-setu/internal/domain"
	"github.com/manikbillawria/song-setu/internal/provider"
)

var numericIDPattern = regexp.MustCompile(`^\d+$`)

// Client implements provider.Provider, provider.PlaylistReader, and provider.TrackSearcher for JioSaavn.
type Client struct {
	baseURL     string
	httpClient  *http.Client
	retryConfig provider.RetryConfig
}

var (
	_ provider.Provider       = (*Client)(nil)
	_ provider.PlaylistReader = (*Client)(nil)
	_ provider.TrackSearcher  = (*Client)(nil)
)

// New creates a new JioSaavn provider client.
func New(baseURL string, httpClient *http.Client) *Client {
	baseURL = strings.TrimRight(baseURL, "/")
	if baseURL == "" {
		baseURL = "https://www.jiosaavn.com"
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{
		baseURL:     baseURL,
		httpClient:  httpClient,
		retryConfig: provider.DefaultRetryConfig(),
	}
}

func (c *Client) Info() provider.Info {
	return provider.Info{
		Platform:    domain.PlatformJioSaavn,
		DisplayName: "JioSaavn",
		Capabilities: provider.Capabilities{
			CanReadPlaylist:   true,
			CanWritePlaylist:  false,
			CanSearchTrack:    true,
			RequiresWriteAuth: true,
		},
		AuthMethods: []string{"none (public read & search)"},
	}
}

func (c *Client) GetPlaylist(ctx context.Context, _ domain.PlatformAuth, playlistRef string) (*domain.Playlist, error) {
	ref := strings.TrimSpace(playlistRef)
	if ref == "" {
		return nil, fmt.Errorf("%w: playlist reference is required", provider.ErrInvalidInput)
	}

	params := url.Values{
		"_format":         {"json"},
		"_marker":         {"0"},
		"api_version":     {"4"},
		"ctx":             {"web6dot0"},
		"includeMetaTags": {"0"},
	}

	if numericIDPattern.MatchString(ref) {
		params.Set("__call", "playlist.getDetails")
		params.Set("listid", ref)
	} else {
		token, err := extractPlaylistToken(ref)
		if err != nil {
			return nil, err
		}
		params.Set("__call", "webapi.get")
		params.Set("type", "playlist")
		params.Set("token", token)
	}

	var resp playlistResponse
	if err := c.doAPI(ctx, params, &resp); err != nil {
		return nil, err
	}

	name := cleanText(firstNonEmpty(resp.Title, resp.ListName))
	if resp.ID == "" && name == "" && len(resp.List) == 0 {
		return nil, fmt.Errorf("%w: playlist %q not found on JioSaavn", provider.ErrNotFound, playlistRef)
	}

	tracks := make([]domain.Track, 0, len(resp.List))
	for _, item := range resp.List {
		tracks = append(tracks, item.toDomainTrack())
	}

	return &domain.Playlist{
		ID:          firstNonEmpty(resp.ID, ref),
		Platform:    domain.PlatformJioSaavn,
		Name:        name,
		Description: cleanText(firstNonEmpty(resp.HeaderDesc, resp.Subtitle)),
		Owner:       cleanText(resp.Username),
		Public:      true,
		URL:         resp.PermaURL,
		Tracks:      tracks,
	}, nil
}

func (c *Client) SearchTrack(ctx context.Context, _ domain.PlatformAuth, track domain.Track) ([]domain.Track, error) {
	query := strings.TrimSpace(track.Title)
	if len(track.Artists) > 0 {
		query = strings.TrimSpace(query + " " + track.Artists[0])
	}
	if query == "" {
		return nil, fmt.Errorf("%w: empty search query", provider.ErrInvalidInput)
	}

	params := url.Values{
		"__call":      {"search.getResults"},
		"_format":     {"json"},
		"_marker":     {"0"},
		"api_version": {"4"},
		"ctx":         {"web6dot0"},
		"p":           {"1"},
		"n":           {"10"},
		"q":           {query},
	}

	var resp searchResponse
	if err := c.doAPI(ctx, params, &resp); err != nil {
		return nil, err
	}

	out := make([]domain.Track, 0, len(resp.Results))
	for _, item := range resp.Results {
		out = append(out, item.toDomainTrack())
	}
	return out, nil
}

func (c *Client) doAPI(ctx context.Context, params url.Values, target any) error {
	endpoint := c.baseURL + "/api.php?" + params.Encode()
	resp, err := provider.DoWithRetry(ctx, c.httpClient, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("build jiosaavn request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; song-setu/1.0)")
		return req, nil
	}, true, c.retryConfig)
	if err != nil {
		return fmt.Errorf("jiosaavn request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		return provider.ErrRateLimited
	}
	if resp.StatusCode == http.StatusNotFound {
		return provider.ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("jiosaavn API returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("read jiosaavn response: %w", err)
	}

	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("decode jiosaavn response: %w", err)
	}
	return nil
}

func extractPlaylistToken(ref string) (string, error) {
	if !strings.Contains(ref, "://") && !strings.Contains(ref, "/") {
		return ref, nil
	}
	u, err := url.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("%w: invalid JioSaavn playlist URL %q", provider.ErrInvalidInput, ref)
	}
	cleaned := strings.TrimRight(u.Path, "/")
	if cleaned == "" || cleaned == "/" {
		return "", fmt.Errorf("%w: JioSaavn URL missing playlist token", provider.ErrInvalidInput)
	}
	token := path.Base(cleaned)
	if token == "" || token == "." || token == "/" {
		return "", fmt.Errorf("%w: JioSaavn URL missing playlist token", provider.ErrInvalidInput)
	}
	return token, nil
}

type playlistResponse struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	ListName   string     `json:"listname"`
	Subtitle   string     `json:"subtitle"`
	HeaderDesc string     `json:"header_desc"`
	Username   string     `json:"username"`
	PermaURL   string     `json:"perma_url"`
	List       []songItem `json:"list"`
}

type searchResponse struct {
	Results []songItem `json:"results"`
}

type songItem struct {
	ID             string       `json:"id"`
	Title          string       `json:"title"`
	Song           string       `json:"song"`
	Album          string       `json:"album"`
	PrimaryArtists string       `json:"primary_artists"`
	Singers        string       `json:"singers"`
	Duration       string       `json:"duration"`
	PermaURL       string       `json:"perma_url"`
	MoreInfo       songMoreInfo `json:"more_info"`
}

type songMoreInfo struct {
	Album     string `json:"album"`
	Duration  string `json:"duration"`
	ArtistMap struct {
		PrimaryArtists []artistInfo `json:"primary_artists"`
		Featured       []artistInfo `json:"featured_artists"`
		Artists        []artistInfo `json:"artists"`
	} `json:"artistMap"`
}

type artistInfo struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

func (s songItem) toDomainTrack() domain.Track {
	title := cleanText(firstNonEmpty(s.Title, s.Song))
	album := cleanText(firstNonEmpty(s.MoreInfo.Album, s.Album))
	durStr := firstNonEmpty(s.MoreInfo.Duration, s.Duration)
	durSec, _ := strconv.Atoi(strings.TrimSpace(durStr))

	artists := collectArtists(s)

	return domain.Track{
		ID:          s.ID,
		Platform:    domain.PlatformJioSaavn,
		Title:       title,
		Artists:     artists,
		Album:       album,
		DurationSec: durSec,
		URL:         s.PermaURL,
	}
}

func collectArtists(s songItem) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(name string) {
		name = cleanText(name)
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			out = append(out, name)
		}
	}

	for _, a := range s.MoreInfo.ArtistMap.PrimaryArtists {
		add(a.Name)
	}
	for _, a := range s.MoreInfo.ArtistMap.Featured {
		add(a.Name)
	}
	if len(out) == 0 {
		for _, a := range s.MoreInfo.ArtistMap.Artists {
			if a.Role == "" || strings.EqualFold(a.Role, "primary_artists") || strings.EqualFold(a.Role, "singer") {
				add(a.Name)
			}
		}
	}
	if len(out) == 0 {
		raw := firstNonEmpty(s.PrimaryArtists, s.Singers)
		for _, part := range strings.Split(raw, ",") {
			add(part)
		}
	}
	return out
}

func cleanText(s string) string {
	return strings.TrimSpace(html.UnescapeString(s))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
