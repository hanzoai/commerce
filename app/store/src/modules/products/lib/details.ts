/**
 * What the product states about itself, from real StoreProduct fields only:
 * material, origin, type, weight and size. A fact that is absent is absent from
 * the result: the page renders nothing for it rather than a default.
 *
 * Lead time, shipping and installation are NOT here. The storefront product
 * type carries no field for them (the Go product has `estimatedDelivery`, which
 * the /store type does not), so there is nothing real to read until the backend
 * contract names one.
 */

export type DetailsInput = {
  material?: string | null
  origin_country?: string | null
  type?: { value?: string | null } | null
  weight?: number | null
  length?: number | null
  width?: number | null
  height?: number | null
}

export type Detail = { key: string; label: string; value: string }

const text = (v: unknown): string | null =>
  typeof v === "string" && v.trim() !== "" ? v.trim() : null

export const specifications = (p: DetailsInput): Detail[] => {
  const out: Detail[] = []
  const add = (key: string, label: string, value: string | null) => {
    if (value) out.push({ key, label, value })
  }
  add("material", "Material", text(p.material))
  add("origin", "Country of origin", text(p.origin_country))
  add("type", "Type", text(p.type?.value))
  add("weight", "Weight", p.weight ? `${p.weight} g` : null)
  add(
    "dimensions",
    "Dimensions",
    p.length && p.width && p.height
      ? `${p.length}L x ${p.width}W x ${p.height}H`
      : null
  )
  return out
}
