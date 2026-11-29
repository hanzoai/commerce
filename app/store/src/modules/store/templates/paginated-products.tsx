import { listProducts, listProductsWithSort } from "@lib/data/products"
import { getRegion } from "@lib/data/regions"
import { availabilityOf } from "@lib/util/availability"
import {
  CatalogState,
  catalogHref,
  isRefined,
  totalPages as pageCount,
} from "@lib/util/catalog-url"
import ProductPreview from "@modules/products/components/product-preview"
import Link from "next/link"
import { Pagination } from "@modules/store/components/pagination"

export const PRODUCT_LIMIT = 12
/** listProductsWithSort sorts within this many products (price sorts only). */
const SORT_WINDOW = 100

type PaginatedProductsParams = {
  limit: number
  q?: string
  collection_id?: string[]
  category_id?: string[]
  id?: string[]
  order?: string
}

const STOCK_LABEL = {
  in_stock: "In stock",
  out_of_stock: "Out of stock",
} as const

export default async function PaginatedProducts({
  state,
  basePath,
  collectionId,
  categoryId,
  productsIds,
  unresolved,
  countryCode,
}: {
  state: CatalogState
  /** Path of the listing, country code included; page links are built on it. */
  basePath: string
  collectionId?: string
  categoryId?: string
  productsIds?: string[]
  /** A collection or category in the URL that the catalogue does not have. */
  unresolved?: boolean
  countryCode: string
}) {
  const queryParams: PaginatedProductsParams = { limit: PRODUCT_LIMIT }

  if (state.q) queryParams.q = state.q
  if (collectionId) queryParams.collection_id = [collectionId]
  if (categoryId) queryParams.category_id = [categoryId]
  if (productsIds) queryParams.id = productsIds

  const region = await getRegion(countryCode)

  if (!region) {
    return null
  }

  const byPrice = state.sortBy !== "created_at"

  // Newest first is the API's own ordering, paged by the API. Price has no
  // server-side order, so it sorts the first SORT_WINDOW matches here.
  const {
    response: { products, count },
  } = unresolved
    ? { response: { products: [], count: 0 } }
    : byPrice
    ? await listProductsWithSort({
        page: state.page,
        queryParams,
        sortBy: state.sortBy,
        countryCode,
      })
    : await listProducts({
        pageParam: state.page,
        queryParams: { ...queryParams, order: "-created_at" },
        countryCode,
      })

  const totalPages = pageCount(count, PRODUCT_LIMIT)

  if (products.length === 0) {
    const refined = isRefined(state)
    return (
      <div className="py-12" data-testid="no-results">
        <h2 className="text-large-semi mb-2">
          {state.q
            ? `No products match "${state.q}"`
            : refined
              ? "No products match these filters"
              : state.page > 1
                ? "There is no page here"
                : "No products yet"}
        </h2>
        <p className="text-ui-fg-subtle mb-4">
          {refined || state.page > 1
            ? "Check the spelling, try fewer words, or clear the search."
            : "This catalogue has nothing to show."}
        </p>
        {(refined || state.page > 1) && (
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
      {byPrice && count > SORT_WINDOW && (
        <p className="txt-compact-small text-ui-fg-muted mb-4">
          Price order covers the first {SORT_WINDOW} matches.{" "}
          <a className="underline" href={catalogHref(basePath, state, { sortBy: "created_at" })}>
            Show newest first
          </a>
        </p>
      )}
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
