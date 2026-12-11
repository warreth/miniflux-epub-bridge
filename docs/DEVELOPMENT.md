# Development

Technical notes for working on the bridge. If you only want to run it, see the
[README](../README.md).

## Requirements

- Go 1.26 or newer.
- Docker for the container build.
- A Miniflux instance for real testing.

## Run from source

```bash
go test ./...
go build -o bridge ./cmd/bridge
./bridge --data-dir ./data --addr :8080
```

CLI flags: `--addr` (default `:8080`), `--data-dir` (default `/data`),
`--reset-password`, `--version`.

## Tests

```bash
go test ./...
go test -race ./...
go vet ./...
```

The real-feed test fetches Hacker News Daily, Bubbles Weekly, and Quanta
Magazine, seeds a local mock Miniflux API, builds EPUBs, and checks the
structure and images:

```bash
go test -tags=live -timeout 20m ./internal/livetest -v
```

## Docker

Every GitHub release runs `.github/workflows/publish-container.yml`, which
builds a multi-arch image (`linux/amd64`, `linux/arm64`) and pushes it to
`ghcr.io/warreth/miniflux-epub-bridge` with the release version, the
`major.minor` tag, and `latest`. The checked-in `docker-compose.yml` runs that
published image, so users never build anything locally.

To try a local build instead:

```bash
docker build -t miniflux-epub-bridge .
docker run --rm -p 8080:8080 -v "$PWD/data:/data" miniflux-epub-bridge
```

The Dockerfile builds a static Go binary and copies it into a distroless
runtime image. There are no required environment variables.

## How it works

```text
Miniflux -> bridge -> EPUB -> CrossPoint reader
```

The bridge reads Miniflux over its API, optionally expands links and asks
Miniflux to scrape full article text. It converts images to 460px grayscale
baseline JPEGs and builds EPUBs with one XHTML file per chapter.

Scraped articles and processed images are cached in `cache/`. A finished digest
is cached for the day, with its entry ids stored in `state.json` for read-status
sync.

## Device API

All routes accept `X-Bridge-Token`, a `?token=` query parameter, or a Bearer
token. An empty configured token means no authentication.

| Route | Purpose |
| --- | --- |
| `GET /api/health` | Connection test and unread count |
| `GET /api/lists` | CrossPoint browse lists |
| `GET /api/catalog` | Catalog pages and search |
| `GET /api/epub/{id}.epub` | Unified EPUB download |
| `GET /api/epub/today.epub` | Today's digest alias |
| `GET /api/epub/category/{id}.epub` | Category digest alias |
| `GET /api/epub/entry/{id}.epub` | Single article alias |
| `POST /api/mark-read` | Mark a finished item read |
| `GET /opds` | OPDS 1.2 catalog |

Catalog ids are `today`, `category-<id>`, or a numeric Miniflux entry id.
Mark-read only acts when the event reports `end_percent: 100`.

## Data layout

- `config.json`: connection, access, feed, and EPUB settings.
- `state.json`: digest-to-entry mappings, recent activity, and pre-generation dates.
- `cache/`: scraped articles, processed images, and prebuilt EPUBs.

Configuration and state are written with temporary files and atomic renames.
The configuration file is owner-only (`0600`).

## Security

- The Web UI uses bcrypt for the admin password and an HTTP-only session cookie.
- The bridge token protects the device API and OPDS.
- The container writes to a root-owned bind mount by default. Use a named volume
  or adjust ownership if you want to run it as a non-root user.
- Article fetching follows links from your feeds. The bridge is intended for a
  trusted network or a reverse proxy with its own access control.

## Plugin contract

The reader plugin lives in
[warreth/miniflux.crosspoint-plugin](https://github.com/warreth/miniflux.crosspoint-plugin).
Its device.json expects the bridge routes and catalog fields above.
