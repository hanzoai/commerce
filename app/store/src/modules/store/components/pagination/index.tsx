import Link from "@lib/link"

import { CatalogState, catalogHref, pageWindow } from "@lib/util/catalog-url"

/** Plain links, so every page has its own crawlable, shareable URL. */
export function Pagination({
  pathname,
  state,
  totalPages,
  "data-testid": dataTestid,
}: {
  pathname: string
  state: CatalogState
  totalPages: number
  "data-testid"?: string
}) {
  return (
    <nav
      aria-label="Pagination"
      className="flex justify-center w-full mt-12"
      data-testid={dataTestid}
    >
      <ul className="flex gap-3 items-end">
        {pageWindow(state.page, totalPages).map((p, i) =>
          p === "gap" ? (
            <li key={`gap-${i}`} className="txt-xlarge-plus text-ui-fg-muted cursor-default">
              ...
            </li>
          ) : (
            <li key={p}>
              <Link
                href={catalogHref(pathname, state, { page: p })}
                aria-current={p === state.page ? "page" : undefined}
                className={
                  p === state.page
                    ? "txt-xlarge-plus text-ui-fg-base"
                    : "txt-xlarge-plus text-ui-fg-muted hover:text-ui-fg-subtle"
                }
              >
                {p}
              </Link>
            </li>
          )
        )}
      </ul>
    </nav>
  )
}
