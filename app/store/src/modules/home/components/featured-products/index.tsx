import { HttpTypes } from "@hanzo/commerce-types"
import type { MenuCollection } from "@lib/data/menu-collections"
import ProductRail from "@modules/home/components/featured-products/product-rail"

export default function FeaturedProducts({
  collections,
  region,
}: {
  collections: MenuCollection[]
  region: HttpTypes.StoreRegion
}) {
  return (
    <>
      {collections.map((collection) => (
        <li key={collection.id}>
          <ProductRail collection={collection} region={region} />
        </li>
      ))}
    </>
  )
}
