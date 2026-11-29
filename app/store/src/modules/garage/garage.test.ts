import { test } from "node:test"
import assert from "node:assert/strict"

import {
  MAX_COOKIE_CHARS,
  MAX_VEHICLES,
  activeEntry,
  addVehicle,
  emptyGarage,
  parseGarage,
  readGarage,
  removeVehicle,
  serializeGarage,
  setActive,
  writeGarage,
  type CookieJar,
  type GarageEntry,
} from "./garage.ts"

const e = (id: string, year = 2022): GarageEntry => ({ id, label: `Car ${id}`, year })

const memoryJar = (initial = ""): CookieJar & { value: string | null } => {
  const jar = {
    value: initial as string | null,
    read: () => jar.value ?? "",
    write: (v: string | null) => {
      jar.value = v
    },
  }
  return jar
}

test("adding a vehicle makes it active; several can be kept", () => {
  let g = addVehicle(emptyGarage(), e("a"))
  g = addVehicle(g, e("b"))
  assert.deepEqual(g.vehicles.map((v) => v.id), ["a", "b"])
  assert.equal(activeEntry(g)?.id, "b")
  g = setActive(g, "a")
  assert.equal(activeEntry(g)?.id, "a")
})

test("adding the same vehicle again updates it instead of duplicating it", () => {
  let g = addVehicle(emptyGarage(), e("a", 2020))
  g = addVehicle(g, e("a", 2024))
  assert.equal(g.vehicles.length, 1)
  assert.equal(g.vehicles[0].year, 2024)
})

test("setActive of a vehicle not in the garage changes nothing", () => {
  const g = addVehicle(emptyGarage(), e("a"))
  assert.deepEqual(setActive(g, "nope"), g)
})

test("removing the active vehicle falls back to the newest left, then to none", () => {
  let g = addVehicle(addVehicle(emptyGarage(), e("a")), e("b"))
  g = removeVehicle(g, "b")
  assert.equal(g.active, "a")
  g = removeVehicle(g, "a")
  assert.deepEqual(g, emptyGarage())
})

test("removing an inactive vehicle keeps the active one", () => {
  let g = addVehicle(addVehicle(emptyGarage(), e("a")), e("b"))
  g = removeVehicle(g, "a")
  assert.equal(g.active, "b")
})

test("the garage is capped; the oldest goes first", () => {
  let g = emptyGarage()
  for (let i = 0; i < MAX_VEHICLES + 2; i++) g = addVehicle(g, e(`v${i}`))
  assert.equal(g.vehicles.length, MAX_VEHICLES)
  assert.equal(g.vehicles[0].id, "v2")
})

test("a garage round-trips through the cookie jar", () => {
  const jar = memoryJar()
  const g = addVehicle(addVehicle(emptyGarage(), e("a")), e("b"))
  assert.equal(writeGarage(jar, g), true)
  assert.deepEqual(readGarage(jar), g)
})

test("an emptied garage clears the cookie", () => {
  const jar = memoryJar("something")
  writeGarage(jar, emptyGarage())
  assert.equal(jar.value, null)
})

test("storage that throws on write is reported, never thrown", () => {
  const jar: CookieJar = {
    read: () => "",
    write: () => {
      throw new Error("SecurityError")
    },
  }
  assert.equal(writeGarage(jar, addVehicle(emptyGarage(), e("a"))), false)
})

test("storage that throws on read is an empty garage", () => {
  const jar: CookieJar = {
    read: () => {
      throw new Error("SecurityError")
    },
    write: () => {},
  }
  assert.deepEqual(readGarage(jar), emptyGarage())
})

test("a malformed cookie is an empty garage, not a crash", () => {
  for (const raw of ["", "not json", "%E0%A4%A", "null", "[]", '{"vehicles":"x"}']) {
    assert.deepEqual(parseGarage(raw), emptyGarage(), raw)
  }
})

test("malformed entries are dropped and the rest kept", () => {
  const raw = JSON.stringify({
    vehicles: [e("a"), { id: "", label: "x", year: 1 }, { id: "b", label: 3, year: 2 }, e("a"), e("c")],
    active: "gone",
  })
  const g = parseGarage(raw)
  assert.deepEqual(g.vehicles.map((v) => v.id), ["a", "c"])
  assert.equal(g.active, "c", "an active id nobody holds falls back to the newest")
})

test("the server's already-decoded cookie value parses the same as the encoded one", () => {
  const g = addVehicle(emptyGarage(), e("a"))
  assert.deepEqual(parseGarage(serializeGarage(g)), g)
  assert.deepEqual(parseGarage(decodeURIComponent(serializeGarage(g))), g)
})

test("the serialised garage stays well under a browser's cookie limit; the oldest go first", () => {
  const long = "x".repeat(400)
  let g = emptyGarage()
  for (let i = 0; i < MAX_VEHICLES; i++) g = addVehicle(g, { id: `v${i}.${long}`, label: `é${long}`, year: 2020 })
  assert.ok(serializeGarage(g).length <= MAX_COOKIE_CHARS, String(serializeGarage(g).length))
  assert.ok(MAX_COOKIE_CHARS < 3600)
  assert.ok(g.vehicles.length < MAX_VEHICLES)
  assert.equal(g.vehicles[g.vehicles.length - 1].id.startsWith(`v${MAX_VEHICLES - 1}.`), true, "newest kept")
  assert.equal(g.active, g.vehicles[g.vehicles.length - 1].id)
})

test("a write the browser silently ignored is reported as not kept", () => {
  const ignoring: CookieJar = { read: () => "", write: () => {} }
  assert.equal(writeGarage(ignoring, addVehicle(emptyGarage(), e("a"))), false)
})

test("a write that did stick is reported as kept, and so is clearing", () => {
  const jar = memoryJar()
  assert.equal(writeGarage(jar, addVehicle(emptyGarage(), e("a"))), true)
  assert.equal(writeGarage(jar, emptyGarage()), true)
})
