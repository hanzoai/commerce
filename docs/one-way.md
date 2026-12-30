# One way per purpose

| Purpose | The one way |
|---|---|
| Sign-in and accounts | Hanzo IAM. Commerce keeps a customer record keyed by the IAM subject. |
| Payment | Per store, ONE checkout, decided by the store's source: a Shopify-sourced store hands the basket to Shopify; nothing else may take money for it. |
| API | `/v1/commerce/...`, which is what Hanzo Cloud mounts (`api/store`, `api/resources`). |
| Credentials | Publishable key (public catalogue, own cart with its secret); IAM token (a shopper's own data, the store's staff). |

## Inventory

Lines are as counted before this branch. Cloud imports none of `api/checkout`,
`api/account`, `api/cart`, `api/order`.

| Second way | Where (lines) | Callers | Decision |
|---|---|---|---|
| Passwords, sign-up, reset, exists, login tokens | `api/account` (1133), `test/api/account` (605) | standalone `api/api.go` only | DELETE |
| Password grant for API tokens | `api/auth` (201), `test/api/auth` (441) | standalone only | DELETE |
| Secret key from a password | `api/accesstoken` (151) | standalone only | DELETE |
| Dead dashboard login stubs | `api/dashv2` (45) | none | DELETE |
| Charge, authorize, capture routes | `api/store/payment.go`, `api/order`, `api/checkout/handlers.go` | none in this repository. Generated SDKs list them; a comment in `cloud/apps/commerce/cart.go` names them | DELETE |
| Manual Payment (`pp_system_default`) | `api/store`, `app/store` | storefront | DELETE |
| Bitcoin payments and webhook | `thirdparty/bitcoin/{api,tasks}` (502), `api/checkout/bitcoin` (111) | standalone only | DELETE |
| Old identity host | `checkout/org_resolver.go`, `commerce.go`, `thirdparty/egress`, `k8s/configmap.yaml` | tokens issued under it stop working | DELETE (check no live session holds one) |
| Old email and password forms | `app/store` | | already removed |
| PayPal pay, confirm, cancel and IPN; the order core behind them (authorize, confirm, cancel, wire credit, ethereum lookup) | `api/checkout`, `thirdparty/paypal` | `@hanzo/checkout` and `build-v2` must move to the checkout-session entry point | DELETED |
| Hosted checkout sessions (Square) | `api/checkout/sessions.go` | the Shopify hand-off; `@hanzo/checkout`, `build-v2` | KEEP |
| Server-side charge from `payment_method_id` inside `complete` | `api/store/checkout.go` | tests only | BLOCKED: not done here; the storefront uses intents. CTO may order it removed with its tests rewritten. |
| Standalone `/v1/...` bundle beside `/v1/commerce/...` | `commerce.go` | Cloud mounts commerce only under `/v1/commerce` (`apps/commerce/use.go`, as of its 16 Nov checkout); the duplicates were standalone only | DELETED: one tree under `/v1/commerce`. Billing stays at `/v1/billing`, where Cloud serves it too and the admin UI calls it. |
| "Any token" route class | `middleware/accesstoken.go` | merchant integrations, Cloud | DELETED: a gate that names nothing is staff only. Listed below. |
| Second charging path | `checkout/retail` (its own `Authorize` and `Capture`, marks orders paid), `agentic/mpp` (its own Stripe charge) | `agentic/basket`, `acp`, `ucp`; `api/fulfillment` asks `retail.Owns`; Cloud mounts `agentic` and `checkout/retail` (main, 30 Dec) | ON THE DELETE LIST, not done: the protocols are built on it. |
| Legacy cart and order routes | `api/cart`, `api/order`, `cloud` cart ops | Cloud `/v1/commerce/cart` | BLOCKED: Cloud must move to `/store/carts`. |
| Mercury bank webhook (marked an order paid on any matching reference, whatever the amount: a defect) | `thirdparty/mercury` | the bank, only if pointed at a standalone commerce; no caller in this repository or Cloud, no deployment setting; whether any store takes wire transfers this way cannot be seen from the code | DELETED |
| ShipStation export and notify, gated by commerce passwords | `thirdparty/shipstation`, `middleware/basicauth.go` | none in our code, and none could sign in: there are no passwords | DELETED |
| Shared sign-in token rows | `/v1/commerce/c/token` | nothing writes them | DELETED |

Features that stay behind staff sign-in: gift cards, exchanges, quotes,
inventory, subscriptions, billing.

## What can mark an order paid

| Path | Where |
|---|---|
| Native checkout: the amount and currency the provider says it captured equal the order's | `api/store/checkout.go:454` (`confirmOrder`) |
| A Shopify order's paid state, for Shopify-sourced stores | `source/hub/engine_ops.go:201` |
| Retail core (Cloud `/v1/commerce/retail`, `agentic`), on the same check | `checkout/retail/state.go:126` |

