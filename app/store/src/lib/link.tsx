import React from "react"
import { internal, navigate } from "@lib/router"

export type LinkProps = Omit<React.AnchorHTMLAttributes<HTMLAnchorElement>, "href"> & {
  href: string
  replace?: boolean
  scroll?: boolean
  prefetch?: boolean
  passHref?: boolean
}

const Link = React.forwardRef<HTMLAnchorElement, LinkProps>(
  ({ href, replace = false, scroll = true, prefetch: _p, passHref: _ph, onClick, target, children, ...rest }, ref) => {
    const handleClick = (e: React.MouseEvent<HTMLAnchorElement>) => {
      onClick?.(e)
      if (
        e.defaultPrevented ||
        e.button !== 0 ||
        e.metaKey ||
        e.ctrlKey ||
        e.shiftKey ||
        e.altKey ||
        (target && target !== "_self") ||
        !internal(href)
      ) {
        return
      }
      e.preventDefault()
      navigate(href, replace ? "replace" : "push", scroll)
    }

    return (
      <a ref={ref} href={href} target={target} onClick={handleClick} {...rest}>
        {children}
      </a>
    )
  }
)

Link.displayName = "Link"

export default Link
