import { listProducts } from "@lib/data/products"
import { getRegion } from "@lib/data/regions"
import { useStoreData } from "@lib/hooks/use-store-data"
import { HttpTypes } from "@hanzo/commerce-types"
import Product from "../product-preview"

type RelatedProductsProps = {
  product: HttpTypes.StoreProduct
  countryCode: string
}

export default function RelatedProducts({
  product,
  countryCode,
}: RelatedProductsProps) {
  const { data } = useStoreData(
    async () => {
      const region = await getRegion(countryCode)
      if (!region) return null
      const queryParams: HttpTypes.StoreProductListParams = {}
      if (region.id) queryParams.region_id = region.id
      if (product.collection_id) queryParams.collection_id = [product.collection_id]
      if (product.tags) {
        queryParams.tag_id = product.tags
          .map((t) => t.id)
          .filter(Boolean) as string[]
      }
      queryParams.is_giftcard = false

      const { response } = await listProducts({
        queryParams,
        countryCode,
      }).catch(() => ({ response: { products: [] as HttpTypes.StoreProduct[], count: 0 } }))

      return {
        region,
        products: response.products.filter((p) => p.id !== product.id),
      }
    },
    [product.id, product.collection_id, countryCode],
    ["products", "regions"]
  )

  if (!data || !data.products.length) {
    return null
  }

  return (
    <div>
      <div className="flex flex-col items-center text-center mb-16">
        <span className="text-base-regular text-gray-600 mb-6">
          Related products
        </span>
        <p className="text-2xl-regular text-ui-fg-base max-w-lg">
          You might also want to check out these products.
        </p>
      </div>

      <ul className="grid grid-cols-2 small:grid-cols-3 medium:grid-cols-4 gap-x-6 gap-y-8">
        {data.products.map((item) => (
          <li key={item.id}>
            <Product region={data.region} product={item} />
          </li>
        ))}
      </ul>
    </div>
  )
}