Staff writes of an order record (`/v1/commerce/order`) keep the payment fields
the record already had, and the checkout state in its metadata. `billing` marks its own invoices paid, not orders.

## Before release

Confirm no live store has PayPal configured. It is a read of production, for the
operator.

The agent entry points (ACP, UCP) are intended and switched off in the declared
configurations. They check the seller host, price on the server and check grants,
but UCP also accepts other tokens without a grant: require signatures before ever
switching it on.

The generated SDKs live in other repositories and are not regenerated here: this
repository has no generator. `openapi.yaml` is written by hand and no longer
lists the removed routes. The removed addresses are in `docs/retired-routes.txt`.

## Stripe

Nothing here is deleted yet. "Cloud" is `hanzo.ai/cloud`, which imports
`api/billing`, `billing/*`, `payment/*`, `checkout` and `api/store`.

| Purpose | Where | Callers here | Callers outside | Recommendation |
|---|---|---|---|---|
| Storefront checkout | `api/store` (`checkout.go`, `held.go`, `storefront_payment.go`, `/v1/commerce/store/payment-collections`, `.../webhooks/stripe`), `app/store` checkout components; org `nativeCheckout`; secrets `orgs/<org>/stripe/*`; tests `api/store/*checkout*`, `held_test.go`, `finished_test.go` | the storefront | Cloud mounts `api/store`; any org with `nativeCheckout` set | DELETE-BLOCKED: Carbon on Shopify first, then confirm no org has `nativeCheckout` set |
| Billing, top-ups, subscriptions | `api/billing` (57 files), `billing/*`, `/v1/billing/{topup*,subscribe/card}` | the server | Cloud (40 imports of `api/billing`) | DELETE-BLOCKED: Cloud billing |
| Provider and routing layer | `payment/*`, `types/integration` | billing, checkout | Cloud (`payment/processor`, `payment/routing`) | DELETE-BLOCKED: Cloud |
| Billing webhooks | `/v1/commerce/webhooks/:provider` | `api/billing` | Stripe's configured endpoints | DELETE-BLOCKED with billing |
| Payouts and affiliates | `api/billing` payouts, `cron/payout`, `api/affiliate` | billing | Cloud | DELETE-BLOCKED with billing |
| Agent payment protocols and the retail core | `agentic/*`, `checkout/retail` | `api/fulfillment` | Cloud mounts both: `apps/commerce/retail.go` (`/v1/commerce/retail/*`, staff only to place, fulfil and refund) and `acp.go`, open to buyers' agents on hosts an operator names | DELETE-BLOCKED: CTO: is agent commerce a product? |

The terms-and-privacy precondition (`api/store/payable.go`) guards the native
checkout only: a Shopify store shows its own legal pages at Shopify's checkout.
It stays while any store pays natively and goes with that path.

## Routes whose class changed

Generated from the route table. Each of these admitted any credential of the
organisation, a member or a narrow read token included. Now they take the store's
staff (an admin, or a credential that may write the store); under `/v1/billing`,
a signed-in person for their own data.

