import assert from 'node:assert/strict'
import { test } from 'node:test'
import { firstAccountArgs, reclaimAccountArgs, slugOf } from '../startos/firstAccount.ts'

const npub = 'a'.repeat(64)

test('slugOf normalizes titles and falls back to family', () => {
  assert.equal(slugOf('  The Lake House! '), 'the-lake-house')
  assert.equal(slugOf('---'), 'family')
  assert.equal(slugOf('x'.repeat(80)).length, 48)
})

test('firstAccountArgs always uses --password-stdin and maps title/slug', () => {
  for (const key of [null, npub]) {
    const args = firstAccountArgs({
      username: 'sam',
      displayName: 'Sam',
      archiveTitle: 'The Lake House',
      npub: key,
    })
    assert.ok(args.includes('--password-stdin'), `npub: ${key}`)
    assert.equal(args[args.indexOf('--display-name') + 1], 'Sam')
    assert.equal(args[args.indexOf('--archive') + 1], 'the-lake-house')
    assert.equal(args[args.indexOf('--title') + 1], 'The Lake House')
  }
})

test('firstAccountArgs includes --npub only when supplied', () => {
  const withKey = firstAccountArgs({ username: 'sam', archiveTitle: 'Family', npub })
  assert.equal(withKey[withKey.indexOf('--npub') + 1], npub)
  const withoutKey = firstAccountArgs({ username: 'sam', archiveTitle: 'Family', npub: null })
  assert.ok(!withoutKey.includes('--npub'))
  assert.ok(!withoutKey.includes('--display-name'))
})

test('reclaimAccountArgs uses --password-stdin --enable and optional flags', () => {
  assert.deepEqual(reclaimAccountArgs({ username: 'sam' }), [
    'reclaim',
    'sam',
    '--password-stdin',
    '--enable',
  ])
  assert.deepEqual(reclaimAccountArgs({ username: 'sam', npub, grantAdmin: true }), [
    'reclaim',
    'sam',
    '--password-stdin',
    '--enable',
    '--npub',
    npub,
    '--admin',
  ])
})
