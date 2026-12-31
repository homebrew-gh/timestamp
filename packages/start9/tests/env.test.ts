import assert from 'node:assert/strict'
import { test } from 'node:test'
import { buildServerEnv, defaultTimezone, trustedProxies } from '../startos/env.ts'

test('buildServerEnv picks canonical address and lists others in TIMESTAMP_ALSO_URLS', () => {
  const addrs = [
    'https://box.local:49443',
    'https://192.168.1.50:49443',
    'http://abcdefexample.onion',
  ]
  const auto = buildServerEnv({}, addrs, 8765)
  assert.equal(auto.publicUrl, 'https://box.local:49443')
  assert.deepEqual(auto.also, ['https://192.168.1.50:49443', 'http://abcdefexample.onion'])
  assert.equal(auto.env.TIMESTAMP_PUBLIC_URL, 'https://box.local:49443')
  assert.equal(
    auto.env.TIMESTAMP_ALSO_URLS,
    'https://192.168.1.50:49443,http://abcdefexample.onion',
  )
  assert.equal(auto.env.TIMESTAMP_TIMEZONE, defaultTimezone)
  assert.equal(auto.env.TIMESTAMP_TRUST_PROXY, 'true')
  assert.equal(auto.env.TIMESTAMP_TRUSTED_PROXIES, trustedProxies)
  assert.equal(auto.env.OTS_ENABLED, undefined)
  assert.equal(auto.env.OUTBOUND_ALLOWED_HOSTS, undefined)

  const chosen = buildServerEnv({ publicUrl: 'https://192.168.1.50:49443/' }, addrs, 8765)
  assert.equal(chosen.publicUrl, 'https://192.168.1.50:49443')
  assert.deepEqual(chosen.also, ['https://box.local:49443', 'http://abcdefexample.onion'])
})

test('buildServerEnv falls back to localhost when StartOS has no addresses yet', () => {
  const res = buildServerEnv({}, [], 8765)
  assert.equal(res.publicUrl, 'http://localhost:8765')
  assert.equal(res.env.TIMESTAMP_ALSO_URLS, '')
})

test('buildServerEnv maps optional integrations and deduplicates OUTBOUND_ALLOWED_HOSTS', () => {
  const res = buildServerEnv(
    {
      timezone: 'America/Chicago',
      otsEnabled: true,
      transcribeUrl: 'http://whisper.local:8000/v1/audio/transcriptions',
      transcribeModel: 'whisper-large',
      embedUrl: 'http://ollama.local:11434/v1/embeddings',
      embedModel: 'nomic-embed-text',
      outboundAllowedHosts: 'whisper.local, 10.0.0.5',
    },
    ['https://box.local:49443'],
    8765,
  )
  assert.equal(res.env.TIMESTAMP_TIMEZONE, 'America/Chicago')
  assert.equal(res.env.OTS_ENABLED, 'true')
  assert.equal(res.env.TRANSCRIBE_URL, 'http://whisper.local:8000/v1/audio/transcriptions')
  assert.equal(res.env.TRANSCRIBE_MODEL, 'whisper-large')
  assert.equal(res.env.EMBED_URL, 'http://ollama.local:11434/v1/embeddings')
  assert.equal(res.env.EMBED_MODEL, 'nomic-embed-text')
  assert.equal(res.env.OUTBOUND_ALLOWED_HOSTS, 'whisper.local,10.0.0.5,ollama.local')
})
