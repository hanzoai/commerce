import { Suspense } from "react"

import { listCollections } from "@lib/data/collections"
import { getGarageFacets } from "@lib/data/garage"
import { listCategories } from "@lib/data/categories"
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
  const [collections, categories] = await Promise.all([
    orNull(listCollections().then((r) => r.collections)),
    orNull(listCategories({ fields: "id,handle,name" })),
  ])
  const facetsDown = collections === null || categories === null
  const filtered = !!(state.collection || state.category)

  const collection = (collections ?? []).find((c) => c.handle === state.collection)
  const category = (categories ?? []).find((c) => c.handle === state.category)

  return (
    <div
      className="flex flex-col small:flex-row small:items-start py-6 content-container"
      data-testid="category-container"
    >
      <RefinementList
        state={state}
        vehicles={await getGarageFacets()}
        collections={(collections ?? []).map((c) => ({ handle: c.handle, label: c.title }))}
        categories={(categories ?? []).map((c) => ({ handle: c.handle, label: c.name }))}
      />
      <div className="w-full">
        <div className="mb-8 text-2xl-semi">
          <h1 data-testid="store-page-title">
            {collection?.title ?? category?.name ?? "All products"}
          </h1>
        </div>
        {facetsDown && filtered ? (
          <p className="py-12 text-ui-fg-subtle" data-testid="filters-unavailable">
            Collections and categories could not be loaded, so this filter
            cannot be applied right now. Try again shortly.
          </p>
        ) : (
        <Suspense fallback={<SkeletonProductGrid />}>
          <PaginatedProducts
            state={state}
            basePath={`/${countryCode}/store`}
            collectionId={collection?.id}
            categoryId={category?.id}
            unresolved={
              (!!state.collection && !collection) ||
              (!!state.category && !category)
            }
            countryCode={countryCode}
          />
        </Suspense>
        )}
      </div>
    </div>
  )
}

export default StoreTemplate
