import { eligibleFits, listEligible, listVehicles } from "@lib/data/fitment"
import { listProducts } from "@lib/data/products"
import { getRegion } from "@lib/data/regions"
import { availabilityOf } from "@lib/util/availability"
import {
  CatalogState,
  catalogHref,
  catalogListParams,
  isRefined,
  totalPages as pageCount,
} from "@lib/util/catalog-url"
import { matchVehicles, type VehicleMatch } from "@modules/garage/chassis"
import { vehicleLabel } from "@modules/garage/picker"
import { idsFitQuery, unmatched, withinScope } from "@modules/garage/scope"
import { fitCard, type ProductFit } from "@modules/garage/verdict"
import ProductPreview from "@modules/products/components/product-preview"
import Link from "next/link"
import { Pagination } from "@modules/store/components/pagination"
import {
  VehicleScopeBar,
  VehicleSuggestions,
} from "@modules/store/components/vehicle-scope"

export const PRODUCT_LIMIT = 12

const STOCK_LABEL = {
  in_stock: "In stock",
  out_of_stock: "Out of stock",
} as const

/** Cars the search names, or none: a fitment API that is down only costs the hint. */
async function chassisMatch(q: string): Promise<VehicleMatch | null> {
  const res = await listVehicles()
  if (!res.ok) return null
  const m = matchVehicles(q, res.vehicles)
  return m.vehicles.length ? m : null
}

const Notice = ({
  title,
  body,
  href,
  link,
  testId,
}: {
  title: string
  body: string
  href: string
  link: string
  testId: string
}) => (
  <div className="py-12" role="status" data-testid={testId}>
    <h2 className="text-large-semi mb-2">{title}</h2>
    <p className="text-ui-fg-subtle mb-4">{body}</p>
    <Link href={href} className="underline">
      {link}
    </Link>
  </div>
)

