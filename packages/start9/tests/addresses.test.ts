import assert from 'node:assert/strict'
import { test } from 'node:test'
import { usableAddresses } from '../startos/addresses.ts'

test('every address a browser can open is kept once, in order', () => {
  const good = [
    'https://archive.example.com',
    'https://box.local:49443',
    'https://192.168.1.50:49443',
    'https://[fd00::5]:49443',
    'http://abcdefexample.onion',
  ]
  assert.deepEqual(usableAddresses([...good, 'https://box.local:49443/']), good)
})

test('malformed and link-local IPv6 addresses are left out', () => {
  assert.deepEqual(
    usableAddresses([
      'https://box.local:49443',
      'https://[fe80::1%2]:49443',
      'timestamp.startos:8765',
      'ftp://example.com',
      '',
    ]),
    ['https://box.local:49443'],
  )
})
