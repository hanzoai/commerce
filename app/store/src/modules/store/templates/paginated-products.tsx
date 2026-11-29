import { listProducts } from "@lib/data/products"
import { getRegion } from "@lib/data/regions"
import { availabilityOf } from "@lib/util/availability"
import {
  CatalogState,
  catalogListParams,
  isRefined,
  totalPages as pageCount,
} from "@lib/util/catalog-url"
import ProductPreview from "@modules/products/components/product-preview"
import Link from "next/link"
import { Pagination } from "@modules/store/components/pagination"

export const PRODUCT_LIMIT = 12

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
  const queryParams: Record<string, unknown> = {
    ...catalogListParams(state, {
      collectionId,
      categoryId,
      limit: PRODUCT_LIMIT,
    }),
    ...(productsIds ? { id: productsIds } : {}),
  }

  const region = await getRegion(countryCode)

  if (!region) {
    return null
  }

  const {
    response: { products, count },
  } = unresolved
    ? { response: { products: [], count: 0 } }
    : await listProducts({
        pageParam: state.page,
        queryParams,
        countryCode,
      })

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
