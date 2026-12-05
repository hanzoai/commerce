import { test } from "node:test"
import assert from "node:assert/strict"

import { compact, matchVehicles } from "./chassis.ts"
import type { PickerVehicle } from "./picker.ts"

// Test fixture vehicles (invented makes), shaped like GET /v1/vehicle.
const sport: PickerVehicle = {
  id: "examplar.series-3.g80.saloon.sport.sport-bumper",
  make: "Examplar",
  model: "Series 3",
  generation: "G80",
  bodyStyle: "Saloon",
  trim: "Sport",
  bumperVariant: "Sport bumper",
  yearFrom: 2019,
}
const base: PickerVehicle = {
  id: "examplar.series-3.g80.saloon.base",
  make: "Examplar",
  model: "Series 3",
  generation: "G80",
  bodyStyle: "Saloon",
  trim: "Base",
  yearFrom: 2019,
  yearTo: 2022,
}
const f30: PickerVehicle = {
  id: "examplar.series-3.f30",
  make: "Examplar",
  model: "Series 3",
  generation: "F30",
  yearFrom: 2012,
  yearTo: 2019,
}
const mk7: PickerVehicle = {
  id: "sampleco.hatch.mk7",
  make: "Sampleco",
  model: "Hatch",
  generation: "MK7",
  yearFrom: 2013,
}
const all = [sport, base, f30, mk7]
const ids = (m: ReturnType<typeof matchVehicles>) => m.vehicles.map((v) => v.id)

test("compact ignores case, spacing, punctuation and accents", () => {
  assert.equal(compact("G-80"), "g80")
  assert.equal(compact(" Mk.7 "), "mk7")
  assert.equal(compact("Série 3"), "serie3")
})

test("a chassis code names every vehicle of that chassis, the rest is kept", () => {
  const m = matchVehicles("G80 front lip", all)
  assert.deepEqual(ids(m).sort(), [base.id, sport.id].sort())
  assert.equal(m.matched, "G80")
  assert.equal(m.rest, "front lip")
})

test("spelling variants of a chassis code are the same code", () => {
  for (const q of ["g80", "G-80", "g 80 diffuser", "mk 7", "MK.7"]) {
    assert.ok(matchVehicles(q, all).vehicles.length > 0, q)
  }
  assert.equal(matchVehicles("g 80 diffuser", all).rest, "diffuser")
})

test("version words rank the vehicles but never drop one, and stay in the search", () => {
  const m = matchVehicles("g80 sport splitter", all)
  assert.deepEqual(ids(m), [sport.id, base.id])
  assert.equal(m.matched, "g80")
  assert.equal(m.rest, "sport splitter")
  assert.deepEqual(ids(matchVehicles("Series 3 F30", all)), [f30.id])
  assert.equal(matchVehicles("examplar g80 lip", all).rest, "lip")
})

test("a model names its generations; a make or trim alone names nothing", () => {
  assert.equal(matchVehicles("series 3 intake", all).vehicles.length, 3)
  assert.equal(matchVehicles("series 3 intake", all).rest, "intake")
  assert.equal(matchVehicles("examplar", all).vehicles.length, 0)
  assert.equal(matchVehicles("sport", all).vehicles.length, 0)
})

test("no match leaves the search as typed", () => {
  assert.deepEqual(matchVehicles("  carbon mirror caps ", all), {
    vehicles: [],
    matched: "",
    rest: "carbon mirror caps",
  })
  assert.equal(matchVehicles("", all).vehicles.length, 0)
  assert.equal(matchVehicles("g80", []).vehicles.length, 0)
})

test("one-character keys never match", () => {
  const short: PickerVehicle = {
    id: "x.3.e",
    make: "X",
    model: "3",
    generation: "E",
    yearFrom: 2020,
  }
  assert.equal(matchVehicles("3 e", [short]).vehicles.length, 0)
})

test("the list is capped and ordered by label", () => {
  const many = Array.from({ length: 12 }, (_, i): PickerVehicle => ({
    id: `m.x.g80.t${i}`,
    make: "M",
    model: "X",
    generation: "G80",
    trim: `T${i}`,
    yearFrom: 2020,
  }))
  const m = matchVehicles("g80", many, 8)
  assert.equal(m.vehicles.length, 8)
  assert.equal(m.vehicles[0].trim, "T0")
  assert.equal(m.vehicles[2].trim, "T2")
})
