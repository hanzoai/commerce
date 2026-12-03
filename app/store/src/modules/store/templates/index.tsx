import { Suspense } from "react"

import { listCollections } from "@lib/data/collections"
import { CatalogState } from "@lib/util/catalog-url"
import SkeletonProductGrid from "@modules/skeletons/templates/skeleton-product-grid"
import RefinementList from "@modules/store/components/refinement-list"

import PaginatedProducts from "./paginated-products"

/** A facet list the API could not give us is null: not offered, and said so. */
const orNull = async <T,>(p: Promise<T[]>): Promise<T[] | null> => {
  try {
    return await p
  } catch {
    return null
  }
}

const StoreTemplate = async ({
  state,
  countryCode,
}: {
  state: CatalogState
  countryCode: string
}) => {
  const collections = await orNull(listCollections().then((r) => r.collections))
  const facetsDown = collections === null
  const filtered = !!state.collection

  const collection = (collections ?? []).find((c) => c.handle === state.collection)

  return (
    <div
      className="flex flex-col small:flex-row small:items-start py-6 content-container"
      data-testid="category-container"
    >
      <RefinementList
        state={state}
        collections={(collections ?? []).map((c) => ({ handle: c.handle, label: c.title }))}
      />
      <div className="w-full">
        <div className="mb-8 text-2xl-semi">
          <h1 data-testid="store-page-title">
            {collection?.title ?? "All products"}
          </h1>
        </div>
        {facetsDown && filtered ? (
          <p className="py-12 text-ui-fg-subtle" data-testid="filters-unavailable">
            Collections could not be loaded, so this filter
            cannot be applied right now. Try again shortly.
          </p>
        ) : (
        <Suspense fallback={<SkeletonProductGrid />}>
          <PaginatedProducts
            state={state}
            basePath={`/${countryCode}/store`}
            collectionId={collection?.id}
            unresolved={!!state.collection && !collection}
            countryCode={countryCode}
          />
        </Suspense>
        )}
      </div>
    </div>
  )
}

export default StoreTemplate
