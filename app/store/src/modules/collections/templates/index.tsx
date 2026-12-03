import { Suspense } from "react"

import { getGarageFacets } from "@lib/data/garage"

import { CatalogState } from "@lib/util/catalog-url"
import SkeletonProductGrid from "@modules/skeletons/templates/skeleton-product-grid"
import RefinementList from "@modules/store/components/refinement-list"
import PaginatedProducts from "@modules/store/templates/paginated-products"
import { HttpTypes } from "@hanzo/commerce-types"

export default async function CollectionTemplate({
  state,
  collection,
  countryCode,
}: {
  state: CatalogState
  collection: HttpTypes.StoreCollection
  countryCode: string
}) {
  return (
    <div className="flex flex-col small:flex-row small:items-start py-6 content-container">
      <RefinementList state={state} vehicles={await getGarageFacets()} />
      <div className="w-full">
        <div className="mb-8 text-2xl-semi">
          <h1>{collection.title}</h1>
        </div>
        <Suspense
          fallback={
            <SkeletonProductGrid
              numberOfProducts={collection.products?.length}
            />
          }
        >
          <PaginatedProducts
            state={state}
            basePath={`/${countryCode}/collections/${collection.handle}`}
            collectionId={collection.id}
            countryCode={countryCode}
          />
        </Suspense>
      </div>
    </div>
  )
}
