# miniflux-epub-bridge

Turn a Miniflux account into clean EPUBs for a CrossPoint e-reader. The bridge runs next to your feeds, builds one digest or a single article at a time, and sends read status back to Miniflux.

It is a single Go binary in a small container. No Node build step, no external database, and no environment variables to set.

## What it does

- Builds today's digest, per-category digests, single unread articles, and starred articles.
- Expands link roundups such as Hacker News Daily and Bubbles Weekly into one chapter per story.
- Asks Miniflux to fetch the full text for summary-only feeds such as Quanta Magazine.
- Converts article images to 460px grayscale baseline JPEG for the Xteink X4.
- Serves the CrossPoint 2.0 catalog API and a standard OPDS feed.
- Marks entries read on finish, on download, or never, as you choose.
- Pre-builds the morning digest at a time and timezone set in the Web UI.

## Quick start

```yaml
services:
  miniflux-epub:
    build: .
    container_name: miniflux-epub
    ports:
      - "8080:8080"
    volumes:
      - ./data:/data
    restart: unless-stopped
```

```bash
git clone https://github.com/warreth/miniflux-epub-bridge.git
cd miniflux-epub-bridge
mkdir -p data
docker compose up -d
```

Open `http://localhost:8080`, or the server's LAN address if you will read from another device. The first-run page asks for your Miniflux URL and API key. It tests the connection before saving.

If this machine is not reachable from the internet, you can choose **Local network only, no login** during setup. The bridge Web UI and device API are then open to the local network. On any other setup, the Web UI has an admin password and the device API expects a bridge token.

## Connect CrossPoint

Use the **Connection** page after setup. Open that page at the address the reader will use, then copy the values for **Web settings, Plugins, Miniflux** on the reader:

- **Bridge URL**: `http://<your-server>:8080`
- **Bridge token**: generated at setup, or empty when you chose local-only mode
- **OPDS URL**: for KOReader and other OPDS readers

The reader stores these in `config.json` on the SD card. Downloads land in `/Miniflux/`. A `.meta.json` sidecar carries the entry ids so a finished book can mark its articles read.

The matching CrossPoint plugin lives at [warreth/miniflux.crosspoint-plugin](https://github.com/warreth/miniflux.crosspoint-plugin).

## Common settings

The four sections in the Web UI are Connection, Feeds, EPUB & sync, and Activity.

- **Include in Digest**: adds a feed to Today's Digest and its category digest.
- **Link Expansion**: fetches each outbound story in a roundup as its own chapter. Hacker News comment links, discussion links, media files, and self links are skipped.
- **Full text**: for summary-only feeds, asks Miniflux to scrape the article using its own rules.
- **Max entries / unread window**: caps the size of a digest.
- **Mark as read**: on finish, on download, or off. A finish means the last page or the end screen, not just leaving the book.
- **QR footer**: adds a scan code and the source URL to each chapter.
- **Morning build**: pre-generates the day's digest at the chosen time and timezone.

Every generated chapter is a separate XHTML file, with EPUB 3 navigation and an EPUB 2 NCX fallback. Overview pages are grouped by feed and link to each chapter.

## OPDS

Open `http://<your-server>:8080/opds`, or copy the tokenized OPDS URL from the Connection page. The feed lists today's digest, category digests, unread articles, and starred items as EPUB downloads. Search is available with `?q=`.

## Data and reset

Everything persistent lives in the `/data` volume:

- `config.json`: connection, password, token, feed and EPUB settings
- `state.json`: digest to entry mappings and the recent activity log
- `cache/`: scraped articles, processed images, and pre-built EPUBs

The cache is safe to delete. The configuration is written atomically with owner-only permissions.

Forgot the Web UI password? Run this on the Docker host and note the new password it prints:

```bash
docker exec miniflux-epub /bridge --reset-password
```

Login is enabled again after a reset. The command works while the bridge is running.

## Development

Requires Go 1.26 or newer.

```bash
go test ./...
go build -o bridge ./cmd/bridge
./bridge --data-dir ./data --addr :8080
```

Live feed checks use the real Hacker News Daily, Bubbles Weekly, and Quanta Magazine pages through a local Miniflux mock:

```bash
go test -tags=live -timeout 20m ./internal/livetest -v
```

Docker image:

```bash
docker build -t miniflux-epub-bridge .
docker run --rm -p 8080:8080 -v "$PWD/data:/data" miniflux-epub-bridge
```

CLI flags: `--addr` (default `:8080`), `--data-dir` (default `/data`), `--reset-password`, `--version`. Timezones are embedded with `time/tzdata`, so no `TZ` variable is needed.

## Security notes

- Set a bridge token unless the bridge is only reachable on a trusted LAN. The token protects the catalog, downloads, and mark-read calls.
- The API key and bridge token are stored in `config.json` with mode `0600`.
- The container runs as root so the recommended `./data:/data` bind mount is writable without extra setup. The image has no shell or package manager. Use a named volume or adjust ownership if you want to run it as a non-root user.
- Processed articles and images are cached on your own server. No data is sent anywhere else.

## License

MIT. The embedded Pico CSS is MIT licensed; its license is served at `/static/pico.LICENSE`.
