# miniflux-epub-bridge

Turn your Miniflux feeds into clean EPUBs for the CrossPoint e-reader.

The bridge runs on your network. It collects unread articles, builds a digest, and serves it to the reader. The reader only downloads and reads.

**[Setup guide](https://www.wath.dev/miniflux-epub-bridge/)**: what you need, then the setup steps for the bridge and the plugin, in order.

[Latest release](https://github.com/warreth/miniflux-epub-bridge/releases/latest)

## What it does

- Builds **Today's Digest**, with your unread articles in one EPUB.
- Builds a separate digest for each Miniflux category.
- Serves single unread articles and your **Starred** items.
- Expands link roundups such as **Hacker News Daily** and **Bubbles Weekly** into one chapter per story.
- Fetches the full article for summary-only feeds such as **Quanta Magazine**.
- Adds optional reader-sized images and a QR code footer. Enable images in EPUB settings.
- Marks articles read in Miniflux when you finish a book.
- Provides an OPDS link for KOReader and other e-readers.

## What you need

- A Miniflux instance and an API key.
- Docker.
- A CrossPoint 2.0 reader on the same network.
- The CrossPoint plugin: [miniflux.crosspoint-plugin](https://github.com/warreth/miniflux.crosspoint-plugin).

## Install

```yaml
services:
  miniflux-epub:
    image: ghcr.io/warreth/miniflux-epub-bridge:latest
    container_name: miniflux-epub
    ports:
      - "8080:8080"
    volumes:
      - ./data:/data
    restart: unless-stopped
```

Save the snippet as `docker-compose.yml`, then start the bridge:

```bash
mkdir -p data
docker compose up -d
```

The image is published to the GitHub Container Registry with every release, for both amd64 and arm64 machines. No local build is needed.

Open `http://<server-address>:8080` from a device on your network. The first-run page asks for your Miniflux URL and API key, checks the connection, and sets up the bridge.

If you only use the bridge on a trusted local network, you can choose **Local network only, no login** during setup. Otherwise, use the admin password and bridge token.

Prefer a binary? Download a Linux build from [Releases](https://github.com/warreth/miniflux-epub-bridge/releases/latest) and run it with `--data-dir ./data`.

## Connect CrossPoint

1. Install the plugin on the reader.
2. Open the bridge's **Connection** page.
3. On the reader, open Web settings, Plugins, Miniflux.
4. Paste the **Bridge URL** and **Bridge token** from the Connection page.
5. Use **Test connection** on the reader, then save.

The Connection page also shows the OPDS URL for other e-readers.

## Everyday use

- **Feeds**: choose which feeds join the digest. Turn on **Expand links** for roundups, and **Full text** for feeds that only publish summaries.
- **EPUB & sync**: choose the views, digest size, read-status mode, images, QR footer, and the morning build time.
- **Generate now & download EPUB**: build and download today's digest immediately.
- **Activity**: see recent builds, expanded links, skipped links, and read-status updates.

The morning build prepares today's EPUB before you wake up, so the reader can fetch it quickly.

## Good to know

- The bridge token protects the device API. Generate or replace it on the Connection page.
- All settings, caches, and state stay in `./data`.
- The timezone is selected in the Web UI. No `TZ` setting is needed.

## If something is not working

- **The reader cannot connect**: use the server's LAN address, not `localhost`, and make sure both devices are on the same network.
- **Miniflux test fails**: use the URL you open in a browser, without `/v1`, and create a fresh API key in Miniflux.
- **Reset the Web UI password**:

```bash
docker exec miniflux-epub /bridge --reset-password
```

- **Update the bridge**:

```bash
docker compose pull
docker compose up -d
```

- **View logs**:

```bash
docker logs miniflux-epub
```

## Development

For source builds, tests, the API, and data layout, see [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md).

## License

MIT. The built-in UI uses Pico CSS, also MIT licensed.
