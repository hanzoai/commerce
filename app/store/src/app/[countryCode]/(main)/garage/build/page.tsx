import { Metadata } from "next"
import { cookies } from "next/headers"

import { getBrand } from "@lib/brand"
import { listEligible } from "@lib/data/fitment"
import { listProductsByIds } from "@lib/data/catalog"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { GARAGE_COOKIE, activeEntry, parseGarage } from "@modules/garage/garage"
import { vehicleLabel } from "@modules/garage/picker"
import { offered } from "@modules/garage/verdict"
import {
  buildQuery,
  chosenParts,
  parseBuild,
  partOptions,
  totals,
  type Query,
} from "@modules/studio/build"
import BuildView from "@modules/studio/build-view"
import SavedBuilds from "@modules/studio/saved-builds"

export const generateMetadata = async (): Promise<Metadata> => ({
  title: `${getBrand().name} Studio`,
  description: "Plan a build for your vehicle from parts confirmed to fit it.",
  // A build link names a vehicle and parts someone chose: not a page to index.
  robots: { index: false },
})

type Props = {
  params: Promise<{ countryCode: string }>
  searchParams: Promise<Query>
}

/**
 * The build studio. The build is the URL (`parseBuild`); with no vehicle in it,
 * the garage's active vehicle is used. Parts come from the fitment API's
 * eligibility for that vehicle, joined to the catalogue: nothing else can be
 * chosen, and a part in a link that no longer fits is left out and counted.
 */
export default async function BuildPage(props: Props) {
  const { countryCode } = await props.params
  const fromUrl = parseBuild(await props.searchParams)
  const active = activeEntry(parseGarage((await cookies()).get(GARAGE_COOKIE)?.value))
  const vehicle = fromUrl.vehicle ?? active?.id ?? null
  const title = `${getBrand().name} Studio`

  const shell = (children: React.ReactNode, current?: string) => (
    <div className="content-container py-12" data-testid="build-page">
      <h1 className="text-2xl-semi mb-2" data-testid="build-heading">
        {title}
      </h1>
      {children}
      <SavedBuilds current={current} />
    </div>
  )
  const change = (
    <LocalizedClientLink href="/garage" className="underline">
      {vehicle ? "Change vehicle" : "Add your vehicle"}
    </LocalizedClientLink>
  )

  if (!vehicle) {
    return shell(
      <p data-testid="build-no-vehicle">
        Pick your vehicle first and the studio shows only the parts that fit it. {change}
      </p>
    )
  }

  const result = await listEligible(vehicle, false)
  if (!result.ok) {
    return shell(
      <p role="status" data-testid="build-unavailable">
        {result.message} {change}
      </p>
    )
  }

  const name = vehicleLabel(result.eligible.vehicle)
  const fits = offered(result.eligible.items, false)
  const { products, complete } = await listProductsByIds(
    [...new Set(fits.map((r) => r.productId))],
    countryCode
  )
  // Without the whole catalogue a part could look gone when it is not: say so,
  // and leave the build (the URL) as it is rather than redraw it without them.
  if (!complete) {
    return shell(
      <p role="status" data-testid="build-unavailable">
        The catalogue could not be reached, so this build cannot be shown. Try again shortly.{" "}
        {change}
      </p>
    )
  }
  const options = partOptions(fits, products)
  const { chosen, dropped } = chosenParts({ ...fromUrl, vehicle }, options)
  const build = { vehicle, parts: chosen.map((c) => c.variant.id), budget: fromUrl.budget }

  return shell(
    <>
      <p className="mb-8 text-ui-fg-subtle" data-testid="build-vehicle">
        {name} · {change}
      </p>
      <BuildView
        countryCode={countryCode}
        vehicleName={name}
        build={build}
        options={options}
        chosen={chosen}
        totals={totals(chosen, build.budget)}
        dropped={dropped}
        unresolved={fits.filter((r) => !products.has(r.productId)).length}
      />
    </>,
    buildQuery(build)
  )
}
