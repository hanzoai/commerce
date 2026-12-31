/**
 * The fitment data the storefront's vehicle features read, loaded through
 * commerce's own API as the shop's admin: a vehicle per chassis of BOOK (the
 * merchant's chassis book), and a fit for each published part whose title names
 * that chassis. Running it again adds nothing.
 *
 *   CLOUD BASE ACCOUNTS KEY_FILE BOOK   node e2e/fitment.mjs
 */
import { readFileSync } from "node:fs"
import { staff } from "./admin.mjs"

const { CLOUD, BASE = "http://127.0.0.1:9642", BOOK, KEY_FILE } = process.env
const as = await staff(CLOUD, "carbon/carbon-admin", { clientId: "carbon-admin", redirectUri: `${BASE}/auth/callback` })
const started = Date.now()
const MAKES = ["Alfa Romeo", "Aston Martin", "Land Rover", "Mercedes-AMG", "Mercedes-Benz"]

const cars = []
for (const entry of Object.values(JSON.parse(readFileSync(BOOK, "utf8")))) {
  const make = MAKES.find((m) => entry.car?.startsWith(`${m} `)) ?? entry.car?.split(" ")[0]
  const model = entry.car?.slice(make.length).trim()
  const from = entry.production?.start
  if (!model || !from) continue
  for (const generation of entry.chassis ?? []) {
    cars.push({ make, model, generation, yearFrom: from, ...(entry.production.end && { yearTo: entry.production.end }) })
  }
}

const refused = {}
let vehicles = 0
for (const car of cars) {
  const res = await as("/vehicle", car)
  if (res.status === 201 || res.status === 409) vehicles++
  else refused[res.status] = (refused[res.status] ?? 0) + 1
}
const listed = await (await as("/vehicle")).json()

const key = readFileSync(KEY_FILE, "utf8").trim()
const { products } = await (
  await fetch(`${CLOUD}/v1/commerce/store/products?limit=100`, { headers: { "x-publishable-api-key": key } })
).json()

let rows = 0
for (const part of products) {
  const named = part.title.match(/\(([^)]+)\)/)?.[1].split(/[\/ ,]+/) ?? []
  for (const car of listed.filter((v) => named.includes(v.generation) && part.title.startsWith(v.make))) {
    const res = await as("/fitment", {
      productId: part.id,
      vehicleId: car.id,
      verdict: "verified",
      evidence: [{ kind: "supplier_spec", source: "local test data: chassis named in the title" }],
    })
    if (res.status === 201 || res.status === 409) rows++
    else refused[res.status] = (refused[res.status] ?? 0) + 1
  }
}
const seconds = ((Date.now() - started) / 1000).toFixed(1)
console.log(`fitment: ${vehicles} vehicles of ${cars.length} from the book (${listed.length} in commerce), ${rows} fits for ${products.length} parts, ${seconds}s; refused ${JSON.stringify(refused)}`)
