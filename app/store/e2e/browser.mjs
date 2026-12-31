/**
 * Real Chrome over CDP, through @hanzo/browser: a visitor is a browser context
 * of its own, so no two share cookies or storage. The few waits the journey
 * needs that the SDK's page does not have are here.
 */
import { CdpConnection, launchChrome, Page } from "@hanzo/browser"
import { existsSync } from "node:fs"

export const PATIENCE = { timeout: 45_000 }

const BETA = "/Applications/Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta"

export async function launch() {
  const chrome = await launchChrome({
    headless: true,
    executablePath: process.env.CHROME_BIN || (existsSync(BETA) ? BETA : undefined),
  })
  const cdp = chrome.connection
  return {
    close: chrome.close,
    async visitor(size) {
      const { browserContextId } = await cdp.send("Target.createBrowserContext")
      const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank", browserContextId })
      const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true })
      await cdp.send("Page.enable", {}, sessionId)
      const page = new Page(cdp, sessionId)
      await page.setViewportSize(size)
      return {
        page,
        sessionId,
        cdp,
        close: () => cdp.send("Target.disposeBrowserContext", { browserContextId }),
      }
    },
  }
}

/** A real key, so focus moves and buttons activate as they do for a person. */
export async function key({ cdp, sessionId }, name) {
  const code = { Tab: 9, Enter: 13, Escape: 27, ArrowUp: 38, ArrowDown: 40 }[name]
  const event = { key: name, code: name, windowsVirtualKeyCode: code, ...(name === "Enter" && { text: "\r" }) }
  await cdp.send("Input.dispatchKeyEvent", { type: "keyDown", ...event }, sessionId)
  await cdp.send("Input.dispatchKeyEvent", { type: "keyUp", ...event }, sessionId)
}

/** Poll until read answers something true. */
export async function until(read, what, { timeout } = PATIENCE) {
  const end = Date.now() + timeout
  for (;;) {
    const got = await read().catch(() => false)
    if (got) return got
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`)
    await new Promise((r) => setTimeout(r, 100))
  }
}

export const at = (page, test) => until(async () => test(await page.evaluate("location.href")), "the address")

/** The text of the framed document whose address holds `part`. */
export async function framed({ cdp, sessionId }, part) {
  return until(async () => {
    const { frameTree } = await cdp.send("Page.getFrameTree", {}, sessionId)
    const child = frameTree.childFrames?.find((f) => f.frame.url.includes(part))
    if (!child) return false
    const { executionContextId } = await cdp.send("Page.createIsolatedWorld", { frameId: child.frame.id }, sessionId)
    const read = await cdp.send(
      "Runtime.evaluate",
      { expression: "document.body.innerText", contextId: executionContextId, returnByValue: true },
      sessionId
    )
    return read.result.value?.trim()
  }, `the frame ${part}`)
}
