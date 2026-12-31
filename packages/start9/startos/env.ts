export const defaultTimezone = 'America/New_York'
export const trustedProxies =
  '127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7'

export interface ServerSettings {
  publicUrl?: string
  timezone?: string
  otsEnabled?: boolean
  transcribeUrl?: string
  transcribeModel?: string
  embedUrl?: string
  embedModel?: string
  outboundAllowedHosts?: string
}

const hostnameOf = (raw: string): string | null => {
  const trimmed = raw.trim()
  if (!trimmed || !URL.canParse(trimmed)) return null
  const host = new URL(trimmed).hostname
  return host ? host : null
}

const mergeAllowlist = (raw: string, urls: string[]): string => {
  const out = new Set<string>()
  for (const part of raw.split(',')) {
    const item = part.trim()
    if (item) out.add(item)
  }
  for (const u of urls) {
    const host = hostnameOf(u)
    if (host) out.add(host)
  }
  return [...out].join(',')
}

/** Pure helper that maps StartOS settings and UI addresses to TimeStamp serve env vars. */
export const buildServerEnv = (
  settings: ServerSettings,
  addresses: string[],
  uiPort: number,
): { publicUrl: string; also: string[]; env: Record<string, string> } => {
  const chosen = (settings.publicUrl ?? '').trim().replace(/\/+$/, '')
  const publicUrl = chosen || addresses[0] || `http://localhost:${uiPort}`
  const also = addresses.filter((a) => a !== publicUrl)
  const timezone = (settings.timezone ?? '').trim() || defaultTimezone

  const transcribeUrl = (settings.transcribeUrl ?? '').trim()
  const transcribeModel = (settings.transcribeModel ?? '').trim()
  const embedUrl = (settings.embedUrl ?? '').trim()
  const embedModel = (settings.embedModel ?? '').trim()
  const allowedHosts = mergeAllowlist(settings.outboundAllowedHosts ?? '', [
    transcribeUrl,
    embedUrl,
  ])

  const env: Record<string, string> = {
    TIMESTAMP_PUBLIC_URL: publicUrl,
    TIMESTAMP_ALSO_URLS: also.join(','),
    TIMESTAMP_TIMEZONE: timezone,
    TIMESTAMP_TRUST_PROXY: 'true',
    TIMESTAMP_TRUSTED_PROXIES: trustedProxies,
  }
  if (settings.otsEnabled) env.OTS_ENABLED = 'true'
  if (transcribeUrl) env.TRANSCRIBE_URL = transcribeUrl
  if (transcribeModel) env.TRANSCRIBE_MODEL = transcribeModel
  if (embedUrl) env.EMBED_URL = embedUrl
  if (embedModel) env.EMBED_MODEL = embedModel
  if (allowedHosts) env.OUTBOUND_ALLOWED_HOSTS = allowedHosts

  return { publicUrl, also, env }
}
