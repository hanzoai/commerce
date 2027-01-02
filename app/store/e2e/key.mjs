/**
 * The storefront's read key for this Cloud, in KEY_FILE (mode 600). A key the
 * Cloud no longer knows is minted anew by the shop's admin. Prints no key.
 */
import { chmodSync, existsSync, readFileSync, writeFileSync } from "node:fs"
import { staff } from "./admin.mjs"

const { CLOUD, BASE, KEY_FILE } = process.env
const held = existsSync(KEY_FILE) ? readFileSync(KEY_FILE, "utf8").trim() : ""
const known = held && (await fetch(`${CLOUD}/v1/commerce/store/pages`, { headers: { "x-publishable-api-key": held } })).ok
if (!known) {
  const as = await staff(CLOUD, "carbon/carbon-admin", { clientId: "carbon-admin", redirectUri: `${BASE}/auth/callback`, root: "/v1/iam" })
  // One key per name: a new name each time the held key is gone.
  const res = await as("/keys", { owner: "carbon", name: `storefront-${Date.now()}`, scope: "publish", type: "User", state: "Active" })
  if (!res.ok) throw new Error(`the storefront key was refused: ${res.status}`)
  writeFileSync(KEY_FILE, (await res.json()).accessKey, { mode: 0o600 })
  chmodSync(KEY_FILE, 0o600)
  console.log("publishable key issued to the shop's admin")
}
