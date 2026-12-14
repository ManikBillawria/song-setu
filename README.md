# song-setu

An extensible Go microservice for transferring playlists between music streaming platforms, starting with **JioSaavn** and **YouTube Music**.

## Quick Start

### 1. Start the server

```bash
go run ./cmd/server
```

Or with Docker:

```bash
docker build -t song-setu .
docker run -p 8080:8080 song-setu
```

### 2. Try a dry-run transfer (no login required)

Preview how tracks from a public JioSaavn playlist match on YouTube Music without creating or modifying any playlist:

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

### 3. Transfer to YouTube Music

You can authenticate with YouTube Music either via **built-in browser OAuth login** (`connection_id`), a **direct OAuth `access_token`**, or a browser **`cookie`**.

#### Option A: Built-in Browser OAuth Login (recommended)

1. Register `http://localhost:8080/api/v1/auth/ytmusic/callback` as an authorized redirect URI on your Google Cloud OAuth 2.0 client (with the `https://www.googleapis.com/auth/youtube` scope enabled), then start the server:

   ```bash
   export GOOGLE_CLIENT_ID="your-client-id.apps.googleusercontent.com"
   export GOOGLE_CLIENT_SECRET="your-client-secret"
   go run ./cmd/server
   ```

2. Open `http://localhost:8080/api/v1/auth/ytmusic/login` in your browser, sign in, and copy the `connection_id` shown on the callback page.
3. Pass `"connection_id"` in `target_auth` (the server automatically refreshes expired tokens).

#### Option B: Direct OAuth Access Token

Pass an OAuth 2.0 `access_token` (with `https://www.googleapis.com/auth/youtube` scope) directly in `target_auth`:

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

Async transfers return `202 Accepted` with a job `id`; poll `GET /api/v1/transfers/{id}` for progress and per-track match results (or add `?sync=true` to wait for completion).

### 4. Add songs to an existing target playlist

1. List your existing playlists on the target platform:

   ```bash
   curl -X POST "http://localhost:8080/api/v1/playlists/list" \
     -H "Content-Type: application/json" \
     -d '{
       "platform": "ytmusic",
       "auth": { "connection_id": "conn_..." }
     }'
   ```

2. Pass the chosen playlist ID (or URL) as `target_playlist_id` (with `deduplicate: true` to skip songs already in that playlist):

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
         "connection_id": "conn_..."
       }
     }'
   ```

---

## API Endpoints

| Method & Path | Description |
| --- | --- |
| `GET /healthz` | Service health check |
| `GET /api/v1/providers` | List registered platforms and their capabilities |
| `GET /api/v1/auth/{platform}/login` | Redirect browser to OAuth 2.0 login (or return `{"auth_url": ...}` with `?format=json`) |
| `GET /api/v1/auth/{platform}/callback` | OAuth callback that exchanges the code and returns a `connection_id` |
| `GET /api/v1/auth/connections` | List active stored OAuth connections |
| `DELETE /api/v1/auth/connections/{id}` | Remove a stored OAuth connection |
| `POST /api/v1/playlists/preview` | Fetch and normalize a playlist from a source platform |
| `POST /api/v1/playlists/list` | List existing playlists in a user's account on a target platform |
| `POST /api/v1/transfers` | Start an async transfer (`202 Accepted`), or `?sync=true` (`200 OK`) |
| `GET /api/v1/transfers` | List transfer jobs |
| `GET /api/v1/transfers/{id}` | Inspect job status, summary, and track-by-track match details |

---

## Configuration (Environment Variables)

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

---

## Architecture & Extending

- `internal/domain`: Canonical platform-agnostic `Track`, `Playlist`, `TrackMatch`, `TransferRequest`, and `TransferJob` models (with `slog.LogValuer` credential redaction on `PlatformAuth`).
- `internal/provider`: Composable capability interfaces (`Provider`, `PlaylistReader`, `PlaylistLister`, `TrackSearcher`, `PlaylistWriter`, `OAuthProvider`), thread-safe `Registry`, and `DoWithRetry` backoff for `429`/transient `5xx` responses.
  - `internal/provider/jiosaavn`: Implements `PlaylistReader` and `TrackSearcher` for JioSaavn (by share URL or numeric `listid`).
  - `internal/provider/ytmusic`: Implements `PlaylistReader`, `PlaylistLister`, `TrackSearcher`, `PlaylistWriter`, and `OAuthProvider` for YouTube Music via **YouTube Data API v3** (`connection_id` / `access_token` / `api_key`) or **YouTube Music InnerTube** (`cookie` with `SAPISIDHASH` or public read/search).
- `internal/matcher`: Weighted similarity matcher normalizing titles (stripping `(From "...")`, `(feat. ...)`, remaster tags), artist tokens, durations, albums, and ISRC codes.
- `internal/auth`: OAuth 2.0 PKCE login manager, in-memory connection/token store, and automatic token refresh.
- `internal/transfer`: Bounded-concurrency transfer engine, deduplication, dry-run preview mode, cancellable graceful shutdown, and a TTL + capacity-bounded `MemoryStore`.
- `internal/api`: Standard-library HTTP REST server (`net/http`) with strict JSON decoding, `X-Request-ID` tracing, and structured logging.

### Adding a New Platform

1. Create `internal/provider/<platform>/client.go` implementing `provider.Provider` plus any combination of `provider.PlaylistReader`, `provider.PlaylistLister`, `provider.TrackSearcher`, `provider.PlaylistWriter`, and `provider.OAuthProvider`.
2. Add the platform constant to `internal/domain/models.go` (e.g., `PlatformSpotify`).
3. Register the provider in `cmd/server/main.go` via `registry.Register(...)`.

See [CONTRIBUTING.md](CONTRIBUTING.md) for development and PR guidelines.

## Notes & Disclaimer

- For YouTube Music writes, **YouTube Data API v3** with an OAuth 2.0 `connection_id` / `access_token` is the recommended official path.
- JioSaavn's public web endpoint and YouTube Music's InnerTube (`cookie`) path rely on undocumented web APIs that may change or rate-limit without notice; use them in accordance with each platform's Terms of Service.

## License

MIT — see [LICENSE](LICENSE).
