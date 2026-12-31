# TimeStamp

A free, open-source, self-hosted personal and family chronological diary and timeline archive—built as a single Go binary over a plain-folder format designed to outlive any application for decades. Part of the homebrew suite alongside CypherLog and FiatLife.

## Highlights

- **Files outlive software:** Plain folders under `archives/` (`entry.json`, `entry.state.json`, original media, `.ots` proofs) are canonical. SQLite (`modernc.org/sqlite`, WAL + FTS5) is a disposable index that rebuilds cleanly with `timestamp reindex`.
- **Multi-archive & private-by-default:** Run `family`, `personal`, `research`, and `case` archives on one server with strict on-disk visibility boundaries (`family/`, `private/<user>/`, `legacy/<user>/`), selective sharing onto a merged Family Timeline, opt-in `age` encryption, and invisible OpenTimestamps sealing (*Sealing…* / *Sealed*).
- **Intentional storytelling & fuzzy dates:** Record audio, video, or text entries about exact or fuzzy historical dates (e.g., `"Summer 1987"`), with local-day dating, optional word-level transcripts, and "The World That Day" local news/weather snapshots attached only to days that have memories.
- **Sandboxed, swappable themes:** Display-only `<iframe sandbox="allow-scripts">` themes and color palettes over Theme API v1. Ships with built-in defaults (`plain`, `wall`, `nightglass`, `festival`, `chamber`, and `heirloom`), plus additional themes in `themes/` (`chronicle`, `darkroom`) installable as `.zip` bundles and a plain fallback reader at `/read/` so a broken theme never locks you out.
- **Scoped AI-agent & suite interop:** Local `stdio` MCP server (`timestamp mcp`), draft approval workflow, optional per-entry `hidden_from_agents` privacy toggle, `/changes` sync feed, and suite-wide `timestamp:<type>:<id>` links and cards.

## Status

Active development (`v0.1.0-dev`).

- **Phases 0–3 complete:** core server, plain-folder storage & reconciliation, media/world/sealing workflows, theme shell, Theme API v1, `themekit`, and optional search by meaning.
- **Phase 4 in progress / in review:** MCP tools & agent approvals, `/changes` sync feed, local-day dating & missed world-day backfill, suite links/cards, `hidden_from_agents`, and upcoming external media integrations.

See [`ROADMAP.md`](ROADMAP.md) for current details and open decisions.

## Quick Start

### StartOS (Start9)

TimeStamp packages for StartOS 0.4.x live under [`packages/start9/`](packages/start9/).

1. Sideload `timestamp_x86_64.s9pk` (or `timestamp_aarch64.s9pk` on arm64/Pi) from a GitHub release, or build locally:
   ```bash
   cd packages/start9 && npm ci && make x86-import && scripts/test-image.sh
   ```
2. Before starting the service, run **Create First Account** to create your admin user and initial archive (the generated password is shown once).
3. Start TimeStamp and open the **Web UI**. Use **Choose Link Address** to pick the canonical URL for links and **Configure TimeStamp** for time zone, OpenTimestamps, or Whisper/embeddings endpoints.

See [`packages/start9/README.md`](packages/start9/README.md) for prerequisites and local build details.

### Requirements

- **Go** (version listed in [`go.mod`](go.mod))
- *Optional:* `ffmpeg` / `ffprobe` for audio/video transcoding and thumbnails
- *Optional:* Chrome or Chromium for `timestamp theme check`
- *Optional:* OpenAI-compatible HTTP sidecars for transcription (`TRANSCRIBE_URL`) and semantic search (`EMBED_URL`)

### Build & Run

```bash
go build -o timestamp ./cmd/timestamp
./timestamp bootstrap --data ./data
./timestamp serve --data ./data
```

By default the server listens on `http://127.0.0.1:8765`, with the fallback reader at `/read/`.

### Docker / Self-Hosting

```bash
# First run: create the admin account and initial archive inside ./data
docker compose run --rm timestamp bootstrap \
  --username sam --display-name "Sam" --email you@example.com --password "change-me"

# Start the server
docker compose up -d
```

The container runs as a non-root user (`uid 1000`), includes `ffmpeg` and `tzdata`, stores everything in `/data`, and checks `GET /api/v1/health`.

