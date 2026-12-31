import { T } from '@start9labs/start-sdk'
import { sdk } from './sdk'
import { dataDir, mounts } from './utils'

/** Records the exact `timestamp-<ts>.db` path so companion `themes-<ts>.zip` is restored too. */
const latestMarker = `${dataDir}/backups/startos-latest.path`

async function run(effects: T.Effects, script: string) {
  await sdk.SubContainer.withTemp(
    effects,
    { imageId: 'main' },
    mounts(),
    'timestamp-backup',
    async (sub) => {
      await sub.execFail(
        ['/bin/sh', '-c', script],
        { env: { TIMESTAMP_DATA_DIR: dataDir, TIMESTAMP_DATA: dataDir } },
        600_000,
      )
    },
  )
}

/**
 * The whole `main` volume is backed up (`archives/`, `secrets/`, `themes/`, `timestamp.db`,
 * and `startos.json`). Before the copy, `timestamp backup` writes a clean SQLite snapshot
 * (plus companion themes zip when custom themes are installed) and stores its path without
 * renaming the file. After a restore, `timestamp restore` restores that snapshot, reconciles
 * from disk, and rotates `sync_epoch` so clients reload.
 */
export const { createBackup, restoreInit } = sdk.setupBackups(async () =>
  sdk.Backups.ofVolumes('main')
    .setPreBackup(async (effects) => {
      await run(
        effects,
        `set -eu
if [ -f "${dataDir}/timestamp.db" ]; then
  out=$(/usr/local/bin/timestamp-run backup)
  p=$(printf '%s\n' "$out" | sed -n 's/^backup written: //p' | tail -n 1)
  if [ -n "$p" ]; then
    mkdir -p "${dataDir}/backups"
    printf '%s\n' "$p" > "${latestMarker}"
  fi
fi`,
      )
    })
    .setPostRestore(async (effects) => {
      await run(
        effects,
        `set -eu
if [ -f "${latestMarker}" ]; then
  p=$(cat "${latestMarker}")
  if [ -n "$p" ] && [ -f "$p" ]; then
    /usr/local/bin/timestamp-run restore "$p"
  fi
fi`,
      )
    }),
)
