import { Metadata } from "next"
import { notFound } from "next/navigation"

import { getBrand } from "@lib/brand"
import { resolveConfiguredBaseUrl } from "@lib/config-url"
import { getCollectionByHandle } from "@lib/data/collections"
import { StoreCollection } from "@hanzo/commerce-types"
import CollectionTemplate from "@modules/collections/templates"
import { listProducts } from "@lib/data/products"
import {
  canonicalUrl,
  catalogListParams,
  parseCatalogState,
} from "@lib/util/catalog-url"

type Props = {
  params: Promise<{ handle: string; countryCode: string }>
  searchParams: Promise<Record<string, string | string[] | undefined>>
}

export const PRODUCT_LIMIT = 12

export async function generateMetadata(props: Props): Promise<Metadata> {
  const params = await props.params
  const collection = await getCollectionByHandle(params.handle)

  if (!collection) {
    notFound()
  }

  const state = parseCatalogState(await props.searchParams)
  const count = await listProducts({
    pageParam: state.page,
    queryParams: catalogListParams(state, {
      collectionId: collection.id,
      limit: PRODUCT_LIMIT,
    }),
    countryCode: params.countryCode,
  })
    .then(({ response }) => response.count)
    .catch(() => undefined)
  const canonical =
    count === undefined
      ? undefined
      : canonicalUrl({
          baseUrl: resolveConfiguredBaseUrl(),
          path: `/${params.countryCode}/collections/${params.handle}`,
          state,
          count,
          perPage: PRODUCT_LIMIT,
        })

  const metadata = {
    title: `${collection.title} | ${getBrand().name}`,
    description: `${collection.title} collection`,
    ...(canonical ? { alternates: { canonical } } : {}),
  } as Metadata

  return metadata
}

export default async function CollectionPage(props: Props) {
  const searchParams = await props.searchParams
  const params = await props.params

  const collection = await getCollectionByHandle(params.handle).then(
    (collection: StoreCollection) => collection
  )

  if (!collection) {
    notFound()
  }

  return (
    <CollectionTemplate
      collection={collection}
      state={parseCatalogState(searchParams)}
      countryCode={params.countryCode}
    />
  )
}
