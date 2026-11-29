"use client"

import { HttpTypes } from "@hanzo/commerce-types"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@hanzo/ui"
import Image from "next/image"
import { useEffect, useRef, useState } from "react"

import { step } from "./step"

type ImageGalleryProps = {
  title: string
  images: HttpTypes.StoreProductImage[]
}

const SIZES = "(max-width: 1024px) 100vw, 60vw"

const btn =
  "h-11 min-w-11 px-3 rounded-rounded bg-white text-ui-fg-base border border-ui-border-base " +
  "focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2"

/**
 * The product's own photography: a main image, a thumbnail strip, and a zoom
 * that is a real dialog (focus kept inside, Escape closes, arrow keys move,
 * `+`/`-` or the Zoom button magnify). With no images it says so.
 */
const ImageGallery = ({ title, images }: ImageGalleryProps) => {
  const shown = images.filter((i) => !!i.url)
  const [index, setIndex] = useState(0)
  const [open, setOpen] = useState(false)
  const [zoomed, setZoomed] = useState(false)
  const opener = useRef<HTMLButtonElement>(null)

  // A variant can change the set of images under us.
  useEffect(() => {
    if (index >= shown.length) setIndex(0)
  }, [shown.length, index])

  if (shown.length === 0) {
    return (
      <div
        className="flex aspect-[29/34] w-full items-center justify-center rounded-rounded bg-ui-bg-subtle text-ui-fg-subtle"
        data-testid="gallery-empty"
      >
        No photography for this product yet.
      </div>
    )
  }

  const current = shown[index] ?? shown[0]
  const go = (delta: number) => {
    setIndex((i) => step(i, delta, shown.length))
    setZoomed(false)
  }
  const close = () => {
    setOpen(false)
    setZoomed(false)
    opener.current?.focus()
  }

  return (
    <div className="flex flex-col gap-y-4" data-testid="product-gallery">
      <button
        ref={opener}
        type="button"
        onClick={() => setOpen(true)}
        aria-label={`Zoom image ${index + 1} of ${shown.length}`}
        className="relative aspect-[29/34] w-full cursor-zoom-in overflow-hidden rounded-rounded bg-ui-bg-subtle focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2"
        data-testid="gallery-main"
      >
        <Image
          src={current.url}
          alt={`${title}, image ${index + 1} of ${shown.length}`}
          fill
          priority
          sizes={SIZES}
          style={{ objectFit: "cover" }}
        />
      </button>

      {shown.length > 1 && (
        <ul
          className="grid grid-cols-5 gap-2 small:grid-cols-6"
          aria-label="Product images"
        >
          {shown.map((image, i) => (
            <li key={image.id}>
              <button
                type="button"
                onClick={() => setIndex(i)}
                aria-label={`Show image ${i + 1} of ${shown.length}`}
                aria-current={i === index}
                className={
                  "relative block aspect-square w-full overflow-hidden rounded-rounded bg-ui-bg-subtle border " +
                  "focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 " +
                  (i === index ? "border-ui-border-interactive" : "border-transparent")
                }
                data-testid="gallery-thumb"
              >
                <Image
                  src={image.url}
                  alt=""
                  fill
                  sizes="120px"
                  style={{ objectFit: "cover" }}
                />
              </button>
            </li>
          ))}
        </ul>
      )}

      <Dialog modal open={open} onOpenChange={(o) => !o && close()}>
        <DialogContent
          data-testid="gallery-zoom"
          showCloseButton={false}
          p={0}
          style={{
            position: "fixed",
            inset: 0,
            top: 0,
            left: 0,
            transform: "none",
            width: "100%",
            maxWidth: "100%",
            height: "100%",
            maxHeight: "100%",
            background: "rgba(0,0,0,0.92)",
          }}
        >
          <div
            className="flex h-full w-full flex-col"
            onKeyDown={(e) => {
              // Zoomed, the arrows belong to the scroll region: they pan.
              if (!zoomed && e.key === "ArrowRight") go(1)
              else if (!zoomed && e.key === "ArrowLeft") go(-1)
              else if (e.key === "+" || e.key === "=") setZoomed(true)
              else if (e.key === "-") setZoomed(false)
            }}
          >
            <div className="sr-only">
              <DialogTitle>{title}, image zoom</DialogTitle>
              <DialogDescription>
                Arrow keys change image. Press plus to magnify, then use the
                arrow keys to pan. Escape closes.
              </DialogDescription>
            </div>
            <div className="flex items-center justify-between gap-2 bg-black p-3">
              <span className="text-white" aria-live="polite">
                {index + 1} / {shown.length}
              </span>
              <div className="flex gap-2">
                {shown.length > 1 && (
                  <>
                    <button type="button" className={btn} onClick={() => go(-1)} aria-label="Previous image">
                      Prev
                    </button>
                    <button type="button" className={btn} onClick={() => go(1)} aria-label="Next image">
                      Next
                    </button>
                  </>
                )}
                <button
                  type="button"
                  className={btn}
                  aria-pressed={zoomed}
                  onClick={() => setZoomed((z) => !z)}
                  data-testid="gallery-zoom-toggle"
                >
                  Zoom
                </button>
                <button type="button" className={btn} onClick={close} aria-label="Close zoom">
                  Close
                </button>
              </div>
            </div>
            <div className="flex-1 overflow-auto" tabIndex={0} aria-label="Zoomed image, scrollable">
              {/* A plain img: the zoomed size is the image's own, not a box's. */}
              {/* eslint-disable-next-line @next/next/no-img-element */}
              <img
                src={current.url}
                alt={`${title}, image ${index + 1} of ${shown.length}`}
                onClick={() => setZoomed((z) => !z)}
                className={zoomed ? "max-w-none cursor-zoom-out" : "mx-auto max-h-full max-w-full cursor-zoom-in object-contain"}
                style={zoomed ? { width: "200%" } : undefined}
                data-testid="gallery-zoom-image"
              />
            </div>
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
}

export default ImageGallery
