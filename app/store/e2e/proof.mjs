/**
 * Proof by picture: with a directory, each thing the journey proves leaves a
 * screenshot and an index.json entry; a step with no screen leaves its status
 * line. Without one, nothing is taken.
 */
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"

export function shots(dir, viewport) {
  const entries = []
  let number = 0
  let feature = ""
  let page = null
  let first = 0
  if (dir) mkdirSync(dir, { recursive: true })

  async function shot(what, { full = false, result = "pass" } = {}) {
    if (!dir || !page) return
    const k = entries.length - first + 1
    const slug = feature.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "").slice(0, 48)
    const file = `${String(number).padStart(2, "0")}-${slug}-${k}-${viewport}.png`
    await page.waitForTimeout(700)
    await page.screenshot({ path: join(dir, file), fullPage: full })
    const url = (await page.evaluate("location.href")).split("?")[0]
    entries.push({ file, feature, viewport, result, what, url })
  }

  return {
    shot,
    watch: (p) => (page = p),
    begin(name) {
      number++
      feature = name
      first = entries.length
      page = null
    },
    async end(line) {
      const result = line.startsWith("PASS") ? "pass" : "fail"
      if (result === "fail") await shot(line, { result }).catch(() => {})
      for (const e of entries.slice(first)) e.result = result
      if (dir && entries.length === first) entries.push({ file: null, feature, viewport, result, what: line, url: null })
    },
    write() {
      if (!dir) return
      const index = join(dir, "index.json")
      const kept = existsSync(index) ? JSON.parse(readFileSync(index, "utf8")) : []
      for (const old of kept.filter((e) => e.viewport === viewport && e.file)) {
        if (!entries.some((e) => e.file === old.file)) rmSync(join(dir, old.file), { force: true })
      }
      writeFileSync(index, JSON.stringify([...kept.filter((e) => e.viewport !== viewport), ...entries], null, 2) + "\n")
    },
  }
}
