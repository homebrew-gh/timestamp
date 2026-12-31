import { buildServerEnv } from './env'
import { storeJson } from './fileModels/store.json'
import { i18n } from './i18n'
import { sdk } from './sdk'
import { mounts, uiAddresses, uiPort } from './utils'

export const main = sdk.setupMain(async ({ effects }) => {
  console.info(i18n('Starting TimeStamp'))

  // Reading both with const() restarts the server when settings or addresses change.
  const settings = (await storeJson.read().const(effects)) ?? {}
  const addresses = (await uiAddresses(effects).const()) ?? []
  const { publicUrl, also, env } = buildServerEnv(settings, addresses, uiPort)
  console.info(`Link address: ${publicUrl}; also answering at: ${also.join(', ') || 'none'}`)

  const subcontainer = await sdk.SubContainer.of(
    effects,
    { imageId: 'main' },
    mounts(),
    'timestamp-sub',
  )

  return sdk.Daemons.of(effects).addDaemon('primary', {
    subcontainer,
    exec: {
      command: ['/usr/local/bin/timestamp-run', 'serve'],
      env,
    },
    ready: {
      display: i18n('Web UI'),
      fn: async () => {
        try {
          const res = await fetch(`http://localhost:${uiPort}/api/v1/health`)
          return res.ok
            ? { result: 'success', message: i18n('The TimeStamp web UI is ready') }
            : { result: 'failure', message: i18n('The TimeStamp web UI is not ready') }
        } catch {
          return { result: 'starting', message: i18n('Starting TimeStamp') }
        }
      },
    },
    requires: [],
  })
})
