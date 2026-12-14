# Contributing to song-setu

Contributions are welcome, especially new music platform adapters and track-matching improvements.

## Local Development

Requirements: Go 1.22 or later.

```bash
# Run all tests with the race detector
go test -count=1 -race ./...

# Format and vet code
gofmt -w .
go vet ./...

# Start the server locally
go run ./cmd/server
```

## Adding a Platform Provider

1. Create `internal/provider/<platform>/client.go`.
2. Implement `provider.Provider` (`Info()`) plus the capability interfaces your platform supports:
   - `provider.PlaylistReader` (`GetPlaylist`)
   - `provider.PlaylistLister` (`ListPlaylists`)
   - `provider.TrackSearcher` (`SearchTrack`)
   - `provider.PlaylistWriter` (`CreatePlaylist`, `AddTracks`)
3. Add compile-time interface assertions (for example `var _ provider.PlaylistReader = (*Client)(nil)`).
4. Use `provider.DoWithRetry` for upstream HTTP calls so `429` rate limits and transient `5xx` errors on idempotent requests are handled uniformly.
5. Add unit tests using in-memory `http.RoundTripper` / `httptest.NewRecorder` mocks (avoiding live network calls in unit tests).
6. Register the provider in `cmd/server/main.go` and add its platform constant in `internal/domain/models.go`.

## Pull Requests

- Keep changes focused and covered by unit tests.
- Ensure `gofmt -l .` produces no output and `go test -count=1 -race ./...` passes.
- Never commit API keys, OAuth tokens, cookies, or `.env` files.
