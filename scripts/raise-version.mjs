// Raise the version everywhere it is kept, and prepend release notes to the StartOS package.
// Usage: NOTES='what is new' node scripts/raise-version.mjs patch|minor|major
//
// If the version here was never released (it has no git tag), it is kept as it is: a PR prepared
// it, or the last release raised it and then failed. scripts/release-version.sh checks the result.
import { execFileSync } from 'node:child_process'
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const git = (...a) => execFileSync('git', a, { cwd: root, encoding: 'utf8' })
const read = (f) => readFileSync(join(root, f), 'utf8')

const part = ['major', 'minor', 'patch'].indexOf(process.argv[2])
if (part < 0) throw new Error('Say which part to raise: patch, minor or major.')

const currentPath = 'packages/start9/startos/versions/current.ts'
const old = /^ *version: '(\d+\.\d+\.\d+):\d+'/m.exec(read(currentPath))?.[1]
if (!old) throw new Error(`${currentPath} has no version like 0.1.0:0.`)
if (!git('tag', '--list', `v${old}`).trim()) {
  console.log(`${old} has not been released yet, so it stays.`)
  process.exit()
}
const version = old
  .split('.')
  .map((n, i) => (i < part ? n : i === part ? Number(n) + 1 : 0))
  .join('.')

function merged() {
  const log = git('log', '--first-parent', '--reverse', '--format=%s%n%b%x00', `v${old}..HEAD`)
  return log.split('\0').flatMap((c) => {
    const [subject, ...body] = c.trim().split('\n')
    if (!subject) return []
    if (subject.startsWith('Merge pull request #')) return body.find((l) => l.trim()) ?? []
    return / \(#\d+\)$/.test(subject) ? subject.replace(/ \(#\d+\)$/, '') : []
  })
}

const listMigrations = (ref) => {
  try {
    const out = ref
      ? git('ls-tree', '--name-only', ref, 'internal/db/migrations')
      : git('ls-files', 'internal/db/migrations')
    return new Set(out.split('\n').filter((f) => f.endsWith('.sql')))
  } catch {
    return new Set()
  }
}
const before = listMigrations(`v${old}`)
const newData = [...listMigrations('')].some((m) => !before.has(m))

const sentence = (s) => s.replace(/\s+/g, ' ').trim().replace(/([^.!?])$/, '$1.')
const typed = sentence(process.env.NOTES ?? '')
const news = typed || merged().map(sentence).join(' ') || 'Updates and fixes.'
const backup = newData ? `Back up before updating: ${old} cannot open the data afterwards. ` : ''
const notes = `${version}: ${backup}${news} `.replace(/[\\']/g, '\\$&')

const edits = [
  ['packages/start9/package.json', /^( {2}"version": ")[^"]+/m, (_, a) => a + version],
  [currentPath, /( version: ')[^:']+:\d+/, (_, a) => `${a}${version}:0`],
  [currentPath, /(en_US:\s*')/, (_, a) => a + notes],
]
const files = new Map()
for (const [file, at, to] of edits) {
  const text = files.get(file) ?? read(file)
  if (!at.test(text)) throw new Error(`Could not find the version or notes in ${file}.`)
  files.set(file, text.replace(at, to))
}
for (const [file, text] of files) writeFileSync(join(root, file), text)
console.log(`Raised ${old} to ${version}.`)