- `/v1/billing`: GET/POST /accounts, POST /accounts/:id/members, DELETE/PATCH /accounts/:id/members/:memberId, GET/POST /alerts, DELETE/PATCH /alerts/:id, GET /alerts/authorize, POST /checkouts, GET/PATCH /checkouts/:id, POST /checkouts/:id/complete, GET /credit-balance, GET /credit-balance/breakdown, GET /credits, POST /crypto/deposit, GET /crypto/deposit/:id, GET /crypto/deposits, GET/POST /crypto/gateway, GET /crypto/gateway/:id, GET /crypto/options, POST /invoices/:id/agent-token, GET /invoices/:id/pdf, GET /me/balance, GET /methods, GET /methods/:id, GET /orders/:id, POST /paypal/order, GET /plans, GET /plans/:id, GET /quote, GET /recharge, POST /route, GET /settings, GET /status, POST /subscriptions/:id/agent-token, POST /topup/crypto, POST /topup/intent, GET /topup/intent/:id, POST /topup/intent/:id/cancel, POST /topup/token, GET /transactions, GET /wire, POST /withdraw
- `/v1/commerce/affiliate`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:affiliateid, GET /:affiliateid/connect, GET /:affiliateid/orders, GET /:affiliateid/referrals, GET /:affiliateid/referrers, GET /:affiliateid/transactions
- `/v1/commerce/apipermission`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:apipermissionid
- `/v1/commerce/applicationmethod`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:applicationmethodid
- `/v1/commerce/approval`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:approvalid
- `/v1/commerce/c`: GET/POST /token, DELETE/GET/PATCH/POST/PUT /token/:tokenid
- `/v1/commerce/campaignbudget`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:campaignbudgetid
- `/v1/commerce/claim`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:claimid, GET /:claimid/items
- `/v1/commerce/collection`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:collectionid
- `/v1/commerce/commerce`: POST /invite/redeem
- `/v1/commerce/company`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:companyid
- `/v1/commerce/contributor`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:contributorid, GET /:contributorid/attributions, GET /:contributorid/earnings, GET /by-login/:login, POST /register
- `/v1/commerce/coupon`: GET/PATCH/POST/PUT /:couponid
- `/v1/commerce/customergroup`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:customergroupid, GET /:customergroupid/members
- `/v1/commerce/customergroupmembership`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:customergroupmembershipid
- `/v1/commerce/disclosure`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:disclosureid
- `/v1/commerce/discount`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:discountid
- `/v1/commerce/draft-order`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:draftorderid, GET /:draftorderid/items
- `/v1/commerce/draft-order-item`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:draftorderitemid
- `/v1/commerce/employee`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:employeeid, GET /:employeeid/spending
- `/v1/commerce/exchange`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:exchangeid
- `/v1/commerce/fitment`: GET /:fitmentid
- `/v1/commerce/fulfillment`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:fulfillmentid, POST /:fulfillmentid/cancel, POST /:fulfillmentid/ship, POST /orders/:orderid/shipments
- `/v1/commerce/fulfillmentprovider`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:fulfillmentproviderid
- `/v1/commerce/fulfillmentset`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:fulfillmentsetid
- `/v1/commerce/geozone`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:geozoneid
- `/v1/commerce/gift-card`: GET /:giftcardid/balance, GET /:giftcardid/redemptions
- `/v1/commerce/inventoryitem`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:inventoryitemid
- `/v1/commerce/inventorylevel`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:inventorylevelid
- `/v1/commerce/movie`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:movieid
- `/v1/commerce/notification`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:notificationid
- `/v1/commerce/order`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:orderid
- `/v1/commerce/plans`: GET /
- `/v1/commerce/price`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:priceid
- `/v1/commerce/pricelist`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:pricelistid
- `/v1/commerce/pricepreference`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:pricepreferenceid
- `/v1/commerce/pricerule`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:priceruleid
- `/v1/commerce/priceset`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:pricesetid
- `/v1/commerce/pricing`: POST /calculate
- `/v1/commerce/product`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:productid
- `/v1/commerce/product-category`: GET/POST /, GET /:product-categoryid/children, DELETE/GET/PATCH/POST/PUT /:productcategoryid
- `/v1/commerce/product-option`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:productoptionid, GET /:productoptionid/values
- `/v1/commerce/product-option-value`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:productoptionvalueid
- `/v1/commerce/product-tag`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:producttagid
- `/v1/commerce/product-type`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:producttypeid
- `/v1/commerce/production`: GET /board, POST /orders/:orderid/jobs, GET /orders/:orderid/timeline
- `/v1/commerce/production-job`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:productionjobid, POST /:productionjobid/allocate, POST /:productionjobid/transition
- `/v1/commerce/promotion`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:promotionid, POST /evaluate
- `/v1/commerce/promotionrule`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:promotionruleid
- `/v1/commerce/publishableapikey`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:publishableapikeyid
- `/v1/commerce/quote`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:quoteid, GET /:quoteid/messages
- `/v1/commerce/quote-message`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:quotemessageid
- `/v1/commerce/referral`: POST /claim
- `/v1/commerce/referrer`: POST /, GET /:referrerid, GET /code/:code, GET /me
- `/v1/commerce/refund-reason`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:refundreasonid
- `/v1/commerce/region`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:regionid, GET /:regionid/countries
- `/v1/commerce/reservation`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:reservationid
- `/v1/commerce/return-reason`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:returnreasonid
- `/v1/commerce/review`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:reviewid
- `/v1/commerce/role`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:roleid
- `/v1/commerce/saleschannel`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:saleschannelid
- `/v1/commerce/servicezone`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:servicezoneid
- `/v1/commerce/shippingoption`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:shippingoptionid
- `/v1/commerce/shippingoptionrule`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:shippingoptionruleid
- `/v1/commerce/shippingprofile`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:shippingprofileid
- `/v1/commerce/site`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:siteid
- `/v1/commerce/source`: POST /publish/:kind, GET/POST /sources, DELETE/GET/PATCH /sources/:sourceid, POST /sources/:sourceid/reconcile, POST /woocommerce/connect
- `/v1/commerce/stocklocation`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:stocklocationid
- `/v1/commerce/store`: GET /access, GET /current
- `/v1/commerce/supply-source`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:supplysourceid
- `/v1/commerce/tax`: POST /calculate
- `/v1/commerce/taxprovider`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:taxproviderid
- `/v1/commerce/taxrate`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:taxrateid
- `/v1/commerce/taxraterule`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:taxrateruleid
- `/v1/commerce/taxregion`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:taxregionid
- `/v1/commerce/tokentransaction`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:tokentransactionid
- `/v1/commerce/variant`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:variantid
- `/v1/commerce/variantinventorylink`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:variantinventorylinkid
- `/v1/commerce/watchlist`: GET/POST /, DELETE/GET/PATCH/POST/PUT /:watchlistid
