import { listProducts } from "@lib/data/products"
import { useStoreData } from "@lib/hooks/use-store-data"
import { HttpTypes } from "@hanzo/commerce-types"
import type { MenuCollection } from "@lib/data/menu-collections"
import { Text } from "@hanzo/commerce-ui"

import InteractiveLink from "@modules/common/components/interactive-link"
import ProductPreview from "@modules/products/components/product-preview"

export default function ProductRail({
  collection,
  region,
}: {
  collection: MenuCollection
  region: HttpTypes.StoreRegion
}) {
  const { data: pricedProducts } = useStoreData(
    () =>
      listProducts({
        regionId: region.id,
        queryParams: {
          collection_id: collection.id,
          fields: "*variants.calculated_price",
        },
      })
        .then(({ response }) => response.products)
        .catch(() => []),
    [collection.id, region.id],
    ["products"]
  )

  if (!pricedProducts?.length) {
    return null
  }

  return (
    <div className="content-container py-12 small:py-24">
      <div className="flex justify-between mb-8">
        <Text className="txt-xlarge">{collection.title}</Text>
        <InteractiveLink href={`/collections/${collection.handle}`}>
          View all
        </InteractiveLink>
      </div>
      <ul className="grid grid-cols-2 small:grid-cols-3 gap-x-6 gap-y-24 small:gap-y-36">
        {pricedProducts.map((product) => (
          <li key={product.id}>
            <ProductPreview product={product} region={region} isFeatured />
          </li>
        ))}
      </ul>
    </div>
  )
}
