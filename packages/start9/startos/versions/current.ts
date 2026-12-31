import { IMPOSSIBLE, VersionInfo } from '@start9labs/start-sdk'

/** Latest wrapper revision. Bump `version` in place unless a data migration is required. */
export const current = VersionInfo.of({
  version: '0.1.0:0',
  releaseNotes: {
    en_US:
      '0.1.0: Initial StartOS package for TimeStamp. Stores plain-folder archives at /data/server on the main volume, supports multi-address StartOS hosting (LAN, StartTunnel, Tor), includes built-in themes (plain, wall, nightglass, festival, chamber, heirloom), and provides Create First Account, Choose Link Address, Configure TimeStamp, and Reset an Account actions.',
  },
  migrations: {
    up: async () => {},
    down: IMPOSSIBLE,
  },
})
