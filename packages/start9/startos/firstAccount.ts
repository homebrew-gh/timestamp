export const slugOf = (title: string): string =>
  title
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 48) || 'family'

/** `timestamp bootstrap` args for the first account. The password goes in on stdin. */
export const firstAccountArgs = (a: {
  username: string
  displayName?: string | null
  archiveTitle: string
  npub?: string | null
}): string[] => {
  const title = a.archiveTitle.trim() || 'Family'
  const display = (a.displayName ?? '').trim()
  const npub = (a.npub ?? '').trim()
  return [
    'bootstrap',
    '--username',
    a.username.trim(),
    ...(display ? ['--display-name', display] : []),
    '--archive',
    slugOf(title),
    '--title',
    title,
    '--password-stdin',
    ...(npub ? ['--npub', npub] : []),
  ]
}

/** `timestamp reclaim` args for rotating a locked-out account's password via stdin. */
export const reclaimAccountArgs = (a: {
  username: string
  npub?: string | null
  grantAdmin?: boolean
}): string[] => {
  const npub = (a.npub ?? '').trim()
  return [
    'reclaim',
    a.username.trim(),
    '--password-stdin',
    '--enable',
    ...(npub ? ['--npub', npub] : []),
    ...(a.grantAdmin ? ['--admin'] : []),
  ]
}
