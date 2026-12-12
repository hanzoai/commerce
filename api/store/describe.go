// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import "zap-proto.io/zip"

// init registers OpenAPI/MCP/CLI prose for the 12 storefront cart, payment,
// webhook, and order-tracking routes mounted via util/rest in Route/RouteCore.
// Because util/rest wraps untyped handlers inside an embedded module, cmd/zipdoc
// cannot lift their Go doc comments into downstream hosts automatically; filing
// them here via zip.Describe lets any host projecting the live router read them
// through zip.Prose without duplicating descriptions downstream.
func init() {
	zip.Describe("POST /v1/commerce/store/carts", zip.Doc{
		Description: "Create a storefront cart bound to the caller in the org's own namespace. " +
			"Generates an unguessable 128-bit cart id and binds ownership to the signed-in customer or, " +
			"for a guest, issues a 256-bit secret once in the X-Cart-Token response header and an " +
			"HttpOnly cart_token cookie (storing only its SHA-256). Accepts an optional region, currency, " +
			"email, addresses, promo codes, metadata, and initial line items (enforcing catalog stock " +
			"limits), answering 400 on invalid fields or 401 when no org is in context. Gated to " +
			"verified published storefronts or callers holding published, read-store, or admin scope.",
	})

	zip.Describe("GET /v1/commerce/store/carts/:cartid", zip.Doc{
		Description: "Fetch the caller's storefront cart with its line items, shipping, payment collection, and totals. " +
			"Scoped to the caller org's namespaced datastore and owner-checked against the signed-in " +
			"customer or X-Cart-Token / cart_token guest secret; unowned, foreign, or missing carts all " +
			"answer 404 so the id space cannot be probed.",
	})

	zip.Describe("POST /v1/commerce/store/carts/:cartid", zip.Doc{
		Description: "Update a storefront cart's region, email, addresses, promo codes, locale, sales channel, or metadata. " +
			"Only fields present in the body are changed (sending an empty promo_codes array clears " +
			"applied codes), totals are recalculated, and the updated cart is returned. Scoped to the " +
			"caller's own org and cart ownership (404 otherwise), and refuses completed carts with 409.",
	})

	zip.Describe("POST /v1/commerce/store/carts/:cartid/line-items", zip.Doc{
		Description: "Add a catalog variant or product to a storefront cart, or increment its existing line quantity. " +
			"Resolves the item against the org's published catalog, enforces stock availability and " +
			"per-line quantity limits, recalculates totals, and returns the updated cart. Owner-checked " +
			"in the org's namespace (404 otherwise) and refuses completed carts with 409.",
	})

	zip.Describe("POST /v1/commerce/store/carts/:cartid/line-items/:lineid", zip.Doc{
		Description: "Set the quantity or metadata of one line item in a storefront cart. " +
			"Quantity is absolute rather than a delta: zero removes the line item and its metadata, " +
			"while positive quantities are validated against live catalog stock (409 if insufficient) " +
			"and the per-line cap (400 if out of range). Owner-checked in the org's namespace (404 if " +
			"the cart or line is absent) and refuses completed carts with 409.",
	})

	zip.Describe("DELETE /v1/commerce/store/carts/:cartid/line-items/:lineid", zip.Doc{
		Description: "Remove a line item and its metadata from a storefront cart. " +
			"Recalculates cart totals and returns the deletion confirmation alongside the updated cart. " +
			"Owner-checked in the org's namespace (404 if the cart or line item is absent) and refuses " +
			"completed carts with 409.",
	})

	zip.Describe("POST /v1/commerce/store/carts/:cartid/shipping-methods", zip.Doc{
		Description: "Attach a shipping option to a storefront cart and recalculate totals. " +
			"Requires option_id in the body, validates the non-deleted shipping option inside the caller " +
			"org's namespace (404 if missing), stores the selected method on the cart, and returns the " +
			"updated cart. Owner-checked (404 otherwise) and refuses completed carts with 409.",
	})

	zip.Describe("POST /v1/commerce/store/carts/:cartid/complete", zip.Doc{
		Description: "Complete the owner's storefront cart into a paid order through the org's configured payment provider. " +
			"Re-quotes catalog prices and shipping, checks expected_total_cents when supplied (409 " +
			"price_changed on mismatch), holds stock (409 out_of_stock on shortage), and charges the " +
			"payment method or active session idempotently. Answers 403 unless the org has enabled " +
			"native checkout (test or live), 404 when the cart is missing or unowned, 402 on card " +
			"decline, and 502 if the provider outcome is unknown.",
	})

	zip.Describe("POST /v1/commerce/store/payment-collections", zip.Doc{
		Description: "Create or reuse the active payment collection for a storefront cart. " +
			"Requires cart_id in the body, verifies cart ownership inside the caller org's namespace " +
			"(404 otherwise), and refuses already-completed carts with 409. Idempotent: returns the " +
			"existing non-canceled, non-completed collection on the cart when present, otherwise creates " +
			"a new one in not_paid status.",
	})

	zip.Describe("POST /v1/commerce/store/payment-collections/:paycolid/payment-sessions", zip.Doc{
		Description: "Initialize a payment session on a storefront payment collection for the chosen provider. " +
			"Supports Stripe (creating a PaymentIntent and returning its id and client_secret) and the " +
			"system-default manual provider in non-live stores, rejecting empty carts, zero-total Stripe " +
			"carts, unconfigured providers, or unsupported provider_id values with 400 and upstream " +
			"Stripe failures with 502. Owner-checked through the owning cart in the org's namespace " +
			"(404 otherwise) and refuses completed carts with 409.",
	})

	zip.Describe("POST /v1/commerce/store/webhooks/stripe", zip.Doc{
		Description: "Receive a Stripe payment webhook for a storefront's native checkout and reconcile the order. " +
			"Resolves the owning org from the storefront host (404 if unknown), authenticates the raw " +
			"body with the org's Stripe-Signature webhook secret (400 on invalid signature, 503 if " +
			"payments are unconfigured), and applies payment.completed, payment.failed, or " +
			"payment.canceled events idempotently per event id. Returns 200 for ignored or duplicate " +
			"events and 500 if an effect fails so Stripe retries.",
	})

	zip.Describe("POST /v1/commerce/store/orders/:orderid/tracking", zip.Doc{
		Description: "Record shipment tracking details on a confirmed storefront order and email the customer once. " +
			"Requires an admin or store-write token inside the caller org's namespace, a non-empty " +
			"tracking_number (400 if missing), and a confirmed order (404 otherwise). Persists carrier, " +
			"tracking_number, and url on the order and dispatches the shipment email idempotently per " +
			"tracking number, returning 502 if mail delivery fails so the caller can retry.",
	})
}
