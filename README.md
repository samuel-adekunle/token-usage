# token-usage

Local Antigravity CLI and OpenCode V2 token telemetry analyzer, SQLite rollup store, interactive dashboard, and Tailnet HTTP server.

## Architecture

The backend and CLI are compiled as a single static Go 1.26 binary (`CGO_ENABLED=0`) using pure-Go `modernc.org/sqlite` for both read-only source ingestion and materialized rollup storage. The dashboard application shell (`index.html`, `app.js`, `styles.css`, `icon.svg`) is built from `frontend/` with Bun + strict TypeScript and embedded directly into the binary via `//go:embed static/*`. By default the dashboard uses local system font fallbacks; set `TOKEN_USAGE_FONT_CSS` to an `https://` stylesheet URL to inject custom web fonts into `index.html`.

## Layout

- `data/pricing.json`: effective-dated PAYG model schedules and upstream catalog mappings
- `cmd/token-usage/main.go`: CLI entry point (`summary`, `refresh`/`dashboard`, `sync-pricing`, `serve start|stop|restart|status`, `_serve-fg`)
- `internal/types/`: shared telemetry, pricing, and date/formatting helpers (ISO 53-week aware, JS-compatible rounding)
- `internal/pricing/`: pricing loader, upstream rate checks (`opencode.ai` and `models.dev`), validation bounds, 24h TTL / 1h backoff ledger updates, `sync-pricing`
- `internal/loaders/`: read-only SQLite (`mode=ro`) + streaming JSONL loaders for Antigravity CLI and OpenCode V2
- `internal/store/`: atomic SQLite materialization (`steps`, `conversations`, `daily_rollup`, `model_rollup`) queried against the immutable temp DB prior to `os.Rename`
- `internal/summary/`: Markdown summary formatter
- `internal/server/`: localhost-only `net/http` server with embedded static assets (`/health`, `/`, `/app.js`, `/styles.css`, `/icon.svg`, `/api/data`, CSRF-protected `POST /api/refresh`)
- `frontend/`: interactive dashboard source (Bun + strict TypeScript) bundled into `internal/server/static/`

## Build & Verify

```bash
cd frontend && bun install && bun run typecheck && bun test && bun run build
cd ..
PATH="/usr/local/go/bin:$PATH" go vet ./...
PATH="/usr/local/go/bin:$PATH" go test -race -count=1 ./...
CGO_ENABLED=0 PATH="/usr/local/go/bin:$PATH" go build -trimpath -o bin/token-usage ./cmd/token-usage
```

## CLI Usage

```bash
bin/token-usage summary --no-price-check
bin/token-usage summary --source opencode --json --no-price-check
bin/token-usage refresh --no-price-check
bin/token-usage sync-pricing --dry-run
bin/token-usage serve status
```

`--duckdb PATH` is retained as a deprecated alias for `--db PATH`.

## Runtime State

- `~/.local/state/token-usage/telemetry.db`: materialized SQLite store (`steps`, `conversations`, `daily_rollup`, `model_rollup`)
- `~/.local/state/token-usage/dashboard-data.json`: latest JSON snapshot served by `/api/data`
- `~/.local/share/token-usage/pricing-ledger.json`: effective-dated auto-detected upstream rate overrides

Stale `telemetry.duckdb` and `telemetry.duckdb.wal` files in the `telemetry.db` directory are removed automatically during refresh.

## Server Security & Configuration

- Binds strictly to `127.0.0.1:8787` (configurable via `--port`).
- Environment variables:
  - `TOKEN_USAGE_ALLOWED_ORIGINS`: comma-separated `https://host[:port]` origins allowed on `POST /api/refresh` (loopback `127.0.0.1`, `localhost`, `::1` are always allowed).
  - `TOKEN_USAGE_PUBLIC_URL`: optional external HTTPS URL returned by `GET /health` (`public_url`) and printed by `serve start`/`serve status`.
  - `TOKEN_USAGE_FONT_CSS`: optional `https://` stylesheet URL injected into served `index.html` (`preconnect` + `stylesheet`).
- Serves only `/`, `/index.html`, `/app.js`, `/styles.css`, `/icon.svg` (`image/svg+xml`), `/health`, `/api/data`, and `POST /api/refresh`. All other paths return `404`.
- `/api/data` supports `?source=all|antigravity|opencode` (default `all`) and `?window=7d|30d|90d|all` (default `all` for API callers; the dashboard UI defaults to `30d`). Windowed queries run read-only against `telemetry.db` and cache per `(telemetry.db, dashboard-data.json)` version until the next refresh. Invalid query values return `400`.
- `POST /api/refresh` rejects cross-site `Sec-Fetch-Site` headers and origins outside `TOKEN_USAGE_ALLOWED_ORIGINS` / loopback (`127.0.0.1`, `localhost`, `::1`, rejecting userinfo, paths, queries, fragments, or non-matching scheme/port, never trusting dynamic `Host`) with `403`.
- Refreshes are serialized with a mutex and written atomically (`CreateTemp` + `Chmod(0o644)` + `Sync` + `Rename`).
