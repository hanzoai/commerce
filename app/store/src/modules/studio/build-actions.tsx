"use client"

import { useState, useTransition } from "react"

import { addToCart } from "@lib/data/cart"
import { useRouter } from "@lib/router"
import { addEach, type CartItem } from "./add-each"
import { useSavedBuilds } from "./use-saved-builds"

const HOLDS = "Anyone with it sees the vehicle, the parts and the budget; it holds no name, email or account."

const button =
  "border border-ui-border-strong px-4 py-2 txt-compact-small-plus hover:bg-ui-bg-base-hover disabled:opacity-50 disabled:cursor-not-allowed focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2"

/**
 * What a person does with a build: put it in the cart, keep it on this device,
 * or copy its link. Each says what happened, including when it did not.
 */
export default function BuildActions({
  countryCode,
  query,
  title,
  items,
}: {
  countryCode: string
  /** The build's canonical query (`buildQuery`). */
  query: string
  title: string
  items: CartItem[]
}) {
  const router = useRouter()
  const { save, saved, persisted } = useSavedBuilds()
  const [pending, start] = useTransition()
  const [status, setStatus] = useState<{ text: string; failed?: true } | null>(null)
  const [shareUrl, setShareUrl] = useState<string | null>(null)
  const isSaved = saved.some((s) => s.query === query)

  // Parts already put in the cart by this build's earlier attempt (the
  // component is keyed by the build, so a changed build starts again).
  const [inCart, setInCart] = useState<string[]>([])
  const remaining = items.filter((i) => !inCart.includes(i.variantId))

  const addAll = () =>
    start(async () => {
      setStatus(null)
      const r = await addEach(items, inCart, (variantId) =>
        addToCart({ variantId, quantity: 1, countryCode })
      )
      setInCart(r.done)
      if (!r.failed) return router.push(`/${countryCode}/cart`)
      const inNames = items.filter((i) => r.done.includes(i.variantId)).map((i) => i.title)
      setStatus({
        failed: true,
        text:
          `${r.failed.title} could not be added to the cart.` +
          (inNames.length ? ` Already in your cart: ${inNames.join(", ")}.` : "") +
          " Try again to add the rest.",
      })
    })

  const share = async () => {
    const url = `${location.origin}${location.pathname}${query}`
    try {
      await navigator.clipboard.writeText(url)
      setShareUrl(null)
      setStatus({ text: `Link copied. ${HOLDS}` })
    } catch {
      setShareUrl(url)
      setStatus({ text: `Copy this link to share the build. ${HOLDS}` })
    }
  }

  return (
    <div className="grid gap-3" data-testid="build-actions">
      <div className="flex flex-wrap gap-2">
        <button
          type="button"
          className={`${button} bg-[var(--brand-accent)] text-[var(--brand-on-accent)] border-transparent hover:bg-[var(--brand-accent)] hover:opacity-90`}
          disabled={!remaining.length || pending}
          onClick={addAll}
          data-testid="build-add-to-cart"
        >
          {pending
            ? "Adding…"
            : `Add ${inCart.length ? "the other " : ""}${remaining.length} ${remaining.length === 1 ? "part" : "parts"} to cart`}
        </button>
        <button
          type="button"
          className={button}
          disabled={!items.length}
          onClick={() => {
            save(query, title)
            setStatus(null)
          }}
          data-testid="build-save"
        >
          {isSaved ? "Saved" : "Save build"}
        </button>
        <button type="button" className={button} onClick={share} data-testid="build-share">
          Copy link
        </button>
      </div>
      {isSaved && (
        <p className="txt-small text-ui-fg-subtle" data-testid="build-saved-note">
          {persisted
            ? "Saved on this device only. Nothing is sent to us."
            : "This browser would not keep it, so it is saved for this visit only."}
        </p>
      )}
      <div
        role={status?.failed ? "alert" : "status"}
        className={`txt-small ${status?.failed ? "border border-ui-border-strong p-3 font-semibold" : ""}`}
        data-testid="build-status"
        data-failed={status?.failed || undefined}
      >
        {status?.text}
      </div>
      {shareUrl && (
        <input
          readOnly
          value={shareUrl}
          aria-label="Build link"
          onFocus={(e) => e.currentTarget.select()}
          className="w-full border border-ui-border-base px-2 py-1 txt-small"
          data-testid="build-share-url"
        />
      )}
    </div>
  )
}
