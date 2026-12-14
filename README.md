# song-setu

An extensible Go microservice for transferring playlists between music streaming platforms, starting with **JioSaavn** and **YouTube Music**.

## Architecture

- `internal/domain`: Canonical platform-agnostic `Track`, `Playlist`, `TrackMatch`, `TransferRequest`, and `TransferJob` models (with `slog.LogValuer` credential redaction on `PlatformAuth`).
- `internal/provider`: Composable capability interfaces (`Provider`, `PlaylistReader`, `TrackSearcher`, `PlaylistWriter`), thread-safe `Registry`, and `DoWithRetry` backoff for `429`/transient `5xx` responses.
  - `internal/provider/jiosaavn`: Implements `PlaylistReader` and `TrackSearcher` for JioSaavn (by share URL or numeric `listid`).
  - `internal/provider/ytmusic`: Implements `PlaylistReader`, `TrackSearcher`, and `PlaylistWriter` for YouTube Music via **YouTube Data API v3** (`access_token` / `api_key`) or **YouTube Music InnerTube** (`cookie` with `SAPISIDHASH` or public read/search).
- `internal/matcher`: Weighted similarity matcher normalizing titles (stripping `(From "...")`, `(feat. ...)`, remaster tags), artist tokens, durations, albums, and ISRC codes.
- `internal/auth`: OAuth 2.0 PKCE login manager, in-memory connection/token store, and automatic token refresh.
- `internal/transfer`: Bounded-concurrency transfer engine, deduplication, dry-run preview mode, cancellable graceful shutdown, and a TTL + capacity-bounded `MemoryStore`.
- `internal/api`: Standard-library HTTP REST server (`net/http`) with strict JSON decoding, `X-Request-ID` tracing, and structured logging.

## Running

```bash
go run ./cmd/server
```

### Configuration (Environment Variables)

| Variable | Default | Description |
| --- | --- | --- |
| `PORT` | `8080` | HTTP listen port |
| `PUBLIC_BASE_URL` | `http://localhost:<PORT>` | Public base URL used to build default OAuth callback URLs |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `HTTP_TIMEOUT` | `20s` | Upstream API request timeout |
| `JOB_TIMEOUT` | `10m` | Maximum runtime for an async transfer job |
| `JOB_TTL` | `24h` | Retention TTL for completed/failed jobs in memory |
| `JOB_MAX_ITEMS` | `1000` | Maximum jobs retained in memory before oldest eviction |
| `AUTH_SESSION_TTL` | `168h` (7d) | Retention TTL for stored OAuth connections |
| `MAX_CONCURRENT_MATCHES` | `5` | Concurrent track searches per transfer job |
| `MATCH_THRESHOLD` | `0.55` | Default minimum confidence score `[0, 1]` |
| `JIOSAAVN_BASE_URL` | `https://www.jiosaavn.com` | JioSaavn base URL |
| `YTMUSIC_DATA_API_BASE_URL` | `https://www.googleapis.com/youtube/v3` | YouTube Data API v3 base URL |
| `YTMUSIC_INNERTUBE_BASE_URL` | `https://music.youtube.com/youtubei/v1` | YouTube Music InnerTube base URL |
| `GOOGLE_CLIENT_ID` / `YTMUSIC_OAUTH_CLIENT_ID` | `""` | Google OAuth 2.0 Client ID for interactive login |
| `GOOGLE_CLIENT_SECRET` / `YTMUSIC_OAUTH_CLIENT_SECRET` | `""` | Google OAuth 2.0 Client Secret (for Web OAuth clients) |
| `YTMUSIC_OAUTH_REDIRECT_URL` | `<PUBLIC_BASE_URL>/api/v1/auth/ytmusic/callback` | Registered OAuth callback URL |

## API Endpoints

- `GET /healthz` — Service health check.
- `GET /api/v1/providers` — List registered platforms and their capabilities.
- `GET /api/v1/auth/{platform}/login` — Redirects the browser to the platform's OAuth 2.0 login/consent page (or returns `{"auth_url": ...}` with `?format=json`).
- `GET /api/v1/auth/{platform}/callback` — OAuth callback that exchanges the code for tokens and returns a `connection_id`.
- `GET /api/v1/auth/connections` — List active stored OAuth connections.
- `DELETE /api/v1/auth/connections/{id}` — Remove a stored OAuth connection.
- `POST /api/v1/playlists/preview` — Fetch and normalize a playlist from a source platform.
- `POST /api/v1/playlists/list` — List existing playlists in a user's account on a target platform (so the user can pick a `target_playlist_id`).
- `POST /api/v1/transfers` — Start an async transfer (`202 Accepted`), or append `?sync=true` to wait (`200 OK`). Supports `"dry_run": true` and `"target_playlist_id"` to append to an existing playlist.
- `GET /api/v1/transfers` — List transfer jobs.
- `GET /api/v1/transfers/{id}` — Inspect a job's status, summary, and track-by-track match details.

