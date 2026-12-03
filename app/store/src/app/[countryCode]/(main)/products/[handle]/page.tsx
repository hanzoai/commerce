import { Metadata } from "next"
import { notFound } from "next/navigation"
import { getBrand } from "@lib/brand"
import { resolveConfiguredBaseUrl } from "@lib/config-url"
import { listProducts } from "@lib/data/products"
import { getRegion } from "@lib/data/regions"
import ProductTemplate from "@modules/products/templates"
import { productPageImages } from "@modules/products/lib/page-data"
import {
  buildProductJsonLd,
  jsonLdScript,
} from "@modules/products/lib/structured-data"

type Props = {
  params: Promise<{ countryCode: string; handle: string }>
  searchParams: Promise<{ v_id?: string }>
}

export async function generateMetadata(props: Props): Promise<Metadata> {
  const params = await props.params
  const { handle } = params
  const region = await getRegion(params.countryCode)

  if (!region) {
    notFound()
  }

  const product = await listProducts({
    countryCode: params.countryCode,
    queryParams: { handle },
  }).then(({ response }) => response.products[0])

  if (!product) {
    notFound()
  }

  const brandName = getBrand().name
  return {
    title: `${product.title} | ${brandName}`,
    description: `${product.title}`,
    openGraph: {
      title: `${product.title} | ${brandName}`,
      description: `${product.title}`,
      images: product.thumbnail ? [product.thumbnail] : [],
    },
  }
}

export default async function ProductPage(props: Props) {
  const params = await props.params
  const region = await getRegion(params.countryCode)
  const searchParams = await props.searchParams

  const selectedVariantId = searchParams.v_id

  if (!region) {
    notFound()
  }

  const pricedProduct = await listProducts({
    countryCode: params.countryCode,
    queryParams: { handle: params.handle },
  }).then(({ response }) => response.products[0])

  const images = productPageImages(pricedProduct, selectedVariantId)

  if (!pricedProduct || !images) {
    notFound()
  }

  // The canonical URL exists only when the deployment states its public base
  // URL; otherwise the structured data carries none rather than a made-up one.
  const baseUrl = resolveConfiguredBaseUrl()
  const jsonLd = buildProductJsonLd({
    product: pricedProduct,
    url: baseUrl
      ? `${baseUrl}/${params.countryCode}/products/${pricedProduct.handle}`
      : null,
  })

  return (
    <>
      <script
        type="application/ld+json"
        dangerouslySetInnerHTML={{ __html: jsonLdScript(jsonLd) }}
      />
      <ProductTemplate
        product={pricedProduct}
        region={region}
        countryCode={params.countryCode}
        images={images}
        variantId={selectedVariantId}
      />
    </>
  )
}
