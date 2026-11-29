import { Metadata } from "next"
import { notFound } from "next/navigation"

import { getCollectionByHandle, listCollections } from "@lib/data/collections"
import { listRegions } from "@lib/data/regions"
import { StoreCollection, StoreRegion } from "@hanzo/commerce-types"
import CollectionTemplate from "@modules/collections/templates"
import { catalogHref, parseCatalogState } from "@lib/util/catalog-url"

type Props = {
  params: Promise<{ handle: string; countryCode: string }>
  searchParams: Promise<Record<string, string | string[] | undefined>>
}

export const PRODUCT_LIMIT = 12

export async function generateStaticParams() {
  try {
  const { collections } = await listCollections({
    fields: "*products",
  })

  if (!collections) {
    return []
  }

  const countryCodes = await listRegions().then(
    (regions: StoreRegion[]) =>
      regions
        ?.map((r) => r.countries?.map((c) => c.iso_2))
        .flat()
        .filter(Boolean) as string[]
  )

  const collectionHandles = collections.map(
    (collection: StoreCollection) => collection.handle
  )

  const staticParams = countryCodes
    ?.map((countryCode: string) =>
      collectionHandles.map((handle: string | undefined) => ({
        countryCode,
        handle,
      }))
    )
    .flat()

  return staticParams
  } catch {
    // Catalog API unreachable at build (e.g. CI/Docker has no network to
    // api.commerce.hanzo.ai) — skip pre-render; these render on-demand instead.
    return []
  }
}

export async function generateMetadata(props: Props): Promise<Metadata> {
  const params = await props.params
  const collection = await getCollectionByHandle(params.handle)

  if (!collection) {
    notFound()
  }

  const metadata = {
    title: `${collection.title} | Hanzo Commerce`,
    description: `${collection.title} collection`,
    alternates: {
      canonical: catalogHref(
        `/${params.countryCode}/collections/${params.handle}`,
        parseCatalogState(await props.searchParams),
        { page: parseCatalogState(await props.searchParams).page }
      ),
    },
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
