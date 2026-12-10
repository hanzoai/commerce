import React from "react"
import { HttpTypes } from "@hanzo/commerce-types"

import { readBrowserCookie } from "@lib/data/cookies"
import {
  eligibleFits,
  listEligible,
  listProductFitment,
  listVehicles,
} from "@lib/data/fitment"
import { listProducts } from "@lib/data/products"
import { useStoreData } from "@lib/hooks/use-store-data"
import { availabilityOf } from "@lib/util/availability"
import { vehiclePartsHref } from "@lib/util/catalog-url"
import { getProductPrice } from "@lib/util/get-product-price"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import {
  GARAGE_COOKIE,
  activeEntry,
  parseGarage,
  type GarageEntry,
} from "@modules/garage/garage"
import { compareIds, compareKeep } from "@modules/garage/scope"
import { fitCard, fitsNoOption, type FitCard } from "@modules/garage/verdict"
import {
  conditionsOf,
  optionLine,
  verdictPhrase,
  vehicleFits,
  yourFit,
  type FitRow,
  type VehicleExclusion,
  type VehicleFit,
  type YourFit,
} from "@modules/products/lib/fitment"

/** How many other parts the comparison sets beside this one. */
const COMPARE = 3

/**
 * Read everything both sections need: the garage's active car, the product's
 * recorded fitment, and the vehicle list (for names).
 */
async function load(productId: string) {
  const garage = parseGarage(readBrowserCookie(GARAGE_COOKIE))
  const [fitment, vehicles] = await Promise.all([
    listProductFitment(productId),
    listVehicles(),
  ])
  return { active: activeEntry(garage), fitment, vehicles }
}

/** The option the page has chosen, or the only one there is. */
const chosenVariant = (product: HttpTypes.StoreProduct, variantId?: string) => {
  const variants = product.variants ?? []
  if (variantId && variants.some((v) => v.id === variantId)) return variantId
  return variants.length === 1 ? (variants[0].id ?? undefined) : undefined
}

/**
 * Fitment on a product page, all from the fitment API: whether the part fits
 * the car in the visitor's garage (for the option chosen), how that is known,
 * and every car it fits and every car it is excluded from. Nothing is
 * inferred: a car with no record is "not confirmed", never a fit.
 */
export default function ProductFitment({
  product,
  variantId,
}: {
  product: HttpTypes.StoreProduct
  /** The option chosen on the page (`?v_id=`), if any. */
  variantId?: string
}) {
  const productId = product.id!
  const { data } = useStoreData(() => load(productId), [productId])
  if (!data) return null

  const { active, fitment, vehicles } = data
  const variants = product.variants ?? []

  if (!fitment.ok || !vehicles.ok) {
    // Without a car in the garage there is nothing to check against yet.
    if (!active) return null
    return (
      <Section>
        <p role="status" data-testid="fitment-unavailable">
          {!fitment.ok ? fitment.message : !vehicles.ok && vehicles.message}
        </p>
      </Section>
    )
  }

  const rows: FitRow[] = fitment.fitment
  const { fits, excluded } = vehicleFits(rows, vehicles.vehicles, variants)

  return (
    <Section>
      {active ? (
        <YourVehicle
          active={active}
          known={vehicles.vehicles.some((v) => v.id === active.id)}
          fit={yourFit(
            rows,
            active.id,
            variants,
            chosenVariant(product, variantId)
          )}
        />
      ) : (
        <p className="txt-compact-small" data-testid="fitment-add-vehicle">
          Check this part against your car.{" "}
          <LocalizedClientLink href="/garage" className="underline">
            Add your vehicle
          </LocalizedClientLink>
        </p>
      )}
      <VehicleList title="Fits" testId="fitment-fits" items={fits} />
      <VehicleList
        title="Does not fit"
        testId="fitment-excluded"
        items={excluded}
      />
      {!fits.length && !excluded.length && (
        <p
          className="txt-compact-small text-ui-fg-subtle"
          data-testid="fitment-none"
        >
          No car is confirmed to fit this part, or excluded from it, yet.
        </p>
      )}
    </Section>
  )
}

const Section = ({ children }: { children: React.ReactNode }) => (
  <section
    aria-labelledby="fitment-heading"
    className="flex flex-col gap-y-4 border-t border-ui-border-base pt-6"
    data-testid="product-fitment"
  >
    <h2 id="fitment-heading" className="txt-compact-medium-plus">
      Fitment
    </h2>
    {children}
  </section>
)

