import { Suspense } from "react"

import { listCollections } from "@lib/data/collections"
import { listCategories } from "@lib/data/categories"
import { CatalogState } from "@lib/util/catalog-url"
import SkeletonProductGrid from "@modules/skeletons/templates/skeleton-product-grid"
import RefinementList from "@modules/store/components/refinement-list"

import PaginatedProducts from "./paginated-products"

/** A facet list the API could not give us is simply not offered. */
const orNone = async <T,>(p: Promise<T[]>): Promise<T[]> => {
  try {
    return await p
  } catch {
    return []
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
    orNone(listCollections().then((r) => r.collections)),
    orNone(listCategories()),
  ])

  const collection = collections.find((c) => c.handle === state.collection)
  const category = categories.find((c) => c.handle === state.category)

  return (
    <div
      className="flex flex-col small:flex-row small:items-start py-6 content-container"
      data-testid="category-container"
    >
      <RefinementList
        state={state}
        collections={collections.map((c) => ({ handle: c.handle, label: c.title }))}
        categories={categories.map((c) => ({ handle: c.handle, label: c.name }))}
      />
      <div className="w-full">
        <div className="mb-8 text-2xl-semi">
          <h1 data-testid="store-page-title">
            {collection?.title ?? category?.name ?? "All products"}
          </h1>
        </div>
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
      </div>
    </div>
  )
}

export default StoreTemplate
