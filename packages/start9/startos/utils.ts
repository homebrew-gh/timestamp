import { T } from '@start9labs/start-sdk'
import { usableAddresses } from './addresses'
import { sdk } from './sdk'

/** The TimeStamp server listens here inside the container (TIMESTAMP_LISTEN in the image). */
export const uiPort = 8765

/** The server's data folder, a subfolder of the `main` volume mounted at /data. */
export const dataDir = '/data/server'

/** The volume mount every subcontainer uses. */
export const mounts = () =>
  sdk.Mounts.of().mountVolume({
    volumeId: 'main',
    subpath: null,
    mountpoint: '/data',
    readonly: false,
  })

/**
 * The web UI's addresses, best first: a public SSL domain, then the LAN `.local` SSL address,
 * then any other SSL address, then any remaining usable HTTP/HTTPS address (such as Tor `.onion`).
 */
export const uiAddresses = (effects: T.Effects) =>
  sdk.serviceInterface.getOwn(effects, 'ui', (i) => {
    const info = i?.addressInfo
    if (!info) return [] as string[]
    const domain = info
      .filter({ visibility: 'public', kind: 'domain', predicate: (h) => h.ssl })
      .format()
    const lan = info.filter({ kind: 'mdns', predicate: (h) => h.ssl }).format()
    const ssl = info.filter({ predicate: (h) => h.ssl }).format()
    const all = info.format()
    return usableAddresses([...domain, ...lan, ...ssl, ...all])
  })
