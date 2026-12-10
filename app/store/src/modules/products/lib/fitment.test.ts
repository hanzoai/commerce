import { test } from "node:test"
import assert from "node:assert/strict"

import {
  evidenceLabels,
  optionLine,
  verdictFor,
  vehicleFits,
  yourFit,
  type FitRow,
} from "./fitment.ts"
import type { PickerVehicle } from "../../garage/picker.ts"

// Test fixtures (invented makes), shaped like GET /v1/fitment?productId=.
const g80: PickerVehicle = {
  id: "ex.s3.g80",
  make: "Examplar",
  model: "Series 3",
  generation: "G80",
  yearFrom: 2019,
}
const f30: PickerVehicle = {
  id: "ex.s3.f30",
  make: "Examplar",
  model: "Series 3",
  generation: "F30",
  yearFrom: 2012,
}
const r = (
  o: Partial<FitRow> & Pick<FitRow, "vehicleId" | "verdict">
): FitRow => ({
  id: `${o.variantId ?? "*"}:${o.vehicleId}`,
  productId: "p",
  evidence: [],
  ...o,
})
const rhd = { id: "rhd", title: "Right-hand drive" }
const lhd = { id: "lhd", title: "Left-hand drive" }

test("verdictFor: a variant's own row beats the product's; none is null (unknown)", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "verified" }),
    r({ vehicleId: g80.id, variantId: "lhd", verdict: "incompatible" }),
  ]
  assert.equal(verdictFor(rows, g80.id, "lhd")?.verdict, "incompatible")
  assert.equal(verdictFor(rows, g80.id, "rhd")?.verdict, "verified")
  assert.equal(verdictFor(rows, g80.id)?.verdict, "verified")
  assert.equal(verdictFor(rows, f30.id, "rhd"), null)
})

test("vehicleFits: a whole-product fit, and an exclusion naming only the option it concerns", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "verified" }),
    r({ vehicleId: g80.id, variantId: "lhd", verdict: "incompatible" }),
  ]
  const { fits, excluded } = vehicleFits(rows, [g80, f30], [rhd, lhd])
  assert.deepEqual(fits, [
    {
      vehicleId: g80.id,
      label: "Examplar Series 3 G80",
      view: { label: "Verified fit", tone: "fit" },
      options: "Right-hand drive",
    },
  ])
  assert.deepEqual(excluded, [
    {
      vehicleId: g80.id,
      label: "Examplar Series 3 G80",
      options: "Left-hand drive",
    },
  ])
})

test("vehicleFits: conditions ride with a conditional fit; unknown is listed nowhere", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "conditional", conditions: "LCI only" }),
    r({ vehicleId: f30.id, verdict: "unknown" }),
  ]
  const { fits, excluded } = vehicleFits(rows, [g80, f30], [rhd])
  assert.equal(fits.length, 1)
  assert.equal(fits[0].view.conditions, "LCI only")
  assert.equal(fits[0].options, undefined)
  assert.equal(excluded.length, 0)
})

test("vehicleFits: a car the vehicle list does not name is not shown", () => {
  const rows = [r({ vehicleId: "gone.car", verdict: "verified" })]
  assert.deepEqual(vehicleFits(rows, [g80], []), { fits: [], excluded: [] })
})

test("vehicleFits: a product with no variants is answered by its own row", () => {
  const { fits, excluded } = vehicleFits(
    [r({ vehicleId: f30.id, verdict: "incompatible" })],
    [f30],
    []
  )
  assert.equal(fits.length, 0)
  assert.deepEqual(excluded, [
    { vehicleId: f30.id, label: "Examplar Series 3 F30" },
  ])
})

test("evidenceLabels: verifying kinds only, once each", () => {
  const row = {
    evidence: [
      { kind: "test_fit_photo" },
      { kind: "test_fit_photo" },
      { kind: "internal_note" },
      { kind: "customer_report" },
      { kind: "oem_part_number_match" },
      { kind: "something_new" },
    ],
  }
  assert.deepEqual(evidenceLabels(row), [
    "Test-fit photos",
    "OEM part number match",
  ])
  assert.deepEqual(evidenceLabels(null), [])
})

