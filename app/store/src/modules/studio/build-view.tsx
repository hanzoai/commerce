import { HttpTypes } from "@hanzo/commerce-types"

import { convertToLocale } from "@lib/util/money"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { verdictView } from "@modules/garage/verdict"
import Thumbnail from "@modules/products/components/thumbnail"
import BuildActions from "./build-actions"
import {
  AREAS,
  MAX_BUDGET,
  buildQuery,
  photoOf,
  toggle,
  type Area,
  type Build,
  type Chosen,
  type PartOption,
  type Totals,
} from "./build"

type Product = HttpTypes.StoreProduct
type Variant = NonNullable<Product["variants"]>[number]

const AREA_NAME: Record<Area, string> = { front: "Front", side: "Side", rear: "Rear" }

const money = (amount: number, currency: string) =>
  convertToLocale({ amount, currency_code: currency })

const priceOf = (v: Variant) => {
  const p = v.calculated_price
  return typeof p?.calculated_amount === "number" && p.currency_code
    ? money(p.calculated_amount, p.currency_code)
    : null
}

const partTitle = ({ option, variant }: Chosen<Product>) =>
  option.variants.length > 1 && variant.title
    ? `${option.product.title} · ${variant.title}`
    : (option.product.title ?? "Part")

/** The shop's own image of the part, said to be the shop's; or that there is none. */
function PartPhoto({ product }: { product: Product }) {
  const photo = photoOf(product)
  return (
    <figure className="w-24 shrink-0">
      <Thumbnail
        thumbnail={photo}
        size="square"
        alt={product.title ?? "Part"}
        className="!p-0 !rounded-none"
      />
      <figcaption className="mt-1 txt-xsmall text-ui-fg-subtle" data-testid="part-photo-label">
        {photo ? "Shop image" : "No image yet"}
      </figcaption>
    </figure>
  )
}

/** The build seen from the front, the side and the rear, plus what has no area set. */
function Views({ chosen }: { chosen: Chosen<Product>[] }) {
  const elsewhere = chosen.filter((c) => !c.option.area)
  const views = [
    ...AREAS.map((a) => ({ key: a, name: AREA_NAME[a], parts: chosen.filter((c) => c.option.area === a) })),
    ...(elsewhere.length ? [{ key: "elsewhere", name: "Elsewhere on the car", parts: elsewhere }] : []),
  ]
  return (
    <div className="grid gap-4 small:grid-cols-3" data-testid="build-views">
      {views.map((view) => (
        <section
          key={view.key}
          aria-label={`${view.name} view`}
          className="border border-ui-border-base p-4"
          data-testid={`build-view-${view.key}`}
        >
          <h3 className="txt-compact-medium-plus mb-3">{view.name}</h3>
          {view.parts.length ? (
            <ul className="grid gap-3">
              {view.parts.map((c) => (
                <li key={c.variant.id} className="flex gap-3">
                  <PartPhoto product={c.option.product} />
                  <p className="txt-small">{partTitle(c)}</p>
                </li>
              ))}
            </ul>
          ) : (
            <p className="txt-small text-ui-fg-subtle">Nothing chosen here yet.</p>
          )}
        </section>
      ))}
    </div>
  )
}

function Budget({
  countryCode,
  build,
  totals,
}: {
  countryCode: string
  build: Build
  totals: Totals
}) {
  return (
    <div className="grid gap-3" data-testid="build-budget">
      <dl className="grid grid-cols-[1fr_auto] gap-x-4 gap-y-1 txt-medium">
        <dt>Parts total</dt>
        <dd className="text-right font-semibold" data-testid="build-total">
          {totals.mixed
            ? "Prices are in more than one currency"
            : totals.currency
              ? money(totals.total, totals.currency)
              : "—"}
        </dd>
        {build.budget !== null && (
          <>
            <dt>Budget</dt>
            <dd className="text-right" data-testid="build-budget-value">
              {totals.currency ? money(build.budget, totals.currency) : build.budget}
            </dd>
            {totals.remaining !== null && totals.currency && (
              <>
                <dt>{totals.remaining < 0 ? "Over budget by" : "Left in budget"}</dt>
                <dd
                  className={`text-right ${totals.remaining < 0 ? "font-semibold" : ""}`}
                  data-testid="build-remaining"
                  data-over={totals.remaining < 0 || undefined}
                >
                  {money(Math.abs(totals.remaining), totals.currency)}
                </dd>
              </>
            )}
          </>
        )}
      </dl>
      {totals.unpriced > 0 && (
        <p className="txt-small" data-testid="build-unpriced">
          {totals.unpriced} {totals.unpriced === 1 ? "part has" : "parts have"} no price here yet
          and {totals.unpriced === 1 ? "is" : "are"} not in the total.
        </p>
      )}
      <p className="txt-small text-ui-fg-subtle">Shipping and any tax are worked out at checkout.</p>
      <form
        method="get"
        action={`/${countryCode}/garage/build`}
        className="flex flex-wrap items-end gap-2"
      >
        {build.vehicle && <input type="hidden" name="v" value={build.vehicle} />}
        {build.parts.length > 0 && <input type="hidden" name="p" value={build.parts.join(",")} />}
        <label className="grid gap-1 txt-small">
          Budget{totals.currency ? ` (${totals.currency.toUpperCase()})` : ""}
          <input
            type="number"
            name="b"
            min={1}
            max={MAX_BUDGET}
            step={1}
            inputMode="numeric"
            defaultValue={build.budget ?? ""}
            className="w-36 border border-ui-border-base px-2 py-1"
            data-testid="build-budget-input"
          />
        </label>
        <button
          type="submit"
          className="border border-ui-border-strong px-3 py-1 txt-small-plus hover:bg-ui-bg-base-hover"
          data-testid="build-budget-set"
        >
          Set budget
        </button>
      </form>
    </div>
  )
}

