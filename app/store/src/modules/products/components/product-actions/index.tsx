"use client"

import { addToCart } from "@lib/data/cart"
import { useIntersection } from "@lib/hooks/use-in-view"
import { HttpTypes } from "@hanzo/commerce-types"
import { Button } from "@hanzo/commerce-ui"
import Divider from "@modules/common/components/divider"
import OptionSelect from "@modules/products/components/product-actions/option-select"
import { useParams, usePathname, useSearchParams } from "next/navigation"
import { useEffect, useMemo, useRef, useState } from "react"
import ProductPrice from "../product-price"
import {
  findVariant,
  initialSelection,
  isPurchasable,
  selectionFromVariantId,
  selectValue,
  type Selection,
} from "@modules/products/lib/variant-selection"
import MobileActions from "./mobile-actions"
import { useRouter } from "next/navigation"

type ProductActionsProps = {
  product: HttpTypes.StoreProduct
  region: HttpTypes.StoreRegion
  disabled?: boolean
}

export default function ProductActions({
  product,
  disabled,
}: ProductActionsProps) {
  const router = useRouter()
  const pathname = usePathname()
  const searchParams = useSearchParams()

  const [options, setOptions] = useState<Selection>(() =>
    selectionFromVariantId(product.variants, searchParams.get("v_id"))
  )
  const [isAdding, setIsAdding] = useState(false)
  const countryCode = useParams().countryCode as string

  // If there is only 1 variant, preselect the options
  useEffect(() => {
    if (product.variants?.length === 1) {
      setOptions(initialSelection(product.variants))
    }
  }, [product.variants])

  const selectedVariant = useMemo(
    () => findVariant(product.variants, product.options, options),
    [product.variants, product.options, options]
  ) as HttpTypes.StoreProductVariant | undefined

  // update the options when a variant is selected
  const [note, setNote] = useState<string | null>(null)
  const setOptionValue = (optionId: string, value: string) => {
    const { selection, changed } = selectValue(
      product.variants,
      options,
      optionId,
      value
    )
    setOptions(selection)
    const title = (id: string) =>
      product.options?.find((o) => o.id === id)?.title ?? "option"
    setNote(
      changed.length
        ? `${value} is not offered with your earlier choice, so ${changed
            .map((id) => `${title(id)} is now ${selection[id]}`)
            .join(" and ")}.`
        : null
    )
  }

  const isValidVariant = !!selectedVariant

  useEffect(() => {
    const params = new URLSearchParams(searchParams.toString())
    const value = isValidVariant ? selectedVariant?.id : null

    if (params.get("v_id") === value) {
      return
    }

    if (value) {
      params.set("v_id", value)
    } else {
      params.delete("v_id")
    }

    router.replace(pathname + "?" + params.toString())
  }, [selectedVariant, isValidVariant])

  const inStock = isPurchasable(selectedVariant)

  const actionsRef = useRef<HTMLDivElement>(null)

  const inView = useIntersection(actionsRef, "0px")

  // add the selected variant to the cart
  const handleAddToCart = async () => {
    if (!selectedVariant?.id) return null

    setIsAdding(true)

    await addToCart({
      variantId: selectedVariant.id,
      quantity: 1,
      countryCode,
    })

    setIsAdding(false)
  }

  return (
    <>
      <div className="flex flex-col gap-y-2" ref={actionsRef}>
        <div>
          {(product.variants?.length ?? 0) > 1 && (
            <div className="flex flex-col gap-y-4">
              {(product.options || []).map((option) => {
                return (
                  <div key={option.id}>
                    <OptionSelect
                      option={option}
                      variants={product.variants}
                      selection={options}
                      updateOption={setOptionValue}
                      title={option.title ?? ""}
                      data-testid="product-options"
                      disabled={!!disabled || isAdding}
                    />
                  </div>
                )
              })}
              <p
                role="status"
                className="text-small-regular text-ui-fg-subtle"
                data-testid="selection-note"
              >
                {note}
              </p>
              <Divider />
            </div>
          )}
        </div>

        <ProductPrice product={product} variant={selectedVariant} />
        {selectedVariant?.sku && (
          <p className="text-small-regular text-ui-fg-subtle" data-testid="variant-sku">
            SKU {selectedVariant.sku}
          </p>
        )}

        <Button
          onClick={handleAddToCart}
          disabled={
            !inStock ||
            !selectedVariant ||
            !!disabled ||
            isAdding ||
            !isValidVariant
          }
          variant="primary"
          className="w-full h-10"
          isLoading={isAdding}
          data-testid="add-product-button"
        >
          {!selectedVariant
            ? "Select options"
            : !inStock
            ? "Out of stock"
            : "Add to cart"}
        </Button>
        <MobileActions
          product={product}
          variant={selectedVariant}
          options={options}
          updateOptions={setOptionValue}
          inStock={inStock}
          handleAddToCart={handleAddToCart}
          isAdding={isAdding}
          show={!inView}
          optionsDisabled={!!disabled || isAdding}
        />
      </div>
    </>
  )
}
