import { listProducts } from "@lib/data/products"
import { useStoreData } from "@lib/hooks/use-store-data"
import { HttpTypes } from "@hanzo/commerce-types"
import ProductActions from "@modules/products/components/product-actions"

export default function ProductActionsWrapper({
  id,
  region,
  initialProduct,
}: {
  id: string
  region: HttpTypes.StoreRegion
  initialProduct?: HttpTypes.StoreProduct
}) {
  const { data: product } = useStoreData(
    () =>
      listProducts({
        queryParams: { id: [id] },
        regionId: region.id,
      })
        .then(({ response }) => response.products[0] ?? initialProduct ?? null)
        .catch(() => initialProduct ?? null),
    [id, region.id],
    ["products"]
  )

  const active = product ?? initialProduct
  if (!active) {
    return null
  }

  return <ProductActions product={active} region={region} />
}
