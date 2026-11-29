import { test } from "node:test"
import assert from "node:assert/strict"

import { choose, narrow, variantLabel, vehicleLabel, vehicleName, type PickerVehicle } from "./picker.ts"

const v = (o: Partial<PickerVehicle> & { id: string }): PickerVehicle => ({
  make: "Examplar",
  model: "Series 3",
  generation: "G80",
  yearFrom: 2020,
  ...o,
})

const NOW = 2026
const fleet: PickerVehicle[] = [
  v({ id: "a", trim: "Sport", bumperVariant: "Sport bumper", yearFrom: 2020 }),
  v({ id: "b", trim: "Base", yearFrom: 2020, yearTo: 2022 }),
  v({ id: "c", generation: "F30", yearFrom: 2012, yearTo: 2019 }),
  v({ id: "d", model: "Series 5", generation: "G60", yearFrom: 2023 }),
  v({ id: "e", make: "Sampleco", model: "Roadster", generation: "R1", yearFrom: 2018, yearTo: 2018 }),
]

test("with nothing chosen only the makes that exist are offered", () => {
  const n = narrow(fleet, {}, NOW)
  assert.deepEqual(n.makes, ["Examplar", "Sampleco"])
  assert.deepEqual(n.models, [])
  assert.deepEqual(n.generations, [])
  assert.deepEqual(n.years, [])
  assert.equal(n.vehicle, null)
})

test("each step offers only values a real vehicle of the earlier choices has", () => {
  const m = narrow(fleet, { make: "Examplar" }, NOW)
  assert.deepEqual(m.models, ["Series 3", "Series 5"])
  const g = narrow(fleet, { make: "Examplar", model: "Series 3" }, NOW)
  assert.deepEqual(g.generations, ["F30", "G80"])
  const other = narrow(fleet, { make: "Sampleco", model: "Roadster" }, NOW)
  assert.deepEqual(other.generations, ["R1"])
})

test("years are only those inside a vehicle's span; an open span runs to the current year", () => {
  const f30 = narrow(fleet, { make: "Examplar", model: "Series 3", generation: "F30" }, NOW)
  assert.deepEqual(f30.years, [2019, 2018, 2017, 2016, 2015, 2014, 2013, 2012])
  const g80 = narrow(fleet, { make: "Examplar", model: "Series 3", generation: "G80" }, NOW)
  assert.equal(g80.years[0], 2026)
  assert.equal(g80.years[g80.years.length - 1], 2020)
  assert.ok(!g80.years.includes(2027) && !g80.years.includes(2019))
})

test("the year narrows the variants to the vehicles that cover it", () => {
  const sel = { make: "Examplar", model: "Series 3", generation: "G80" }
  const in2021 = narrow(fleet, { ...sel, year: 2021 }, NOW)
  assert.deepEqual(in2021.variants.map((x) => x.id), ["b", "a"])
  assert.equal(in2021.vehicle, null, "two candidates: the visitor must pick one")
  const in2025 = narrow(fleet, { ...sel, year: 2025 }, NOW)
  assert.deepEqual(in2025.variants.map((x) => x.id), ["a"])
  assert.equal(in2025.vehicle?.id, "a", "one candidate pins the vehicle down")
})

test("a variant that is not among the candidates pins nothing", () => {
  const sel = { make: "Examplar", model: "Series 3", generation: "G80", year: 2025 }
  assert.equal(narrow(fleet, { ...sel, variant: "b" }, NOW).vehicle?.id, "a")
  const in2021 = { ...sel, year: 2021 }
  assert.equal(narrow(fleet, { ...in2021, variant: "b" }, NOW).vehicle?.id, "b")
  assert.equal(narrow(fleet, { ...in2021, variant: "zzz" }, NOW).vehicle, null)
})

test("changing an earlier step clears every later one", () => {
  const sel = { make: "Examplar", model: "Series 3", generation: "G80", year: 2021, variant: "b" }
  assert.deepEqual(choose(sel, "model", "Series 5"), { make: "Examplar", model: "Series 5" })
  assert.deepEqual(choose(sel, "make", "Sampleco"), { make: "Sampleco" })
  assert.deepEqual(choose(sel, "make", ""), {})
  assert.deepEqual(choose(sel, "year", 2022), {
    make: "Examplar", model: "Series 3", generation: "G80", year: 2022,
  })
})

test("no vehicles at all offers nothing, and nothing can be chosen", () => {
  const n = narrow([], {}, NOW)
  assert.deepEqual(n.makes, [])
  assert.equal(n.vehicle, null)
})

test("labels use only what the API holds", () => {
  assert.equal(variantLabel(v({ id: "x", trim: "Sport", bumperVariant: "Sport bumper" })), "Sport · Sport bumper")
  assert.equal(variantLabel(v({ id: "x" })), "Unspecified trim")
  assert.equal(vehicleName(v({ id: "x" })), "Examplar Series 3 G80")
})

test("a saved label names every part that tells two vehicles apart", () => {
  const sport = v({ id: "s", bodyStyle: "Saloon", trim: "Sport", bumperVariant: "Sport bumper", market: "EU" })
  const base = v({ id: "b", bodyStyle: "Saloon", trim: "Base", market: "EU" })
  assert.equal(vehicleLabel(sport), "Examplar Series 3 G80 Saloon Sport Sport bumper EU")
  assert.equal(vehicleLabel(base), "Examplar Series 3 G80 Saloon Base EU")
  assert.notEqual(vehicleLabel(sport), vehicleLabel(base))
  assert.equal(vehicleLabel(v({ id: "x" })), "Examplar Series 3 G80")
})
