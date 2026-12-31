/**
 * The addresses a browser can open, each once and in the order given. The server won't accept
 * malformed URLs in TIMESTAMP_ALSO_URLS, and StartOS also lists link-local IPv6 ones (`[fe80::1%2]`),
 * which browsers don't accept.
 */
export const usableAddresses = (urls: string[]): string[] =>
  [...new Set(urls.map((u) => u.replace(/\/+$/, '')))].filter(
    (u) => URL.canParse(u) && /^https?:$/.test(new URL(u).protocol),
  )
