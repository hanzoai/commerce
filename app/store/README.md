<p align="center">
  <a href="https://hanzo.ai">
    <img alt="Hanzo Commerce" src="https://hanzo.ai/logo.svg" width="200">
  </a>
</p>

<h1 align="center">
  Hanzo Commerce Storefront
</h1>

<p align="center">
A Next.js storefront powered by the Hanzo Commerce API at api.hanzo.ai/v1/commerce.</p>

### Prerequisites

To use the Hanzo Commerce Storefront, you need access to the Hanzo Commerce API.

The storefront connects to `https://api.hanzo.ai/v1/commerce` by default, or you can set `HANZO_COMMERCE_API_URL` to point to a local or custom backend.

# Overview

The Hanzo Commerce Storefront is built with:

- [Next.js](https://nextjs.org/)
- [Tailwind CSS](https://tailwindcss.com/)
- [Typescript](https://www.typescriptlang.org/)
- [Hanzo Commerce](https://hanzo.ai/)

Features include:

- Full ecommerce support:
  - Product Detail Page
  - Product Overview Page
  - Product Collections
  - Cart
  - Checkout with Stripe
  - User Accounts
  - Order Details
- Full Next.js 15 support:
  - App Router
  - Next fetching/caching
  - Server Components
  - Server Actions
  - Streaming
  - Static Pre-Rendering

# Quickstart

### Setting up the environment variables

Navigate into your projects directory and get your environment variables ready:

```shell
mv .env.template .env.local
```

### Install dependencies

Install from `app/` with pnpm, the workspace's one package manager.

```shell
pnpm install
```

### Start developing

You are now ready to start up your project.

```shell
pnpm dev
```

### Open the code and start customizing

Your site is now running at http://localhost:8000!

# Payment integrations

By default this starter supports the following payment integrations

- [Stripe](https://stripe.com/)

To enable the integrations you need to add the following to your `.env.local` file:

```shell
NEXT_PUBLIC_STRIPE_KEY=<your-stripe-public-key>
```

# Resources

## Learn more about Hanzo Commerce

- [Website](https://hanzo.ai/)
- [GitHub](https://github.com/hanzoai)

## Learn more about Next.js

- [Website](https://nextjs.org/)
- [GitHub](https://github.com/vercel/next.js)
- [Documentation](https://nextjs.org/docs)

# Shopper sign-in

Shoppers sign in with Hanzo IAM (authorization code with PKCE). The storefront keeps no password.

| Variable | Meaning |
|---|---|
| `STORE_IAM_CLIENT_ID` | The shop's IAM application, `<org>-store`. Unset: no sign-in and no account entry. |
| `STORE_IAM_URL` | IAM issuer, default `https://hanzo.ai`. |

The application is a public client (grant `authorization_code`, PKCE S256, sign-up on) with redirect URI `<origin>/auth/callback` and post-logout redirect URI `<origin>/` for each origin the shop is served from. A standalone commerce (not behind cloud) also lists the client id in `IAM_ACCEPTED_AUDIENCES`.

# Search identity and sitemap

A storefront that fronts a shop whose canonical site lives elsewhere configures that site, and never competes with it (`src/lib/seo.ts`):

| Variable | Meaning |
|---|---|
| `STORE_INDEXABLE` | `true` once the shop is live. Unset (the default): `robots.txt` disallows everything, every page is `noindex`, no sitemap. The shipped `robots.txt` is closed; an open one and the sitemap are written only by a build with this set. |
| `STORE_SITE_URL` | Origin this deployment is served from. Required to write `sitemap.xml` and `robots.txt`. |
| `STORE_CANONICAL_ORIGIN` | Origin of the canonical shop. Unset: this site is canonical to itself. |
| `STORE_CANONICAL_ROUTES` | JSON `[{"from":"/collections/:handle","to":"/collections/:handle"}]`: pages that also exist there (country prefix removed). |
| `STORE_CANONICAL_PRODUCT_KEY` | Product metadata key holding the product's canonical URL. A product without it is `noindex`. |

**A shop that is already live needs `STORE_INDEXABLE=true` before this build is published, or it disappears from search.** Set it in both places: for the build (which opens the page, `robots.txt` and the sitemap) and for the server (`SPA_STORE_INDEXABLE`). Only the exact value `true` opens a shop; every shop's environment file states it, `true` or `false`.

With a canonical origin, a page with a counterpart carries `rel=canonical` to it; every other page, and cart, checkout, account and order always, carries `noindex, follow`. `pnpm build` then runs `scripts/seo.mjs`, which reads the live catalogue and writes `dist/sitemap.xml` and `dist/robots.txt`, listing only pages that carry a canonical. An unreadable catalogue fails the build. The hero takes an optional one-line `promise` under its button (`STORE_BRAND_HERO`).
