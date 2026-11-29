"use client"

import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { isExternal, type BrandLink } from "@lib/brand"

/** One link spelling for configured nav: external hrefs stay as they are,
 *  internal ones keep the shopper's country prefix. */
const BrandLinkView = ({
  link,
  className,
  onClick,
  ...rest
}: {
  link: BrandLink
  className?: string
  onClick?: () => void
  [x: string]: any
}) =>
  isExternal(link.href) ? (
    <a
      href={link.href}
      className={className}
      onClick={onClick}
      target="_blank"
      rel="noreferrer"
      {...rest}
    >
      {link.label}
    </a>
  ) : (
    <LocalizedClientLink
      href={link.href}
      className={className}
      onClick={onClick}
      {...rest}
    >
      {link.label}
    </LocalizedClientLink>
  )

export default BrandLinkView