test("vehicleFits: options that fit on different terms are listed apart", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "verified" }),
    r({
      vehicleId: g80.id,
      variantId: "lhd",
      verdict: "conditional",
      conditions: "LCI only",
    }),
  ]
  const { fits } = vehicleFits(rows, [g80], [rhd, lhd])
  assert.deepEqual(
    fits.map((f) => [f.view.label, f.view.conditions, f.options]),
    [
      ["Verified fit", undefined, "Right-hand drive"],
      ["Fits with conditions", "LCI only", "Left-hand drive"],
    ]
  )
})

test("yourFit: the chosen option's own row answers", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "verified" }),
    r({ vehicleId: g80.id, variantId: "lhd", verdict: "incompatible" }),
  ]
  const fit = yourFit(rows, g80.id, [rhd, lhd], "lhd")
  assert.equal(fit.kind, "one")
  assert.equal(fit.kind === "one" && fit.row?.verdict, "incompatible")
})

test("yourFit: with no option chosen, a product row every option overrides does not answer", () => {
  // The product row says verified; both options say conditional on their own.
  const rows = [
    r({
      vehicleId: g80.id,
      verdict: "verified",
      evidence: [{ kind: "supplier_spec" }],
    }),
    r({
      vehicleId: g80.id,
      variantId: "rhd",
      verdict: "conditional",
      conditions: "LCI only",
      evidence: [{ kind: "test_fit_photo" }, { kind: "supplier_spec" }],
    }),
    r({
      vehicleId: g80.id,
      variantId: "lhd",
      verdict: "conditional",
      conditions: "LCI only",
      evidence: [{ kind: "supplier_spec" }],
    }),
  ]
  const fit = yourFit(rows, g80.id, [rhd, lhd])
  assert.equal(fit.kind, "one")
  if (fit.kind !== "one") return
  assert.equal(fit.row?.verdict, "conditional")
  // Only what holds for every option is said.
  assert.deepEqual(fit.evidence, ["Manufacturer fitment specification"])
})

test("yourFit: options that differ are each named with their own verdict", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "verified" }),
    r({
      vehicleId: g80.id,
      variantId: "rhd",
      verdict: "conditional",
      conditions: "LCI only",
    }),
    r({ vehicleId: g80.id, variantId: "lhd", verdict: "incompatible" }),
  ]
  const fit = yourFit(rows, g80.id, [rhd, lhd, { id: "x", title: "Track" }])
  assert.equal(fit.kind, "options")
  if (fit.kind !== "options") return
  assert.deepEqual(fit.options.map(optionLine), [
    "Right-hand drive: fits with conditions (LCI only)",
    "Left-hand drive: does not fit",
    "Track: verified fit",
  ])
})

test("yourFit: an unknown row and no row are the same answer", () => {
  const rows = [r({ vehicleId: g80.id, variantId: "rhd", verdict: "unknown" })]
  const fit = yourFit(rows, g80.id, [rhd, lhd])
  assert.equal(fit.kind, "one")
  assert.equal(
    optionLine({ title: "Any", row: fit.kind === "one" ? fit.row : null }),
    "Any: fit not confirmed"
  )
})

test("an option with no title is named by its option values, never a made-up label", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "verified" }),
    r({ vehicleId: g80.id, variantId: "v2", verdict: "incompatible" }),
  ]
  const valued = [
    { id: "v1", title: "", options: [{ value: "Gloss" }, { value: "Left" }] },
    { id: "v2", title: null, options: [{ value: "Matte" }] },
  ]
  const fit = yourFit(rows, g80.id, valued)
  assert.ok(fit.kind === "options" && fit.options)
  assert.deepEqual(fit.kind === "options" && fit.options?.map(optionLine), [
    "Gloss / Left: verified fit",
    "Matte: does not fit",
  ])
  assert.equal(vehicleFits(rows, [g80], valued).excluded[0].options, "Matte")
})

test("options that cannot be named are not listed by a placeholder", () => {
  const rows = [
    r({ vehicleId: g80.id, verdict: "verified" }),
    r({ vehicleId: g80.id, variantId: "v2", verdict: "incompatible" }),
  ]
  const bare = [{ id: "v1" }, { id: "v2" }]
  const fit = yourFit(rows, g80.id, bare)
  assert.deepEqual(fit, { kind: "options", options: null })
  const { fits, excluded } = vehicleFits(rows, [g80], bare)
  assert.equal(fits[0].options, "some options only")
  assert.equal(excluded[0].options, "some options only")
  assert.ok(!JSON.stringify({ fits, excluded }).includes("Untitled"))
})