### Example: Dry-Run JioSaavn -> YouTube Music

```bash
curl -X POST "http://localhost:8080/api/v1/transfers?sync=true" \
  -H "Content-Type: application/json" \
  -d '{
    "source_platform": "jiosaavn",
    "target_platform": "ytmusic",
    "source_playlist": "https://www.jiosaavn.com/featured/hindi-hits/8MT-LQlP35c_",
    "dry_run": true,
    "deduplicate": true
  }'
```

### Example: Full Transfer to YouTube Music (OAuth Access Token)

```bash
curl -X POST "http://localhost:8080/api/v1/transfers" \
  -H "Content-Type: application/json" \
  -d '{
    "source_platform": "jiosaavn",
    "target_platform": "ytmusic",
    "source_playlist": "https://www.jiosaavn.com/featured/hindi-hits/8MT-LQlP35c_",
    "target_playlist_name": "Hindi Hits (from JioSaavn)",
    "deduplicate": true,
    "target_auth": {
      "access_token": "YOUR_YOUTUBE_OAUTH_ACCESS_TOKEN"
    }
  }'
```

### Example: Interactive Browser Login for YouTube Music

1. Configure your Google OAuth credentials (register `http://localhost:8080/api/v1/auth/ytmusic/callback` as an authorized redirect URI in Google Cloud Console):

```bash
export GOOGLE_CLIENT_ID="your-client-id.apps.googleusercontent.com"
export GOOGLE_CLIENT_SECRET="your-client-secret"
go run ./cmd/server
```

2. Open `http://localhost:8080/api/v1/auth/ytmusic/login` in your browser, sign in, and copy the returned `connection_id`.
3. Pass `"connection_id"` inside `auth` or `target_auth` (the server refreshes expired tokens automatically):

```bash
curl -X POST "http://localhost:8080/api/v1/playlists/list" \
  -H "Content-Type: application/json" \
  -d '{
    "platform": "ytmusic",
    "auth": { "connection_id": "conn_..." }
  }'
```

### Example: Add Songs to an Existing Target Playlist

1. List your playlists on the target platform:

```bash
curl -X POST "http://localhost:8080/api/v1/playlists/list" \
  -H "Content-Type: application/json" \
  -d '{
    "platform": "ytmusic",
    "auth": { "access_token": "YOUR_YOUTUBE_OAUTH_ACCESS_TOKEN" }
  }'
```

2. Pass the chosen playlist ID (or URL) as `target_playlist_id`:

```bash
curl -X POST "http://localhost:8080/api/v1/transfers?sync=true" \
  -H "Content-Type: application/json" \
  -d '{
    "source_platform": "jiosaavn",
    "target_platform": "ytmusic",
    "source_playlist": "https://www.jiosaavn.com/featured/hindi-hits/8MT-LQlP35c_",
    "target_playlist_id": "PL_EXISTING_PLAYLIST_ID",
    "deduplicate": true,
    "target_auth": {
      "access_token": "YOUR_YOUTUBE_OAUTH_ACCESS_TOKEN"
    }
  }'
```

## Adding a New Platform

1. Create `internal/provider/<platform>/client.go` implementing `provider.Provider` plus any combination of `provider.PlaylistReader`, `provider.PlaylistLister`, `provider.TrackSearcher`, and `provider.PlaylistWriter`.
2. Add the platform constant to `internal/domain/models.go` (e.g., `PlatformSpotify`).
3. Register the provider in `cmd/server/main.go` via `registry.Register(...)`.

See [CONTRIBUTING.md](CONTRIBUTING.md) for development and PR guidelines.

## Notes & Disclaimer

- For YouTube Music writes, **YouTube Data API v3** with an OAuth 2.0 `access_token` is the recommended official path.
- JioSaavn's public web endpoint and YouTube Music's InnerTube (`cookie`) path rely on undocumented web APIs that may change or rate-limit without notice; use them in accordance with each platform's Terms of Service.

## License

MIT — see [LICENSE](LICENSE).
