# TimeStamp StartOS package

Runs the TimeStamp Go server ([`cmd/timestamp/`](../../cmd/timestamp/)) as a `.s9pk` for **StartOS 0.4.x**.
Data lives at `/data/server` on the `main` volume, with `archives/` on disk as the canonical source of truth.

- **Addresses:** reads every address StartOS gives the Web UI and passes them to the server
  (`TIMESTAMP_PUBLIC_URL`, `TIMESTAMP_ALSO_URLS`), restarting automatically when they change.
- **Actions:** Create First Account, Choose Link Address, Configure TimeStamp (time zone, OpenTimestamps,
  transcription/embeddings endpoints), and Reset an Account.
- **Backups:** writes a clean `timestamp-<ts>.db` snapshot (preserving its basename so the companion
  `themes-<ts>.zip` is restored too) before StartOS backs up the `main` volume, and runs
  `timestamp restore` after a restore.
- **Themes:** ships built-in defaults (`plain`, `wall`, `nightglass`, `festival`, `chamber`, `heirloom`).

## Prereqs

1. **start-cli** 0.4+: [packaging guide](https://docs.start9.com/packaging/0.4.0.x/environment-setup.html)
2. **Go** (version in `../../go.mod`), **Node.js 22+**, npm, Docker
3. **squashfs-tools** and **squashfs-tools-ng** (`mksquashfs`, `tar2sqfs`)

```bash
sudo apt install squashfs-tools squashfs-tools-ng
```

## Build

Compiles the static Go binary on the host and wraps it in a lightweight Alpine image (`ffmpeg`,
`ca-certificates`, `tzdata`), avoiding `docker buildx`:

```bash
cd packages/start9
npm ci
npm run check
npm test
make x86-import          # → timestamp_x86_64.s9pk (make arm-import on arm64)
make verify
scripts/test-image.sh    # end-to-end Docker test: addresses, CSRF, backup, restore, reclaim, check
```

## Sideload

StartOS → **Sideload** → upload `timestamp_x86_64.s9pk` (or `timestamp_aarch64.s9pk` on arm64/Pi).

StartOS treats a sideload as an update only when the version is higher than the installed one and it is
signed by the same developer key (`TIMESTAMP_STARTOS_DEV_KEY` in GitHub Actions secrets). For a
package-only change, bump the number after the colon in `startos/versions/current.ts` (`0.1.0:0` → `0.1.0:1`).

## Layout

| Path | Purpose |
| --- | --- |
| `startos/` | TypeScript SDK (manifest, main, actions, interfaces, backups) |
| `image/` | Dockerfile and `timestamp-run` entrypoint wrapper |
| `scripts/` | Host-build, local-image pack, and end-to-end image test helpers |
| `tests/` | Node unit tests for address filtering, CLI arg building, and env mapping |
| `instructions.md` | Shown at install time |
