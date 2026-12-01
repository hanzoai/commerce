import { Metadata } from "next"
import { cookies } from "next/headers"

import { listEligible } from "@lib/data/fitment"
import { listProducts } from "@lib/data/products"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { GARAGE_COOKIE, activeEntry, parseGarage } from "@modules/garage/garage"
import PartsList from "@modules/garage/parts-list"
import { offered } from "@modules/garage/verdict"
import { vehicleLabel } from "@modules/garage/picker"
import { HttpTypes } from "@hanzo/commerce-types"

export const metadata: Metadata = {
  title: "Parts for my vehicle",
  description: "Parts confirmed to fit the vehicle in your garage.",
}

type Props = {
  params: Promise<{ countryCode: string }>
  searchParams: Promise<{ unknown?: string }>
}

const CHUNK = 50

/** The catalogue's own products for these ids, asked a page of ids at a time. */
async function resolveProducts(ids: string[], countryCode: string) {
  const found = new Map<string, HttpTypes.StoreProduct>()
  for (let i = 0; i < ids.length; i += CHUNK) {
    const chunk = ids.slice(i, i + CHUNK)
    try {
      const {
        response: { products },
      } = await listProducts({
        countryCode,
        queryParams: { id: chunk, limit: CHUNK },
      })
      // Only a product whose id we asked for: a catalogue that ignores the
      // filter must not hand us a product for a part it did not name.
      for (const p of products) if (p.id && chunk.includes(p.id)) found.set(p.id, p)
    } catch {}
  }
  return found
}

export default async function PartsPage(props: Props) {
  const { countryCode } = await props.params
  const includeUnknown = (await props.searchParams).unknown === "1"
  const garage = parseGarage((await cookies()).get(GARAGE_COOKIE)?.value)
  const active = activeEntry(garage)

  const shell = (children: React.ReactNode, title = "Parts for my vehicle") => (
    <div className="content-container py-12">
      <h1 className="text-2xl-semi mb-2" data-testid="parts-title">
        {title}
      </h1>
      {children}
    </div>
  )

  if (!active) {
    return shell(
      <p>
        You have not picked a vehicle yet.{" "}
        <LocalizedClientLink href="/garage" className="underline">
          Add your vehicle
        </LocalizedClientLink>{" "}
        and we will show the parts that fit it.
      </p>
    )
  }

  const result = await listEligible(active.id, includeUnknown)
  const change = (
    <LocalizedClientLink href="/garage" className="underline">
      Change vehicle
    </LocalizedClientLink>
  )
  if (!result.ok) {
    return shell(
      <p role="status" data-testid="parts-unavailable">
        {result.message} {change}
      </p>,
      `Parts for my ${active.label}`
    )
  }

  const name = vehicleLabel(result.eligible.vehicle)
  const eligibleRows = offered(result.eligible.items, includeUnknown)
  const products = await resolveProducts(
    [...new Set(eligibleRows.map((r) => r.productId))],
    countryCode
  )
  // A part the catalogue cannot name (deleted, unpublished, or not served by
  // this catalogue API) is never offered as a fit; we only count it.
  const rows = eligibleRows.filter((r) => products.has(r.productId))
  const unresolved = eligibleRows.length - rows.length

  return shell(
    <>
      <p className="mb-6 text-ui-fg-subtle">
        {name} · {active.year} · {change}
      </p>
      <p className="mb-6 txt-small">
        {includeUnknown ? (
          <>
            Showing parts whose fit is not confirmed as well.{" "}
            <LocalizedClientLink href="/garage/parts" className="underline">
              Hide them
            </LocalizedClientLink>
          </>
        ) : (
          <>
            Only parts confirmed to fit are shown.{" "}
            <LocalizedClientLink href="/garage/parts?unknown=1" className="underline">
              Also show parts whose fit is not confirmed
            </LocalizedClientLink>
          </>
        )}
      </p>
      {rows.length === 0 ? (
        <p data-testid="parts-empty">
          No parts are confirmed to fit this vehicle yet.
        </p>
      ) : (
        <PartsList rows={rows} products={products} />
      )}
      {unresolved > 0 && (
        <p className="mt-6 txt-small text-ui-fg-subtle" data-testid="parts-unresolved-note">
          {unresolved} {unresolved === 1 ? "part" : "parts"} with a fitment record
          couldn&apos;t be shown because the catalogue could not match{" "}
          {unresolved === 1 ? "it" : "them"} to a product.
        </p>
      )}
    </>,
    `Parts for my ${name}`
  )
}
