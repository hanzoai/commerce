"use client"

import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { useSavedBuilds } from "./use-saved-builds"

/** The builds kept on this device, newest first. Renders nothing when there are none. */
export default function SavedBuilds({ current }: { current?: string }) {
  const { saved, forget } = useSavedBuilds()
  if (!saved.length) return null
  return (
    <section aria-labelledby="saved-builds-title" className="mt-12" data-testid="saved-builds">
      <h2 id="saved-builds-title" className="txt-xlarge-plus mb-1">
        Saved on this device
      </h2>
      <p className="txt-small text-ui-fg-subtle mb-4">
        Kept in this browser only. Clearing its data clears them.
      </p>
      <ul className="grid gap-2">
        {saved.map((s) => (
          <li
            key={s.query}
            className="flex flex-wrap items-center justify-between gap-2 border border-ui-border-base px-4 py-3"
            data-testid="saved-build"
          >
            <LocalizedClientLink
              href={`/garage/build${s.query}`}
              className="underline"
              aria-current={s.query === current ? "page" : undefined}
            >
              {s.title}
            </LocalizedClientLink>
            <button
              type="button"
              className="txt-small underline"
              onClick={() => forget(s.query)}
              data-testid="saved-build-forget"
            >
              Remove<span className="sr-only"> {s.title}</span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  )
}
