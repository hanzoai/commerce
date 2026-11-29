import assert from "node:assert/strict"
import { test } from "node:test"
import { singleFlight } from "./single-flight.ts"

test("a second click while the first is in flight does nothing", async () => {
  let calls = 0
  let release!: () => void
  const gate = new Promise<void>((r) => (release = r))
  const place = singleFlight(async () => {
    calls++
    await gate
    return "order"
  })

  const first = place()
  const second = place()
  release()
  await first
  await second
  assert.equal(calls, 1)
})

test("once the first has settled, the action can run again", async () => {
  let calls = 0
  const place = singleFlight(async () => {
    calls++
  })
  await place()
  await place()
  assert.equal(calls, 2)
})

test("a failure releases the lock so the person can retry", async () => {
  let calls = 0
  const place = singleFlight(async () => {
    calls++
    if (calls === 1) throw new Error("network")
  })
  await assert.rejects(place())
  await place()
  assert.equal(calls, 2)
})
