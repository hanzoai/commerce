"use client"

import Link from "next/link"
import { usePathname, useRouter } from "next/navigation"
import { FormEvent, useState } from "react"

import {
  CatalogState,
  MAX_QUERY_LENGTH,
  catalogHref,
} from "@lib/util/catalog-url"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { useGarage } from "@modules/garage/use-garage"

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
  allLabel = "All",
  hrefFor,
  testId,
}: {
  title: string
  items: Facet[]
  active?: string
  allLabel?: string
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
          {allLabel}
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

/**
 * Vehicle first: the cars in the visitor's garage, each a link to the parts
 * confirmed to fit it. The garage is read in the browser, so the server render
 * and first paint offer only "All vehicles" and the way to add one.
 */
const VehicleFacet = ({
  state,
  hrefFor,
}: {
  state: CatalogState
  hrefFor: (vehicle?: string) => string
}) => {
  const { garage } = useGarage()
  if (!garage.vehicles.length) {
    return (
      <div data-testid="facet-vehicle">
        <p className="txt-compact-small-plus text-ui-fg-muted mb-3">Vehicle</p>
        <LocalizedClientLink
          href="/garage"
          className="txt-compact-small text-ui-fg-subtle hover:text-ui-fg-base underline"
          data-testid="facet-vehicle-add"
        >
          Add your vehicle to see what fits
        </LocalizedClientLink>
      </div>
    )
  }
  return (
    <FacetLinks
      title="Vehicle"
      items={garage.vehicles.map((v) => ({ handle: v.id, label: v.label }))}
      active={state.vehicle}
      allLabel="All vehicles"
      hrefFor={hrefFor}
      testId="facet-vehicle"
    />
  )
}

const SearchBox = ({
  q,
  onSubmit,
}: {
  q: string
  onSubmit: (q: string) => void
}) => {
  const [text, setText] = useState(q)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    onSubmit(text.trim())
  }
  return (
    <form role="search" onSubmit={submit} data-testid="catalog-search">
      <label
        htmlFor="catalog-q"
        className="txt-compact-small-plus text-ui-fg-muted block mb-3"
      >
        Search
      </label>
      <div className="flex gap-x-2 max-w-[220px]">
        <input
          id="catalog-q"
          name="q"
          type="search"
          value={text}
          maxLength={MAX_QUERY_LENGTH}
          onChange={(e) => setText(e.target.value)}
          className="border border-ui-border-base rounded-md px-3 py-2 txt-compact-small w-full min-w-0"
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
  )
}

const RefinementList = ({
  state,
  collections,
  categories,
  "data-testid": dataTestId,
}: RefinementListProps) => {
  const router = useRouter()
  const pathname = usePathname()

  const go = (patch: Partial<CatalogState>) =>
    router.push(catalogHref(pathname, state, patch))

  return (
    <div className="flex flex-col gap-y-8 py-4 mb-8 small:px-0 pl-6 small:min-w-[250px] small:ml-[1.675rem]">
      <SearchBox key={state.q} q={state.q} onSubmit={(q) => go({ q })} />
      <VehicleFacet
        state={state}
        hrefFor={(v) => catalogHref(pathname, state, { vehicle: v })}
      />
      {collections && collections.length > 0 && (
        <FacetLinks
          title="Collection"
          items={collections}
          active={state.collection}
          hrefFor={(h) => catalogHref(pathname, state, { collection: h })}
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
