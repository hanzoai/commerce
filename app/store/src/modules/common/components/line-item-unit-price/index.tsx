import { convertToLocale } from "@lib/util/money"
import { HttpTypes } from "@hanzo/commerce-types"
import { clx } from "@hanzo/commerce-ui"
import { lineUnitPricing } from "@modules/common/lib/line-item-math"

type LineItemUnitPriceProps = {
  item: HttpTypes.StoreCartLineItem | HttpTypes.StoreOrderLineItem
  style?: "default" | "tight"
  currencyCode: string
}

const LineItemUnitPrice = ({
  item,
  style = "default",
  currencyCode,
}: LineItemUnitPriceProps) => {
  const pricing = lineUnitPricing(item.total, item.original_total, item.quantity)
  if (!pricing) {
    return null
  }
  const hasReducedPrice = pricing.originalUnitPrice !== null

  return (
    <div className="flex flex-col text-ui-fg-muted justify-center h-full">
      {pricing.originalUnitPrice !== null && (
        <>
          <p>
            {style === "default" && (
              <span className="text-ui-fg-muted">Original: </span>
            )}
            <span
              className="line-through"
              data-testid="product-unit-original-price"
            >
              {convertToLocale({
                amount: pricing.originalUnitPrice,
                currency_code: currencyCode,
              })}
            </span>
          </p>
          {style === "default" && (
            <span className="text-ui-fg-interactive">
              -{pricing.percentageDiff}%
            </span>
          )}
        </>
      )}
      <span
        className={clx("text-base-regular", {
          "text-ui-fg-interactive": hasReducedPrice,
        })}
        data-testid="product-unit-price"
      >
        {convertToLocale({
          amount: pricing.unitPrice,
          currency_code: currencyCode,
        })}
      </span>
    </div>
  )
}

export default LineItemUnitPrice
