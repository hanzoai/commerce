# `source/` — Multi-Store Bidirectional Storefront Connectors

`source/` implements Hanzo Commerce's multi-store bidirectional sync engine (`1 Org : N Connected Stores`), mounted under `/v1/commerce/source/*`.

## Packages

| Package | Responsibility |
| --- | --- |
| `source/hub` | `StoreSource` registry keyed by `(org_id, source_id)`, AES-256-GCM HKDF-sealed per-source credentials, loop-free `SyncLedger` (`last_synced_hash` / `pending_outbound_hash`), master SKU cross-store inventory unification, and outbound sync queue |
| `source/shopify` | Server half of `hanzo/shopify`: App Home (`/app`), App Bridge HS256 JWT verification (`/session`, `/link`, `/pixel`), IAM link callback (`/callback`), HMAC-verified webhooks (`/webhook`, mandatory compliance topics returning `401` on bad HMAC), Flow action & trigger (`/flow`), and Admin GraphQL `2026-10` outbound driver |
| `source/woocommerce` | Server half of `hanzo/woocommerce`: per-shop secret connect (`/connect`), `Client::sign` HMAC-SHA256 ingest/sync/webhook (`/ingest`, `/sync`, `/webhook`), GDPR export & erase (`/export`, `/erase`, including `guest:<order_id>`), and bidirectional outbound push/pull (`/outbound`) |
| `source` | Composition bundle & REST observers (`ObserveCouponREST`, `SyncCanonicalProductByID`) |

## Ownership

A Shopify store that is read from sells on Shopify: see `source/hub/owner.go`.
Writes are off until the source's `writes` names them. `reconcile` imports the
store's history, later repairs what never arrived, then writes what is switched on.

## Endpoints

- `GET|POST /v1/commerce/source/sources`, `GET|PATCH|DELETE /v1/commerce/source/sources/:sourceid`, `POST /v1/commerce/source/sources/:sourceid/reconcile`
- `POST /v1/commerce/source/publish/:kind` (`product`, `coupon`, `inventory`, `fulfillment`, `refund`, `consent`, `campaign`)
- `GET /v1/commerce/source/shopify/app`, `POST /v1/commerce/source/shopify/{session,link,pixel,webhook,flow}`, `GET|POST /v1/commerce/source/shopify/callback`
- `POST /v1/commerce/source/woocommerce/{connect,ingest,sync,webhook,export,erase,outbound}`
