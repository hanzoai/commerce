/** The local stack's people, from ACCOUNTS: people["<org>/<name>"].{email,password}. */
import { readFileSync } from "node:fs"

export function person(id) {
  const found = JSON.parse(readFileSync(process.env.ACCOUNTS, "utf8")).people?.[id]
  if (!found?.password) throw new Error(`ACCOUNTS has no person ${id}`)
  return found
}
