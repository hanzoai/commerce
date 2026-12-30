import assert from "node:assert/strict"
import { test } from "node:test"
import { awaitOrder } from "./await-order.ts"

const answers = (...list: string[]) => async () => list.shift() ?? "pending"

test("reads until the order is there", async () => {
  assert.equal(await awaitOrder(answers("pending", "pending", "order"), { every: 0 }), "order")
})

test("gives up when the wait is up", async () => {
  let reads = 0
  const read = async () => (reads++, "pending" as const)
  assert.equal(await awaitOrder(read, { attempts: 3, every: 0 }), "pending")
  assert.equal(reads, 3)
})
