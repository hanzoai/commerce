// The addresses whose words are the merchant's own, held as page records.
const PATH = /^\/(?:policies\/([a-z0-9-]+)|(contact|customer-service))\/?$/

/** The page record an href shows, or null for any other link. */
export const pageHandle = (href: string): string | null => {
  const m = PATH.exec(href)
  return m ? (m[1] ?? m[2]) : null
}

/** A link to a page record is offered only once that record is published. */
export const isLive = (href: string, published: ReadonlySet<string>): boolean => {
  const handle = pageHandle(href)
  return handle === null || published.has(handle)
}