| Environment Variable | Default | Purpose |
| --- | --- | --- |
| `TIMESTAMP_DATA_DIR` | `./data` (`/data` in Docker) | Path to data directory (`TIMESTAMP_DATA` also accepted) |
| `TIMESTAMP_LISTEN` | `127.0.0.1:8765` (`0.0.0.0:8765` in Docker) | HTTP listen address |
| `TIMESTAMP_PUBLIC_URL` | `http://127.0.0.1:8765` | Canonical URL for NIP-98 & cookies |
| `TIMESTAMP_ALSO_URLS` | *(empty)* | Comma-separated extra URLs (LAN, Tailscale, Tor) accepted for CSRF `Origin` & NIP-98 `u` checks |
| `TIMESTAMP_TIMEZONE` | machine zone (else `UTC`) | Home IANA zone for local-day dating & world capture |
| `TIMESTAMP_TRUST_PROXY` | `false` | Trust `X-Forwarded-*` from `TIMESTAMP_TRUSTED_PROXIES` |
| `TIMESTAMP_TRUSTED_PROXIES` | `127.0.0.1/32,::1/128` | Comma-separated proxy IPs/CIDRs |

### Prebuilt Releases & Extra Theme Packs

Run **Actions → Release → Run workflow** on `main` (matching CypherLog and FiatLife). It raises/checks the version, verifies Go + StartOS tests, creates the `v<version>` tag, and publishes:
- StartOS 0.4.x packages: `timestamp_x86_64.s9pk` and `timestamp_aarch64.s9pk` (signed with the `TIMESTAMP_STARTOS_DEV_KEY` repository secret)
- Installable `.zip` theme bundles (`timestamp-theme-<id>-<version>.zip`) and `themes-manifest.json` (built locally via `./scripts/pack-themes.sh`)
- Optional (`publish_standalone`): static binaries for `linux/amd64`, `linux/arm64`, `darwin/amd64`, and `darwin/arm64`, plus multi-arch container image at `ghcr.io/homebrew-gh/timestamp`
- Checksums in `SHA256SUMS`

> **Required secret for releases:** add `TIMESTAMP_STARTOS_DEV_KEY` under **Settings → Secrets and variables → Actions** with the full PEM contents of your StartOS developer key (`~/.startos/developer.key.pem`).

### Theme Development

```bash
./timestamp theme serve ./themes/nightglass
./timestamp theme check ./themes/nightglass
```

See [`docs/THEME_API.md`](docs/THEME_API.md) for the Theme API v1 guide and packaging format.

## CLI Commands

| Command | Description |
| --- | --- |
| `serve` | Run the TimeStamp HTTP API server and scheduled background loops |
| `bootstrap` | Create the first admin account (and optional initial archive) |
| `reclaim` | Restore access to an unclaimed user after archives-only DB recovery |
| `check` | Verify single-filesystem layout, `server.key`, and SQLite migrations |
| `reindex` | Rebuild SQLite index tables from archive folders on disk |
| `backup` | Write a `VACUUM INTO` SQLite backup copy to `<data>/backups/` |
| `restore` | Restore `timestamp.db` from a backup snapshot and reconcile disk |
| `secrets` | Manage encryption keys (`rotate-key`) |
| `mcp` | Serve MCP tools on `stdio` for a local agent (key in `TIMESTAMP_TOKEN`) |
| `theme` | Serve and check a theme against demo data (`theme serve|check <folder>`) |
| `version` | Print version |

## Documentation

- [`BRIEF.md`](BRIEF.md) — Scope anchor: what TimeStamp is, isn't, and settled guardrails
- [`SCHEMA.md`](SCHEMA.md) — Authoritative plain-folder layout, SQLite schema, HTTP API, and MCP surface
- [`ROADMAP.md`](ROADMAP.md) — Open-source reuse map, phases, and status
- [`INVARIANTS.md`](INVARIANTS.md) — Storage, privacy, auth, and concurrency invariants
- [`PLANNING.md`](PLANNING.md) — Product vision and design rationale
- [`docs/THEME_API.md`](docs/THEME_API.md) — Guide to building sandboxed themes
- [`docs/openapi.json`](docs/openapi.json) — OpenAPI 3.1 definition
- [`themes/`](themes/) — Built-in default themes (`nightglass`, `festival`, `chamber`, `heirloom`) plus extra downloadable themes (`chronicle`, `darkroom`)

## License

[MIT](LICENSE)
