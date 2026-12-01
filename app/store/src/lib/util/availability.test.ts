import assert from "node:assert/strict"
import { test } from "node:test"

import { availabilityOf } from "./availability.ts"

const v = (o: Record<string, unknown>) => o as any

test("no variants or unmanaged inventory is unknown, never in stock", () => {
  assert.equal(availabilityOf({ variants: [] }), "unknown")
  assert.equal(availabilityOf({ variants: undefined }), "unknown")
  assert.equal(
    availabilityOf({ variants: [v({ manage_inventory: false, allow_backorder: true })] }),
    "unknown"
  )
  assert.equal(
    availabilityOf({ variants: [v({ manage_inventory: true })] }),
    "unknown"
  )
})

test("stock is read from the quantity", () => {
  assert.equal(
    availabilityOf({ variants: [v({ manage_inventory: true, inventory_quantity: 3 })] }),
    "in_stock"
  )
  assert.equal(
    availabilityOf({ variants: [v({ manage_inventory: true, inventory_quantity: 0 })] }),
    "out_of_stock"
  )
})

test("backorder keeps a zero-quantity variant sellable", () => {
  assert.equal(
    availabilityOf({
      variants: [v({ manage_inventory: true, inventory_quantity: 0, allow_backorder: true })],
    }),
    "in_stock"
  )
})

test("one sellable variant is enough; an unreadable one blocks out_of_stock", () => {
  assert.equal(
    availabilityOf({
      variants: [
        v({ manage_inventory: true, inventory_quantity: 0 }),
        v({ manage_inventory: true, inventory_quantity: 2 }),
      ],
    }),
    "in_stock"
  )
  assert.equal(
    availabilityOf({
      variants: [
        v({ manage_inventory: true, inventory_quantity: 0 }),
        v({ manage_inventory: false }),
      ],
    }),
    "unknown"
  )
})
