import { listCollections } from "@lib/data/collections"
import { getGarageFacets } from "@lib/data/garage"
import { listCategories } from "@lib/data/categories"
import { useStoreData } from "@lib/hooks/use-store-data"
import { CatalogState } from "@lib/util/catalog-url"
import RefinementList from "@modules/store/components/refinement-list"

import PaginatedProducts from "./paginated-products"

const StoreTemplate = ({
  state,
  countryCode,
}: {
  state: CatalogState
  countryCode: string
}) => {
  const { data } = useStoreData(
    async () => {
      const [collections, categories] = await Promise.all([
        listCollections()
          .then((r) => r.collections)
          .catch(() => null),
        listCategories({ fields: "id,handle,name" }).catch(() => null),
      ])
      return { collections, categories }
    },
    [],
    ["collections", "categories"]
  )

  const collections = data?.collections ?? []
  const categories = data?.categories ?? []
  const facetsDown = data !== undefined && (data.collections === null || data.categories === null)
  const filtered = !!(state.collection || state.category)

  const collection = collections.find((c) => c.handle === state.collection)
  const category = categories.find((c) => c.handle === state.category)

  return (
    <div
      className="flex flex-col small:flex-row small:items-start py-6 content-container"
      data-testid="category-container"
    >
      <RefinementList
        state={state}
        vehicles={getGarageFacets()}
        collections={collections.map((c) => ({ handle: c.handle, label: c.title }))}
        categories={categories.map((c) => ({ handle: c.handle, label: c.name }))}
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
          <PaginatedProducts
            state={state}
            basePath={`/${countryCode}/store`}
            collectionId={collection?.id}
            categoryId={category?.id}
            unresolved={
              data !== undefined &&
              ((!!state.collection && !collection) ||
                (!!state.category && !category))
            }
            countryCode={countryCode}
          />
        )}
      </div>
    </div>
  )
}

export default StoreTemplate
