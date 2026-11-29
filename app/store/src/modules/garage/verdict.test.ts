import { test } from "node:test"
import assert from "node:assert/strict"

import { offered, verdictView, type EligibleRow } from "./verdict.ts"

const row = (verdict: string, o: Partial<EligibleRow> = {}): EligibleRow => ({
  id: `p:*:v:${verdict}`,
  productId: `p-${verdict}`,
  verdict,
  evidence: 1,
  ...o,
})

test("verified is a fit, conditional carries its conditions, unknown is not confirmed", () => {
  assert.deepEqual(verdictView({ verdict: "verified" }), { label: "Verified fit", tone: "fit" })
  assert.deepEqual(verdictView({ verdict: "conditional", conditions: " Needs the 2022+ bracket " }), {
    label: "Fits with conditions",
    tone: "conditional",
    conditions: "Needs the 2022+ bracket",
  })
  assert.deepEqual(verdictView({ verdict: "unknown" }), { label: "Fit not confirmed", tone: "unconfirmed" })
})

test("incompatible and unrecognised verdicts have no fit label at all", () => {
  assert.equal(verdictView({ verdict: "incompatible" }), null)
  assert.equal(verdictView({ verdict: "probably" }), null)
  assert.equal(verdictView({ verdict: "" }), null)
})

test("offered never includes an incompatible row, even if the server sent one", () => {
  const rows = [row("verified"), row("incompatible"), row("conditional", { conditions: "x" }), row("unknown")]
  assert.deepEqual(offered(rows, false).map((r) => r.verdict), ["verified", "conditional"])
  assert.deepEqual(offered(rows, true).map((r) => r.verdict), ["verified", "conditional", "unknown"])
})

test("a null item list (how Go serialises none) is empty", () => {
  assert.deepEqual(offered(null, true), [])
  assert.deepEqual(offered(undefined, false), [])
})