function YourVehicle({
  active,
  known,
  fit,
}: {
  active: GarageEntry
  /** Whether the vehicle is still in the catalogue. */
  known: boolean
  fit: YourFit
}) {
  const name = active.label
  if (!known) {
    return (
      <p
        className="txt-compact-small"
        data-testid="fitment-yours"
        data-verdict="missing"
      >
        Your {name} is no longer in the catalogue, so this part cannot be
        checked against it.{" "}
        <LocalizedClientLink href="/garage" className="underline">
          Change vehicle
        </LocalizedClientLink>
      </p>
    )
  }
  if (fit.kind === "options") {
    return (
      <div
        className="flex flex-col gap-y-1 border border-ui-border-strong px-4 py-3 txt-compact-small"
        data-testid="fitment-yours"
        data-verdict="by-option"
      >
        <p className="txt-compact-small-plus">
          Whether this fits your {name} depends on the option.
        </p>
        {fit.options ? (
          <ul>
            {fit.options.map((o, i) => (
              <li key={i} data-testid="fitment-yours-option">
                {optionLine(o)}
              </li>
            ))}
          </ul>
        ) : (
          <p>Choose an option to see whether it fits.</p>
        )}
      </div>
    )
  }
  const { row, evidence } = fit
  const verdict =
    row?.verdict === "verified" ||
    row?.verdict === "conditional" ||
    row?.verdict === "incompatible"
      ? row.verdict
      : "unknown"
  const conditions = conditionsOf(row)
  return (
    <div
      className="flex flex-col gap-y-1 border border-ui-border-strong px-4 py-3 txt-compact-small"
      data-testid="fitment-yours"
      data-verdict={verdict}
    >
      <p className="txt-compact-small-plus">
        {verdict === "verified"
          ? `Fits your ${name}`
          : verdict === "conditional"
            ? `Fits your ${name}, with conditions`
            : verdict === "incompatible"
              ? `Does not fit your ${name}`
              : `Not yet confirmed for your ${name}`}
      </p>
      {conditions && <p data-testid="fitment-conditions">{conditions}</p>}
      {evidence.length > 0 && (
        <p className="text-ui-fg-subtle" data-testid="fitment-evidence">
          How we know: {evidence.join(", ")}
        </p>
      )}
      {(verdict === "incompatible" || verdict === "unknown") && (
        <LocalizedClientLink
          href={vehiclePartsHref(active.id)}
          className="underline"
          data-testid="fitment-parts-link"
        >
          Parts confirmed to fit your {name}
        </LocalizedClientLink>
      )}
    </div>
  )
}

/** How many cars a list shows before the rest fold away. */
const SHOWN = 6

function VehicleList({
  title,
  testId,
  items,
}: {
  title: string
  testId: string
  items: (VehicleFit | VehicleExclusion)[]
}) {
  if (!items.length) return null
  const item = (i: VehicleFit | VehicleExclusion, n: number) => {
    const view = "view" in i ? i.view : undefined
    return (
      <li key={`${i.vehicleId}:${n}`} data-testid={`${testId}-item`}>
        <span>{i.label}</span>
        {view && view.tone !== "fit" && (
          <span className="text-ui-fg-subtle"> · {view.label}</span>
        )}
        {i.options && <span className="text-ui-fg-subtle"> · {i.options}</span>}
        {view?.conditions && (
          <span className="block text-ui-fg-subtle">{view.conditions}</span>
        )}
      </li>
    )
  }
  const list = "flex flex-col gap-y-2 txt-compact-small"
  return (
    <div data-testid={testId}>
      <h3 className="txt-compact-small-plus mb-2">{title}</h3>
      <ul className={list}>{items.slice(0, SHOWN).map(item)}</ul>
      {items.length > SHOWN && (
        <details className="mt-2">
          <summary className="txt-compact-small cursor-pointer underline">
            {items.length - SHOWN} more
          </summary>
          <ul className={`${list} mt-2`}>
            {items.slice(SHOWN).map((i, n) => item(i, n + SHOWN))}
          </ul>
        </details>
      )}
    </div>
  )
}

/**
 * Other parts that fit the same car, beside this one: price, fit, material and
 * stock, each from the part's own data. Same collection when the part has one.
 */
