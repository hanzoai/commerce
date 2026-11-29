import { Metadata } from "next"

import FeaturedProducts from "@modules/home/components/featured-products"
import Hero from "@modules/home/components/hero"
import { getBrand } from "@lib/brand"
import { listMenuCollections } from "@lib/data/menu-collections"
import { getRegion } from "@lib/data/regions"

export const generateMetadata = (): Metadata => {
  const brand = getBrand()
  return { title: brand.name, description: brand.description }
}

export default async function Home(props: {
  params: Promise<{ countryCode: string }>
}) {
  const params = await props.params

  const { countryCode } = params

  const region = await getRegion(countryCode)

  const collections = await listMenuCollections()

  if (!region) {
    return null
  }

  return (
    <>
      <Hero />
      <div className="py-12">
        <ul className="flex flex-col gap-x-6">
          {collections ? (
            <FeaturedProducts collections={collections} region={region} />
          ) : (
            <li className="content-container text-ui-fg-subtle" data-testid="home-collections-unavailable">
              Collections are unavailable right now.
            </li>
          )}
        </ul>
      </div>
    </>
  )
}
