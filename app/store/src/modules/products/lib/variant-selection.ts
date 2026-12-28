/**
 * Variant selection: which real variant a set of chosen option values names,
 * which values can still be chosen, and whether a variant can be bought.
 * Pure functions over the product's own variants and options, so the picker,
 * the mobile sheet, the URL (`v_id`) and the structured data all agree.
 */

export type Selection = Record<string, string | undefined>

export type VariantLike = {
  id: string
  options?: { option_id?: string | null; value?: string | null }[] | null
  manage_inventory?: boolean | null
  allow_backorder?: boolean | null
  inventory_quantity?: number | null
}

export type OptionLike = {
  id: string
  values?: { value: string }[] | null
}

/** option id -> value for one variant. */
export const variantSelection = (variant: VariantLike): Selection => {
  const out: Selection = {}
  for (const o of variant.options ?? []) {
    if (o.option_id && o.value != null) out[o.option_id] = o.value
  }
  return out
}

const matches = (variant: VariantLike, selection: Selection): boolean => {
  const have = variantSelection(variant)
  return Object.entries(selection).every(
    ([id, value]) => value === undefined || have[id] === value
  )
}

/**
 * The variant a COMPLETE selection names: every option the product declares
 * has a value, and exactly one variant carries them. Undefined while the
 * choice is partial or names a combination that does not exist.
 */
export const findVariant = (
  variants: VariantLike[] | null | undefined,
  options: OptionLike[] | null | undefined,
  selection: Selection
): VariantLike | undefined => {
  if (!variants?.length) return undefined
  const optionIds = (options ?? []).map((o) => o.id)
  if (optionIds.some((id) => selection[id] === undefined)) return undefined
  return variants.find((v) => matches(v, selection))
}

/** There is something to choose only between two or more variants. A product
 *  may also have one variant and no options at all, which leaves a picker with
 *  nothing to name. */
export const hasChoice = (
  variants: VariantLike[] | null | undefined
): boolean => (variants?.length ?? 0) > 1

/** A product with a single variant needs no choosing: its selection is given. */
export const initialSelection = (
  variants: VariantLike[] | null | undefined
): Selection => (variants?.length === 1 ? variantSelection(variants[0]) : {})

/** The selection a `v_id` names, or empty when it names no variant here. */
export const selectionFromVariantId = (
  variants: VariantLike[] | null | undefined,
  id: string | null | undefined
): Selection => {
  const v = id ? variants?.find((x) => x.id === id) : undefined
  return v ? variantSelection(v) : {}
}

/** Can this variant be put in a cart, by the inventory fields it states? */
export const isPurchasable = (variant: VariantLike | undefined): boolean => {
  if (!variant) return false
  if (!variant.manage_inventory) return true
  if (variant.allow_backorder) return true
  return (variant.inventory_quantity ?? 0) > 0
}

/**
 * How choosing `value` for `optionId` reads in the picker: "purchasable" or
 * "soldOut" for the variants it would land on, "unavailable" when no variant
 * carries the value at all. A value that conflicts with the other chosen values
 * is still reachable (see `selectValue`), so it reads by the variants that carry
 * it, not as unavailable.
 */
export const valueState = (
  variants: VariantLike[] | null | undefined,
  selection: Selection,
  optionId: string,
  value: string
): "purchasable" | "soldOut" | "unavailable" => {
  const next = { ...selection, [optionId]: value }
  let candidates = (variants ?? []).filter((v) => matches(v, next))
  if (candidates.length === 0) {
    candidates = (variants ?? []).filter(
      (v) => variantSelection(v)[optionId] === value
    )
  }
  if (candidates.length === 0) return "unavailable"
  return candidates.some(isPurchasable) ? "purchasable" : "soldOut"
}

/**
 * Choose `value` for `optionId`. When the other chosen values still name an
 * existing variant, they are kept. Otherwise the picker never dead-ends: it
 * moves to the existing variant carrying `value` that keeps the most of the
 * current choice (a purchasable one first) and reports which other options had
 * to change, so the page can say so.
 */
export const selectValue = (
  variants: VariantLike[] | null | undefined,
  selection: Selection,
  optionId: string,
  value: string
): { selection: Selection; changed: string[] } => {
  const next = { ...selection, [optionId]: value }
  const all = variants ?? []
  if (all.some((v) => matches(v, next))) return { selection: next, changed: [] }

  const carrying = all.filter((v) => variantSelection(v)[optionId] === value)
  if (carrying.length === 0) return { selection: next, changed: [] }

  const kept = (v: VariantLike) => {
    const have = variantSelection(v)
    return Object.entries(selection).filter(
      ([id, val]) => id !== optionId && val !== undefined && have[id] === val
    ).length
  }
  const best = [...carrying].sort(
    (a, b) =>
      Number(isPurchasable(b)) - Number(isPurchasable(a)) || kept(b) - kept(a)
  )[0]
  const chosen = variantSelection(best)
  const changed = Object.keys(selection).filter(
    (id) =>
      id !== optionId && selection[id] !== undefined && chosen[id] !== selection[id]
  )
  return { selection: chosen, changed }
}
