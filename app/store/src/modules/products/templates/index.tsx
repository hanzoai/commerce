import { useFitment } from "@lib/data/capabilities"
import React, { Suspense } from "react"

import ImageGallery from "@modules/products/components/image-gallery"
import ProductActions from "@modules/products/components/product-actions"
import ProductFitment, {
  FitmentCompare,
} from "@modules/products/components/product-fitment"
import ProductTabs from "@modules/products/components/product-tabs"
import RelatedProducts from "@modules/products/components/related-products"
import ProductInfo from "@modules/products/templates/product-info"
import SkeletonRelatedProducts from "@modules/skeletons/templates/skeleton-related-products"
import { HttpTypes } from "@hanzo/commerce-types"

import ProductActionsWrapper from "./product-actions-wrapper"

type ProductTemplateProps = {
  product: HttpTypes.StoreProduct
  region: HttpTypes.StoreRegion
  countryCode: string
  images: HttpTypes.StoreProductImage[]
  /** The option chosen on the page (`?v_id=`), if any. */
  variantId?: string
}

const ProductTemplate: React.FC<ProductTemplateProps> = ({
  product,
  region,
  countryCode,
  images,
  variantId,
}) => {
  // Shown unless the shop is known to have none: a failed read is said, not hidden.
  const answer = useFitment()
  const fitment = answer === "yes" || answer === "unknown"
  if (!product || !product.id) {
    return null
  }

  return (
    <>
      <div
        className="content-container grid gap-8 py-6 lg:grid-cols-[minmax(0,3fr)_minmax(320px,2fr)] lg:gap-16"
        data-testid="product-container"
      >
        <div className="min-w-0">
          <ImageGallery title={product.title} images={images} />
        </div>
        <div className="flex flex-col gap-y-8 lg:sticky lg:top-24 lg:self-start">
          <ProductInfo product={product} />
          <Suspense
            fallback={
              <ProductActions
                disabled={true}
                product={product}
                region={region}
              />
            }
          >
            <ProductActionsWrapper id={product.id} region={region} initialProduct={product} />
          </Suspense>
          {fitment && (
            <Suspense fallback={null}>
              <ProductFitment product={product} variantId={variantId} />
            </Suspense>
          )}
          <ProductTabs product={product} />
        </div>
        <div className="min-w-0 lg:col-span-2">
          {fitment && (
            <Suspense fallback={null}>
              <FitmentCompare
                product={product}
                variantId={variantId}
                countryCode={countryCode}
              />
            </Suspense>
          )}
        </div>
      </div>
      <div
        className="content-container my-16 small:my-32"
        data-testid="related-products-container"
      >
        <Suspense fallback={<SkeletonRelatedProducts />}>
          <RelatedProducts product={product} countryCode={countryCode} />
        </Suspense>
      </div>
    </>
  )
}

export default ProductTemplate
