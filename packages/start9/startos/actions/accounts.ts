import { utils } from '@start9labs/start-sdk'
import { buildServerEnv } from '../env'
import { storeJson } from '../fileModels/store.json'
import { firstAccountArgs, reclaimAccountArgs } from '../firstAccount'
import { sdk } from '../sdk'
import { dataDir, mounts, uiAddresses, uiPort } from '../utils'

const { InputSpec, Value } = sdk

/** Run the server CLI in a throwaway container on the package volume (the server must be stopped). */
async function cli(effects: Parameters<typeof uiAddresses>[0], args: string[], input?: string) {
  const settings = (await storeJson.read().once()) ?? {}
  const addresses = (await uiAddresses(effects).once()) ?? []
  const { env } = buildServerEnv(settings, addresses, uiPort)
  return sdk.SubContainer.withTemp(
    effects,
    { imageId: 'main' },
    mounts(),
    'timestamp-cli',
    async (sub) => {
      const r = await sub.exec(
        ['/usr/local/bin/timestamp-run', ...args],
        {
          env: {
            TIMESTAMP_DATA_DIR: dataDir,
            TIMESTAMP_DATA: dataDir,
            ...env,
          },
          input,
        },
        120_000,
      )
      const out = `${r.stdout}`.trim()
      const err = `${r.stderr}`.trim()
      if (r.exitCode !== 0) throw new Error(err || out || `timestamp ${args[0]} failed`)
      return out
    },
  )
}

export const createAdmin = sdk.Action.withInput(
  'create-admin',

  async () => ({
    name: 'Create First Account',
    description:
      'Create the first admin account and initial archive so you can sign in without a shell. Works once: after any account exists, invite people from the app instead.',
    warning: null,
    allowedStatuses: 'only-stopped',
    group: 'Access',
    visibility: 'enabled',
  }),

  InputSpec.of({
    username: Value.text({
      name: 'Username',
      description: 'Starts with a lowercase letter or digit; may include ".", "_", or "-" (max 32 chars).',
      required: true,
      default: null,
      placeholder: 'sam',
      patterns: [
        {
          regex: '^[a-z0-9][a-z0-9._-]{0,31}$',
          description: '1–32 chars, starting with a lowercase letter or digit',
        },
      ],
    }),
    displayName: Value.text({
      name: 'Display Name (optional)',
      description: 'Friendly name shown in your timeline.',
      required: false,
      default: null,
      placeholder: 'Sam',
      maxLength: 80,
    }),
    npub: Value.text({
      name: 'Your npub (optional)',
      description:
        'Enter an npub or 64-character hex pubkey if you also want to sign in with Nostr. You get a password either way.',
      required: false,
      default: null,
      placeholder: 'npub1…',
      patterns: [
        {
          regex: '^(npub1[02-9ac-hj-np-z]{58}|[0-9a-f]{64})$',
          description: 'An npub1… or 64-character hex key',
        },
      ],
    }),
    archiveTitle: Value.text({
      name: 'First Archive Name',
      description: 'Name for your initial family archive (you can add more in the app).',
      required: true,
      default: 'Family',
      placeholder: 'Family',
      maxLength: 80,
    }),
  }),

  async () => null,

  async ({ effects, input }) => {
    const password = utils.getDefaultString({ charset: 'a-k,m-z,A-H,J-N,P-Z,2-9', len: 24 })
    await cli(effects, firstAccountArgs(input), `${password}\n`)
    return {
      version: '1',
      title: 'Account created',
      message: `Save this password now: it is shown only once. Start TimeStamp, open the Web UI, and sign in as "${input.username}" with it${input.npub ? ', or with your Nostr key' : ''}.`,
      result: { type: 'single', value: password, masked: true, copyable: true, qr: false },
    }
  },
)

export const reclaimAccount = sdk.Action.withInput(
  'reclaim-account',

  async () => ({
    name: 'Reset an Account',
    description:
      'For someone locked out or recovering an unclaimed account: revokes all sessions and tokens and sets a new password (shown once).',
    warning: 'Every active session, API token, and trusted device for this account is revoked.',
    allowedStatuses: 'only-stopped',
    group: 'Access',
    visibility: 'enabled',
  }),

  InputSpec.of({
    username: Value.text({
      name: 'Username',
      description: 'The account username to reset.',
      required: true,
      default: null,
      placeholder: 'sam',
    }),
    npub: Value.text({
      name: 'Attach npub (optional)',
      description: 'Optional Nostr npub or 64-character hex pubkey to attach to this account.',
      required: false,
      default: null,
      placeholder: 'npub1…',
      patterns: [
        {
          regex: '^(npub1[02-9ac-hj-np-z]{58}|[0-9a-f]{64})$',
          description: 'An npub1… or 64-character hex key',
        },
      ],
    }),
    grantAdmin: Value.toggle({
      name: 'Grant Admin Role',
      description: 'Promote this account to server admin if needed.',
      default: false,
    }),
  }),

  async () => null,

  async ({ effects, input }) => {
    const password = utils.getDefaultString({ charset: 'a-k,m-z,A-H,J-N,P-Z,2-9', len: 24 })
    await cli(effects, reclaimAccountArgs(input), `${password}\n`)
    return {
      version: '1',
      title: 'Password reset',
      message: `Save this password now: it is shown only once. All previous sessions and tokens for "${input.username}" have been revoked. Start TimeStamp and sign in.`,
      result: { type: 'single', value: password, masked: true, copyable: true, qr: false },
    }
  },
)
