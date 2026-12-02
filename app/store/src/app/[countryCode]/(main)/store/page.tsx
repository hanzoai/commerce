import { Metadata } from "next"

import { resolveConfiguredBaseUrl } from "@lib/config-url"
import { listProducts } from "@lib/data/products"
import {
  canonicalUrl,
  catalogListParams,
  parseCatalogState,
} from "@lib/util/catalog-url"
import StoreTemplate from "@modules/store/templates"
import { PRODUCT_LIMIT } from "@modules/store/templates/paginated-products"

type Params = {
  searchParams: Promise<Record<string, string | string[] | undefined>>
  params: Promise<{
    countryCode: string
  }>
}

/**
 * One view, one canonical URL: `?page=1`, stray params and spacing collapse.
 * Only the unfiltered list gets one: a collection or category filter is a
 * variant, and a handle the catalogue lacks is a soft 404.
 */
export async function generateMetadata(props: Params): Promise<Metadata> {
  const { countryCode } = await props.params
  const state = parseCatalogState(await props.searchParams)
  const metadata: Metadata = {
    title: "Store",
    description: "Explore all of our products.",
  }
  if (state.collection || state.category) return metadata

  // The same request the page makes, served from the data cache.
  const count = await listProducts({
    pageParam: state.page,
    queryParams: catalogListParams(state, { limit: PRODUCT_LIMIT }),
    countryCode,
  })
    .then(({ response }) => response.count)
    .catch(() => undefined)
  const canonical =
    count === undefined
      ? undefined
      : canonicalUrl({
          baseUrl: resolveConfiguredBaseUrl(),
          path: `/${countryCode}/store`,
          state,
          count,
          perPage: PRODUCT_LIMIT,
        })
  return canonical ? { ...metadata, alternates: { canonical } } : metadata
}

export default async function StorePage(props: Params) {
  const params = await props.params
  const searchParams = await props.searchParams

  return (
    <StoreTemplate
      state={parseCatalogState(searchParams)}
      countryCode={params.countryCode}
    />
  )
}