export default async function PaginatedProducts({
  state,
  basePath,
  collectionId,
  categoryId,
  unresolved,
  countryCode,
}: {
  state: CatalogState
  /** Path of the listing, country code included; page links are built on it. */
  basePath: string
  collectionId?: string
  categoryId?: string
  /** A collection or category in the URL that the catalogue does not have. */
  unresolved?: boolean
  countryCode: string
}) {
  const region = await getRegion(countryCode)

  if (!region) {
    return null
  }

  const withoutVehicle = catalogHref(basePath, state, { vehicle: undefined })

  // Eligibility runs first: with a vehicle the list is the parts the fitment
  // API says may be offered for it, and only then searched, filtered and paged.
  let scope: { name: string; fits: Map<string, ProductFit> } | null = null
  if (state.vehicle) {
    const res = await listEligible(state.vehicle, state.unconfirmed)
    if (!res.ok) {
      return (
        <Notice
          title={
            res.kind === "missing"
              ? "This vehicle is not in the catalogue"
              : "Fitment is not available right now"
          }
          body={res.message}
          href={withoutVehicle}
          link="Show every product"
          testId="vehicle-unavailable"
        />
      )
    }
    scope = {
      name: vehicleLabel(res.eligible.vehicle),
      fits: await eligibleFits(
        res.eligible.items,
        !!state.unconfirmed,
        countryCode
      ),
    }
  }
  const bar = scope && (
    <VehicleScopeBar name={scope.name} basePath={basePath} state={state} />
  )
  const scoped = (notice: React.ReactNode) => (
    <>
      {bar}
      {notice}
    </>
  )
  if (scope && scope.fits.size === 0) {
    return scoped(
      <Notice
        title="No parts are confirmed to fit this vehicle yet"
        body="Fitment is added as each part is checked against the car."
        href={withoutVehicle}
        link="Show every product"
        testId="vehicle-no-parts"
      />
    )
  }
  if (scope && !idsFitQuery(scope.fits.keys())) {
    return scoped(
      <Notice
        title="This vehicle has more fitted parts than this list can show"
        body={`${scope.fits.size} parts fit it, more than this catalogue can narrow to in one request.`}
        href={withoutVehicle}
        link="Show every product"
        testId="vehicle-too-many"
      />
    )
  }
  const ids = scope ? new Set(scope.fits.keys()) : null

  const suggest = !state.vehicle && state.q ? await chassisMatch(state.q) : null
  const hint = suggest && (
    <VehicleSuggestions
      matched={suggest.matched}
      rest={suggest.rest}
      vehicles={suggest.vehicles}
      basePath={basePath}
      state={state}
    />
  )

  const queryParams: Record<string, unknown> = {
    ...catalogListParams(state, {
      collectionId,
      categoryId,
      limit: PRODUCT_LIMIT,
    }),
    ...(ids ? { id: [...ids] } : {}),
  }

  const listed = unresolved
    ? { products: [], count: 0 }
    : await listProducts({ pageParam: state.page, queryParams, countryCode })
        .then(({ response }) => response)
        .catch((e) => {
          // A vehicle view must say why it is empty; the plain list keeps its
          // existing behaviour (the error page) so nothing else changes.
          if (ids) return null
          throw e
        })
  if (!listed) {
    return scoped(
      <Notice
        title="These parts could not be loaded"
        body="The catalogue did not answer for this vehicle's parts. Try again shortly."
        href={withoutVehicle}
        link="Show every product"
        testId="vehicle-unavailable"
      />
    )
  }
  const { products, count } = listed

  // A catalogue that ignores the id filter would list parts with no fit: say
  // so rather than show one product as fitting that the API never named.
  if (ids && !withinScope(products, count, ids)) {
    return scoped(
      <Notice
        title="This catalogue cannot narrow to a vehicle yet"
        body="Its product list does not filter by product, so a part that does not fit could be shown as one that does."
        href={withoutVehicle}
        link="Show every product"
        testId="vehicle-unfilterable"
      />
    )
  }
  // Any search or facet in force (even one that did not resolve) narrows the
  // list on purpose, so only the bare vehicle list can show what is missing.
  const narrowed = !!(
    state.q ||
    state.collection ||
    state.category ||
    collectionId ||
    categoryId ||
    unresolved
  )
  const missing = ids ? unmatched(count, ids, narrowed) : 0
  const missingNote = missing > 0 && (
    <p
      className="mt-6 txt-small text-ui-fg-subtle"
      data-testid="vehicle-unmatched"
    >
      {missing} {missing === 1 ? "part" : "parts"} with a fitment record
      {missing === 1 ? " is" : " are"} not in this catalogue, so{" "}
      {missing === 1 ? "it is" : "they are"} not listed.
    </p>
  )

  const totalPages = pageCount(count, PRODUCT_LIMIT)

  if (products.length === 0) {
    const pastEnd = count > 0
    const refined = isRefined(state)
    return (
      <>
        {bar}
        {hint}
        <div className="py-12" data-testid="no-results">
          <h2 className="text-large-semi mb-2">
            {pastEnd
              ? "There is no page here"
              : state.q
                ? `No ${hint ? "product names" : "products"} match "${state.q}"`
                : ids && !narrowed
                  ? "None of these parts are in the catalogue"
                  : refined
                    ? "No products match these filters"
                    : "No products yet"}
          </h2>
          <p className="text-ui-fg-subtle mb-4">
            {pastEnd
              ? `This list has ${totalPages} ${totalPages === 1 ? "page" : "pages"}.`
              : hint
                ? "Pick your vehicle above to see the parts that fit it."
                : ids && !narrowed
                  ? "Each part with a fit is missing from the catalogue (deleted, unpublished, or not served here)."
                  : refined
                    ? "Check the spelling, try fewer words, or clear the search."
                    : "This catalogue has nothing to show."}
          </p>
          {(refined || pastEnd) && (
            <Link
              href={basePath}
              className="underline"
              data-testid="clear-filters"
            >
              Show all products
            </Link>
          )}
        </div>
      </>
    )
  }

  return (
    <>
      {bar}
      {hint}
      <p
        className="txt-compact-small text-ui-fg-muted mb-4"
        data-testid="result-count"
      >
        {count} {count === 1 ? "product" : "products"}
        {state.q ? ` for "${state.q}"` : ""}
      </p>
      <ul
        className="grid grid-cols-2 w-full small:grid-cols-3 medium:grid-cols-4 gap-x-6 gap-y-8"
        data-testid="products-list"
      >
        {products.map((p) => {
          const stock = availabilityOf(p)
          const fit = scope?.fits.get(p.id!)
          const card = fit && fitCard(fit, p.variants ?? [])
          return (
            <li key={p.id}>
              <ProductPreview product={p} region={region} />
              {card && (
                <div
                  className="mt-1 txt-compact-small"
                  data-testid="fit-state"
                  data-tone={card.tone}
                >
                  <p className="txt-compact-small-plus" data-testid="fit-label">
                    {card.label}
                  </p>
                  {card.conditions && (
                    <p data-testid="fit-conditions">{card.conditions}</p>
                  )}
                  {card.options.map((o) => (
                    <p
                      key={o}
                      className="text-ui-fg-subtle"
                      data-testid="fit-options"
                    >
                      {o}
                    </p>
                  ))}
                </div>
              )}
              {stock !== "unknown" && (
                <p
                  className="txt-compact-small text-ui-fg-muted mt-1"
                  data-testid="stock-state"
                >
                  {STOCK_LABEL[stock]}
                </p>
              )}
            </li>
          )
        })}
      </ul>
      {missingNote}
      {totalPages > 1 && (
        <Pagination
          data-testid="product-pagination"
          pathname={basePath}
          state={state}
          totalPages={totalPages}
        />
      )}
    </>
  )
}