export function FitmentCompare({
  product,
  variantId,
  countryCode,
}: {
  product: HttpTypes.StoreProduct
  variantId?: string
  countryCode: string
}) {
  const productId = product.id!
  const collection = product.collection_id ?? undefined

  const { data } = useStoreData(async () => {
    const { active, fitment } = await load(productId)
    // This part's own column needs its records: without them, no comparison.
    if (!active || !fitment.ok) return null
    const own = yourFit(
      fitment.fitment,
      active.id,
      product.variants ?? [],
      chosenVariant(product, variantId)
    )
    const eligible = await listEligible(active.id)
    if (!eligible.ok) return null
    const fits = await eligibleFits(eligible.eligible.items, false, countryCode)
    const ids = compareIds(fits.keys(), productId)
    if (!ids.length) return null
    const others = await listProducts({
      countryCode,
      queryParams: {
        id: ids,
        limit: COMPARE,
        ...(collection ? { collection_id: [collection] } : {}),
      },
    })
      .then(({ response }) =>
        compareKeep(
          response.products,
          ids,
          collection,
          COMPARE,
          // A part whose rows cover none of the options on sale is not a fit.
          (p) => !fitsNoOption(fits.get(p.id)!, p.variants ?? [])
        )
      )
      .catch(() => [])
    if (!others.length) return null
    return { active, own, fits, others }
  }, [productId, variantId, countryCode, collection])

  if (!data) return null
  const { active, own, fits, others } = data

  // A card's lines: its verdict, the conditions, then any option it differs on.
  const lines = (card: FitCard) => [
    card.label,
    ...(card.conditions ? [card.conditions] : []),
    ...card.options,
  ]
  // This part from its own records, which say more than the eligible list.
  const ownFit =
    own.kind === "options"
      ? [
          "Depends on the option",
          ...(own.options?.map(optionLine) ?? [
            "Choose an option to see whether it fits",
          ]),
        ]
      : [
          verdictPhrase(own.row),
          ...(conditionsOf(own.row) ? [conditionsOf(own.row)!] : []),
        ]
  const columns = [
    { product, fit: ownFit },
    ...others.map((p) => ({
      product: p,
      fit: lines(fitCard(fits.get(p.id!)!, p.variants ?? [])),
    })),
  ]
  const price = (p: HttpTypes.StoreProduct) =>
    getProductPrice({ product: p }).cheapestPrice?.calculated_price ?? "—"
  const stock = (p: HttpTypes.StoreProduct) =>
    ({ in_stock: "In stock", out_of_stock: "Out of stock", unknown: "—" })[
      availabilityOf(p)
    ]
  const rows: {
    label: string
    cell: (c: (typeof columns)[number]) => React.ReactNode
  }[] = [
    { label: "Price", cell: (c) => price(c.product) },
    {
      label: "Fit",
      cell: (c) =>
        c.fit.map((line, i) => (
          <p key={i} className={i ? "text-ui-fg-subtle" : undefined}>
            {line}
          </p>
        )),
    },
    { label: "Material", cell: (c) => c.product.material?.trim() || "—" },
    { label: "Stock", cell: (c) => stock(c.product) },
  ]

  return (
    <section
      aria-labelledby="compare-heading"
      className="border-t border-ui-border-base pt-6"
      data-testid="fitment-compare"
    >
      <h2 id="compare-heading" className="txt-compact-medium-plus mb-4">
        Compare with parts that fit your {active.label}
      </h2>
      {/* Scrolls sideways on a narrow screen; the row names stay in view. */}
      <div
        className="overflow-x-auto"
        role="region"
        aria-label="Comparison table, scrolls sideways"
        tabIndex={0}
        data-testid="fitment-compare-scroll"
      >
        <table className="w-full txt-compact-small text-left">
          <caption className="sr-only">
            This part beside other parts that fit your {active.label}
          </caption>
          <thead>
            <tr>
              <td className="sticky left-0 bg-[var(--background)]" />
              {columns.map((c, i) => (
                <th
                  key={c.product.id}
                  scope="col"
                  className="min-w-[10rem] p-2 align-bottom font-semibold"
                >
                  {i === 0 ? (
                    <span>
                      {c.product.title}{" "}
                      <span className="font-normal text-ui-fg-subtle">
                        (this part)
                      </span>
                    </span>
                  ) : (
                    <LocalizedClientLink
                      href={`/products/${c.product.handle}`}
                      className="underline"
                    >
                      {c.product.title}
                    </LocalizedClientLink>
                  )}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.label} className="border-t border-ui-border-base">
                <th
                  scope="row"
                  className="sticky left-0 bg-[var(--background)] p-2 align-top font-normal text-ui-fg-subtle"
                >
                  {r.label}
                </th>
                {columns.map((c) => (
                  <td
                    key={c.product.id}
                    className="p-2 align-top"
                    data-testid={
                      r.label === "Fit" ? "fitment-compare-fit" : undefined
                    }
                  >
                    {r.cell(c)}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}
