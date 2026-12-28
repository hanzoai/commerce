import { test } from "node:test"
import assert from "node:assert/strict"
import {
  findVariant,
  hasChoice,
  initialSelection,
  isPurchasable,
  selectionFromVariantId,
  selectValue,
  valueState,
  type OptionLike,
  type VariantLike,
} from "./variant-selection.ts"

const options: OptionLike[] = [
  { id: "finish", values: [{ value: "Gloss" }, { value: "Matt" }] },
  { id: "size", values: [{ value: "S" }, { value: "L" }] },
]
const v = (
  id: string,
  finish: string,
  size: string,
  extra: Partial<VariantLike> = {}
): VariantLike => ({
  id,
  options: [
    { option_id: "finish", value: finish },
    { option_id: "size", value: size },
  ],
  manage_inventory: true,
  inventory_quantity: 3,
  ...extra,
})
// Matt/L does not exist; Matt/S is sold out.
const variants = [
  v("v_gs", "Gloss", "S"),
  v("v_gl", "Gloss", "L"),
  v("v_ms", "Matt", "S", { inventory_quantity: 0 }),
]

test("a complete selection names exactly its variant id", () => {
  assert.equal(findVariant(variants, options, { finish: "Gloss", size: "L" })?.id, "v_gl")
})

test("a partial selection names no variant", () => {
  assert.equal(findVariant(variants, options, { finish: "Gloss" }), undefined)
  assert.equal(findVariant(variants, options, {}), undefined)
})

test("a combination that does not exist names no variant", () => {
  assert.equal(findVariant(variants, options, { finish: "Matt", size: "L" }), undefined)
})

test("a single-variant product is preselected", () => {
  assert.deepEqual(initialSelection([variants[0]]), { finish: "Gloss", size: "S" })
  assert.deepEqual(initialSelection(variants), {})
})

test("v_id restores a selection and an unknown id restores nothing", () => {
  assert.deepEqual(selectionFromVariantId(variants, "v_gl"), { finish: "Gloss", size: "L" })
  assert.deepEqual(selectionFromVariantId(variants, "nope"), {})
  assert.deepEqual(selectionFromVariantId(variants, null), {})
})

test("purchasable follows the inventory fields the variant states", () => {
  assert.equal(isPurchasable(undefined), false)
  assert.equal(isPurchasable({ id: "a", manage_inventory: false }), true)
  assert.equal(isPurchasable({ id: "a", manage_inventory: true, allow_backorder: true, inventory_quantity: 0 }), true)
  assert.equal(isPurchasable({ id: "a", manage_inventory: true, inventory_quantity: 0 }), false)
  assert.equal(isPurchasable({ id: "a", manage_inventory: true }), false)
})

test("a value reports purchasable or sold out by the variants it lands on", () => {
  assert.equal(valueState(variants, { size: "S" }, "finish", "Gloss"), "purchasable")
  assert.equal(valueState(variants, { size: "S" }, "finish", "Matt"), "soldOut")
  assert.equal(valueState(variants, {}, "finish", "Matt"), "soldOut")
  // Matt/L does not exist, but Matt does: it reads by the variants that carry Matt.
  assert.equal(valueState(variants, { size: "L" }, "finish", "Matt"), "soldOut")
  assert.equal(valueState(variants, {}, "finish", "Chrome"), "unavailable")
})

test("choosing a value that keeps an existing variant changes nothing else", () => {
  const r = selectValue(variants, { finish: "Gloss", size: "S" }, "size", "L")
  assert.deepEqual(r, { selection: { finish: "Gloss", size: "L" }, changed: [] })
})

test("choosing a conflicting value moves to the nearest existing variant and says what changed", () => {
  // Gloss/L selected; Matt exists only as Matt/S.
  const r = selectValue(variants, { finish: "Gloss", size: "L" }, "finish", "Matt")
  assert.deepEqual(r.selection, { finish: "Matt", size: "S" })
  assert.deepEqual(r.changed, ["size"])
  assert.equal(findVariant(variants, options, r.selection)?.id, "v_ms")
})

test("an existing combination is kept even when it is sold out, so the shopper sees it", () => {
  const r = selectValue(variants, { finish: "Gloss", size: "S" }, "finish", "Matt")
  assert.equal(findVariant(variants, options, r.selection)?.id, "v_ms")
  assert.deepEqual(r.changed, [])
})

test("when the conflict has several candidates a purchasable one wins over a closer sold-out one", () => {
  const trim = (x: VariantLike): VariantLike => ({
    ...x,
    options: [...x.options!, { option_id: "trim", value: "Satin" }],
  })
  const three = [
    trim(v("p", "Gloss", "L", { inventory_quantity: 0 })), // keeps finish, sold out
    trim(v("q", "Matt", "L")), // keeps nothing, purchasable
  ]
  const r = selectValue(three, { finish: "Gloss", size: "S" }, "trim", "Satin")
  assert.equal(r.selection.finish, "Matt")
  assert.equal(r.selection.size, "L")
})

test("one variant is no choice, whatever its options; two are", () => {
  assert.equal(hasChoice([{ id: "standard", options: [] }]), false)
  assert.equal(hasChoice([]), false)
  assert.equal(hasChoice(undefined), false)
  assert.equal(hasChoice(variants), true)
})
