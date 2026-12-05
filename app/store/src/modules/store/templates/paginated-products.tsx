import { listProducts } from "@lib/data/products"
import { getRegion } from "@lib/data/regions"
import { useStoreData } from "@lib/hooks/use-store-data"
import { availabilityOf } from "@lib/util/availability"
import {
  CatalogState,
  catalogListParams,
  isRefined,
  totalPages as pageCount,
} from "@lib/util/catalog-url"
import ProductPreview from "@modules/products/components/product-preview"
import SkeletonProductGrid from "@modules/skeletons/templates/skeleton-product-grid"
import Link from "@lib/link"
import { Pagination } from "@modules/store/components/pagination"
import { HttpTypes } from "@hanzo/commerce-types"

export const PRODUCT_LIMIT = 12

const STOCK_LABEL = {
  in_stock: "In stock",
  out_of_stock: "Out of stock",
} as const

export default function PaginatedProducts({
  state,
  basePath,
  collectionId,
  categoryId,
  productsIds,
  unresolved,
  countryCode,
}: {
  state: CatalogState
  basePath: string
  collectionId?: string
  categoryId?: string
  productsIds?: string[]
  unresolved?: boolean
  countryCode: string
}) {
  const stateKey = JSON.stringify({ state, collectionId, categoryId, productsIds, unresolved, countryCode })

  const { data, loading } = useStoreData(
    async () => {
      const region = await getRegion(countryCode)
      if (!region) {
        return { region: null, products: [] as HttpTypes.StoreProduct[], count: 0 }
      }
      if (unresolved) {
        return { region, products: [] as HttpTypes.StoreProduct[], count: 0 }
      }
      const queryParams: Record<string, unknown> = {
        ...catalogListParams(state, {
          collectionId,
          categoryId,
          limit: PRODUCT_LIMIT,
        }),
        ...(productsIds ? { id: productsIds } : {}),
      }
      const { response } = await listProducts({
        pageParam: state.page,
        queryParams,
        countryCode,
      }).catch(() => ({ response: { products: [] as HttpTypes.StoreProduct[], count: 0 } }))
      return { region, products: response.products, count: response.count }
    },
    [stateKey],
    ["products", "regions"]
  )

  if (loading && !data) {
    return <SkeletonProductGrid />
  }

  if (!data?.region) {
    return (
      <div className="py-12" data-testid="no-results">
        <p className="text-ui-fg-subtle">Catalog is syncing — check back shortly.</p>
      </div>
    )
  }

  const { region, products, count } = data
  const totalPages = pageCount(count, PRODUCT_LIMIT)

  if (products.length === 0) {
    const pastEnd = count > 0
    const refined = isRefined(state)
    return (
      <div className="py-12" data-testid="no-results">
        <h2 className="text-large-semi mb-2">
          {pastEnd
            ? "There is no page here"
            : state.q
              ? `No products match "${state.q}"`
              : refined
                ? "No products match these filters"
                : "No products yet"}
        </h2>
        <p className="text-ui-fg-subtle mb-4">
          {pastEnd
            ? `This list has ${totalPages} ${totalPages === 1 ? "page" : "pages"}.`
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
    )
  }

  return (
    <>
      <p className="txt-compact-small text-ui-fg-muted mb-4" data-testid="result-count">
        {count} {count === 1 ? "product" : "products"}
        {state.q ? ` for "${state.q}"` : ""}
      </p>
      <ul
        className="grid grid-cols-2 w-full small:grid-cols-3 medium:grid-cols-4 gap-x-6 gap-y-8"
        data-testid="products-list"
      >
        {products.map((p) => {
          const stock = availabilityOf(p)
          return (
            <li key={p.id}>
              <ProductPreview product={p} region={region} />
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
