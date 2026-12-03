/**
 * Automotive fitment as the Go API serves it (`GET /v1/vehicle`,
 * `GET /v1/fitment/eligible`, `GET /v1/fitment/verdict`). These are not Medusa
 * shapes: they mirror `models/vehicle`, `models/fitment` and `api/fitment`.
 */

export type StoreFitmentVerdict =
  | "verified"
  | "conditional"
  | "incompatible"
  | "unknown"

/** One car a part may or may not fit. `id` is derived from the identity fields. */
export type StoreVehicle = {
  id: string
  make: string
  model: string
  generation: string
  bodyStyle?: string
  trim?: string
  bumperVariant?: string
  market?: string
  yearFrom: number
  /** Absent (0) while the vehicle is still in production. */
  yearTo?: number
}

/** `GET /v1/vehicle` answers a bare array (no pagination yet). */
export type StoreVehicleListResponse = StoreVehicle[]

export type StoreEligibleItem = {
  id: string
  productId: string
  variantId?: string
  verdict: StoreFitmentVerdict
  /** Present on a conditional verdict. */
  conditions?: string
  /** How many evidence items back the verdict. */
  evidence: number
  /** On a product-level row: variants that have their own, not eligible, row. */
  exceptVariants?: string[]
}

export type StoreEligibleResponse = {
  vehicleId: string
  includeUnknown: boolean
  count: number
  /** `[]` when nothing is eligible. */
  items: StoreEligibleItem[]
  vehicle: StoreVehicle
}

/** One piece of evidence behind a verdict. Only its kind is read by a storefront. */
export type StoreFitmentEvidence = {
  seq: number
  kind: string
}

/**
 * One recorded fitment as `GET /v1/fitment?productId=` answers it (a part, one
 * of its variants or all of them, and one vehicle). The API also returns the
 * evidence's sources, notes and recorders and the revision history; those are
 * the merchant's records and are deliberately not typed here.
 */
export type StoreFitment = {
  id: string
  productId: string
  /** Absent when the verdict is about the product as a whole. */
  variantId?: string
  vehicleId: string
  verdict: StoreFitmentVerdict
  conditions?: string
  evidence: StoreFitmentEvidence[]
}

/** `GET /v1/fitment?productId=` answers a bare array, ordered by id. */
export type StoreFitmentListResponse = StoreFitment[]