function Options({ build, options }: { build: Build; options: PartOption<Product>[] }) {
  return (
    <ul className="grid gap-3" data-testid="build-options">
      {options.map((option) => {
        const view = verdictView(option.row)!
        return (
          <li
            key={option.row.id}
            className="flex gap-4 border border-ui-border-base p-4"
            data-testid="build-option"
            data-verdict={option.row.verdict}
          >
            <PartPhoto product={option.product} />
            <div className="grid flex-1 gap-2">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <LocalizedClientLink
                  href={`/products/${option.product.handle}`}
                  className="font-semibold hover:underline"
                >
                  {option.product.title}
                </LocalizedClientLink>
                <span className="txt-small-plus">{view.label}</span>
              </div>
              {view.conditions && <p className="txt-small">Conditions: {view.conditions}</p>}
              <ul className="flex flex-wrap gap-2">
                {option.variants.map((v) => {
                  const inBuild = build.parts.includes(v.id)
                  const price = priceOf(v)
                  const label = [option.variants.length > 1 ? v.title : null, price ?? "No price yet"]
                    .filter(Boolean)
                    .join(" · ")
                  return (
                    <li key={v.id}>
                      <LocalizedClientLink
                        href={`/garage/build${buildQuery(toggle(build, v.id))}`}
                        scroll={false}
                        className={`inline-block border px-3 py-1 txt-small ${
                          inBuild
                            ? "border-ui-border-strong bg-ui-bg-base-pressed font-semibold"
                            : "border-ui-border-base hover:bg-ui-bg-base-hover"
                        }`}
                        data-testid="build-toggle"
                        data-variant={v.id}
                        data-in-build={inBuild || undefined}
                      >
                        {inBuild ? "Remove" : "Add"}
                        <span className="sr-only"> {option.product.title}</span>: {label}
                      </LocalizedClientLink>
                    </li>
                  )
                })}
              </ul>
            </div>
          </li>
        )
      })}
    </ul>
  )
}

/**
 * The build page's body once the vehicle and its fits are known: the build's
 * views, its budget, what to do with it, and every part that may go into it.
 */
export default function BuildView({
  countryCode,
  vehicleName,
  build,
  options,
  chosen,
  totals,
  dropped,
  unresolved,
}: {
  countryCode: string
  vehicleName: string
  /** The build as it stands: only parts that are still options. */
  build: Build
  options: PartOption<Product>[]
  chosen: Chosen<Product>[]
  totals: Totals
  /** Parts in the link that are no longer offered for this vehicle. */
  dropped: number
  /** Fit records whose product the catalogue could not name. */
  unresolved: number
}) {
  const conditional = chosen.filter((c) => verdictView(c.option.row)?.conditions)
  const query = buildQuery(build)
  return (
    <>
      {dropped > 0 && (
        <p role="status" className="mb-6 border border-ui-border-strong p-3 txt-small" data-testid="build-dropped">
          {dropped} {dropped === 1 ? "part" : "parts"} in this build {dropped === 1 ? "is" : "are"} no
          longer offered for the {vehicleName} and {dropped === 1 ? "was" : "were"} left out.
        </p>
      )}
      <div className="grid gap-10 medium:grid-cols-[2fr_1fr]">
        <section aria-labelledby="build-title">
          <h2 id="build-title" className="txt-xlarge-plus mb-1">
            Your build
          </h2>
          <p className="txt-small text-ui-fg-subtle mb-4">
            Images are the shop&apos;s own pictures of each part. None of them is of your car, and
            the studio adds no generated previews.
          </p>
          <Views chosen={chosen} />
        </section>
        <aside aria-label="Budget and actions" className="grid content-start gap-6">
          <Budget countryCode={countryCode} build={build} totals={totals} />
          {conditional.length > 0 && (
            <div data-testid="build-conditions">
              <h3 className="txt-compact-medium-plus mb-2">Fits with conditions</h3>
              <ul className="grid gap-2 txt-small">
                {conditional.map((c) => (
                  <li key={c.variant.id}>
                    <span className="font-semibold">{partTitle(c)}:</span>{" "}
                    {verdictView(c.option.row)?.conditions}
                  </li>
                ))}
              </ul>
            </div>
          )}
          <BuildActions
            key={query}
            countryCode={countryCode}
            query={query}
            title={`${vehicleName}: ${chosen.slice(0, 2).map(partTitle).join(", ")}${
              chosen.length > 2 ? ` and ${chosen.length - 2} more` : ""
            }`}
            items={chosen.map((c) => ({ variantId: c.variant.id, title: partTitle(c) }))}
          />
        </aside>
      </div>
      <section aria-labelledby="options-title" className="mt-12">
        <h2 id="options-title" className="txt-xlarge-plus mb-1">
          Parts that fit the {vehicleName}
        </h2>
        <p className="txt-small text-ui-fg-subtle mb-4">
          Only parts confirmed to fit, or that fit with stated conditions, can go into a build.
        </p>
        {options.length ? (
          <Options build={build} options={options} />
        ) : (
          <p data-testid="build-options-empty">No parts are confirmed to fit this vehicle yet.</p>
        )}
        {unresolved > 0 && (
          <p className="mt-6 txt-small text-ui-fg-subtle" data-testid="build-unresolved-note">
            {unresolved} {unresolved === 1 ? "part" : "parts"} with a fitment record couldn&apos;t be
            shown because the catalogue could not match {unresolved === 1 ? "it" : "them"} to a
            product.
          </p>
        )}
      </section>
    </>
  )
}
