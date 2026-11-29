"use client"

import Link from "next/link"
import { usePathname, useRouter } from "next/navigation"
import { FormEvent, useState } from "react"

import {
  CatalogState,
  MAX_QUERY_LENGTH,
  catalogHref,
} from "@lib/util/catalog-url"

import SortProducts, { SortOptions } from "./sort-products"

export type Facet = { handle: string; label: string }

type RefinementListProps = {
  state: CatalogState
  /** Collections offered as a filter; absent where the page is itself one. */
  collections?: Facet[]
  /** Categories offered as a filter; absent where the page is itself one. */
  categories?: Facet[]
  "data-testid"?: string
}

const FacetLinks = ({
  title,
  items,
  active,
  hrefFor,
  testId,
}: {
  title: string
  items: Facet[]
  active?: string
  hrefFor: (handle?: string) => string
  testId: string
}) => (
  <nav aria-label={title} data-testid={testId}>
    <p className="txt-compact-small-plus text-ui-fg-muted mb-3">{title}</p>
    <ul className="flex flex-col gap-y-2">
      <li>
        <Link
          href={hrefFor(undefined)}
          aria-current={!active ? "true" : undefined}
          className={`txt-compact-small hover:text-ui-fg-base ${
            !active ? "text-ui-fg-base" : "text-ui-fg-subtle"
          }`}
        >
          All
        </Link>
      </li>
      {items.map((i) => (
        <li key={i.handle}>
          <Link
            href={hrefFor(i.handle)}
            aria-current={active === i.handle ? "true" : undefined}
            className={`txt-compact-small hover:text-ui-fg-base ${
              active === i.handle ? "text-ui-fg-base" : "text-ui-fg-subtle"
            }`}
          >
            {i.label}
          </Link>
        </li>
      ))}
    </ul>
  </nav>
)

const RefinementList = ({
  state,
  collections,
  categories,
  "data-testid": dataTestId,
}: RefinementListProps) => {
  const router = useRouter()
  const pathname = usePathname()
  const [text, setText] = useState(state.q)

  const go = (patch: Partial<CatalogState>) =>
    router.push(catalogHref(pathname, state, patch))

  const submit = (e: FormEvent) => {
    e.preventDefault()
    go({ q: text.trim() })
  }

  return (
    <div className="flex flex-col gap-y-8 py-4 mb-8 small:px-0 pl-6 small:min-w-[250px] small:ml-[1.675rem]">
      <form role="search" onSubmit={submit} data-testid="catalog-search">
        <label
          htmlFor="catalog-q"
          className="txt-compact-small-plus text-ui-fg-muted block mb-3"
        >
          Search
        </label>
        <div className="flex gap-x-2">
          <input
            id="catalog-q"
            name="q"
            type="search"
            value={text}
            maxLength={MAX_QUERY_LENGTH}
            onChange={(e) => setText(e.target.value)}
            className="border border-ui-border-base rounded-md px-3 py-2 txt-compact-small w-full"
            data-testid="catalog-search-input"
          />
          <button
            type="submit"
            className="border border-ui-border-base rounded-md px-3 py-2 txt-compact-small"
          >
            Go
          </button>
        </div>
      </form>
      <SortProducts
        sortBy={state.sortBy}
        setQueryParams={(_name: string, value: SortOptions) =>
          go({ sortBy: value })
        }
        data-testid={dataTestId}
      />
      {collections && collections.length > 0 && (
        <FacetLinks
          title="Collection"
          items={collections}
          active={state.collection}
          hrefFor={(h) =>
            catalogHref(pathname, state, { collection: h })
          }
          testId="facet-collection"
        />
      )}
      {categories && categories.length > 0 && (
        <FacetLinks
          title="Category"
          items={categories}
          active={state.category}
          hrefFor={(h) => catalogHref(pathname, state, { category: h })}
          testId="facet-category"
        />
      )}
    </div>
  )
}

export default RefinementList
