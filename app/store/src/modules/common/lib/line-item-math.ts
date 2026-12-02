export type LineTotalPricing = {
  currentPrice: number
  originalPrice: number | null
  percentageDiff: number
}

export type LineUnitPricing = {
  unitPrice: number
  originalUnitPrice: number | null
  percentageDiff: number
}

export const lineTotalPricing = (
  total: number | null | undefined,
  originalTotal: number | null | undefined
): LineTotalPricing | null => {
  if (typeof total !== "number" || !Number.isFinite(total)) {
    return null
  }
  if (
    typeof originalTotal === "number" &&
    Number.isFinite(originalTotal) &&
    originalTotal > 0 &&
    total < originalTotal
  ) {
    return {
      currentPrice: total,
      originalPrice: originalTotal,
      percentageDiff: Math.round(((originalTotal - total) / originalTotal) * 100),
    }
  }
  return { currentPrice: total, originalPrice: null, percentageDiff: 0 }
}

export const lineUnitPricing = (
  total: number | null | undefined,
  originalTotal: number | null | undefined,
  quantity: number | null | undefined
): LineUnitPricing | null => {
  if (
    typeof total !== "number" ||
    !Number.isFinite(total) ||
    typeof quantity !== "number" ||
    !Number.isFinite(quantity) ||
    quantity <= 0
  ) {
    return null
  }
  const unitPrice = total / quantity
  if (
    typeof originalTotal === "number" &&
    Number.isFinite(originalTotal) &&
    originalTotal > 0 &&
    total < originalTotal
  ) {
    return {
      unitPrice,
      originalUnitPrice: originalTotal / quantity,
      percentageDiff: Math.round(((originalTotal - total) / originalTotal) * 100),
    }
  }
  return { unitPrice, originalUnitPrice: null, percentageDiff: 0 }
}
