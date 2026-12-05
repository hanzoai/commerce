import Link from "@lib/link"

import { CatalogState, catalogHref } from "@lib/util/catalog-url"
import type { PickerVehicle } from "@modules/garage/picker"
import { vehicleLabel } from "@modules/garage/picker"

/**
 * The vehicle a listing is scoped to, said plainly, with the ways to widen it.
 * Every link is a plain URL so a vehicle view is shareable and crawlable.
 */
export function VehicleScopeBar({
  name,
  basePath,
  state,
}: {
  name: string
  basePath: string
  state: CatalogState
}) {
  return (
    <div
      className="mb-6 border border-ui-border-strong px-4 py-3"
      data-testid="vehicle-scope"
    >
      <h2 className="txt-compact-medium-plus">Parts for {name}</h2>
      <p className="txt-compact-small text-ui-fg-subtle mt-1">
        {state.unconfirmed
          ? "Parts that fit it, and parts whose fit is not confirmed yet."
          : "Only parts confirmed to fit it."}
      </p>
      <p className="mt-2 flex flex-wrap gap-x-4 gap-y-1 txt-compact-small">
        <Link
          href={catalogHref(basePath, state, {
            unconfirmed: !state.unconfirmed,
          })}
          className="underline"
          data-testid="vehicle-scope-unconfirmed"
        >
          {state.unconfirmed
            ? "Hide parts whose fit is not confirmed"
            : "Also show parts whose fit is not confirmed"}
        </Link>
        <Link
          href={catalogHref(basePath, state, { vehicle: undefined })}
          className="underline"
          data-testid="vehicle-scope-clear"
        >
          Show every product
        </Link>
      </p>
    </div>
  )
}

/**
 * Chassis search: the search named cars the shop carries. They are offered,
 * never applied, so the product-name results below stay what was asked for.
 */
export function VehicleSuggestions({
  matched,
  rest,
  vehicles,
  basePath,
  state,
}: {
  matched: string
  rest: string
  vehicles: PickerVehicle[]
  basePath: string
  state: CatalogState
}) {
  return (
    <nav
      aria-label={`Vehicles matching ${matched}`}
      className="mb-8 border border-ui-border-base px-4 py-4"
      data-testid="vehicle-suggestions"
    >
      <p className="txt-compact-small-plus mb-1">Shopping for a {matched}?</p>
      <p className="txt-compact-small text-ui-fg-subtle mb-3">
        {vehicles.length === 1
          ? "See only the parts confirmed to fit it"
          : "Pick yours to see only the parts confirmed to fit it"}
        {rest ? <> that match &ldquo;{rest}&rdquo;</> : null}.
      </p>
      <ul className="flex flex-wrap gap-2">
        {vehicles.map((v) => (
          <li key={v.id}>
            <Link
              href={catalogHref(basePath, state, { vehicle: v.id, q: rest })}
              className="inline-block border border-ui-border-base px-3 py-2 txt-compact-small hover:border-ui-border-strong focus-visible:border-ui-border-strong"
              data-testid="vehicle-suggestion"
            >
              {vehicleLabel(v)}
            </Link>
          </li>
        ))}
      </ul>
    </nav>
  )
}
