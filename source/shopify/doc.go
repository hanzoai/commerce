// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package shopify implements Hanzo for Shopify (/v1/commerce/source/shopify/*):
// App Bridge session JWT verification, managed-installation token exchange,
// HMAC-verified webhooks, Flow actions and triggers, web pixel activation, and
// Admin GraphQL 2026-10 sync.
//
// # The install
//
// This is what the app's configuration and a client's approval are defined
// from. Protected customer data access (name, email, address) is declared for
// the app as well.
//
// Scopes of a store that is only read (ingest_only):
//
//	read_products read_inventory read_orders read_fulfillments read_customers
//	read_discounts
//	read_all_orders, only for history older than 60 days; Shopify grants it
//	on request
//
// A checkout needs no scope: a cart is made without a token. Each write kind
// switched on adds:
//
//	products, prices  write_products
//	stock             write_inventory read_locations
//	fulfilment        read_merchant_managed_fulfillment_orders
//	                  write_merchant_managed_fulfillment_orders
//	refunds           write_orders read_locations
//	discounts         write_discounts
//	marketing         write_pixels read_customer_events write_marketing_events
//
// Webhook topics, subscribed for each store by the reconcile:
//
//	PRODUCTS_CREATE PRODUCTS_UPDATE PRODUCTS_DELETE
//	COLLECTIONS_CREATE COLLECTIONS_UPDATE COLLECTIONS_DELETE
//	INVENTORY_LEVELS_UPDATE
//	ORDERS_PAID ORDERS_UPDATED ORDERS_CANCELLED ORDERS_DELETE
//	REFUNDS_CREATE FULFILLMENTS_CREATE FULFILLMENTS_UPDATE
//	CUSTOMERS_CREATE CUSTOMERS_UPDATE CUSTOMERS_DELETE
//	CUSTOMERS_EMAIL_MARKETING_CONSENT_UPDATE
//	DISCOUNTS_CREATE DISCOUNTS_UPDATE DISCOUNTS_DELETE
//	APP_UNINSTALLED APP_SUBSCRIPTIONS_UPDATE BULK_OPERATIONS_FINISH
//
// and, named in the app's configuration because Shopify takes them nowhere
// else: customers/data_request customers/redact shop/redact.
//
// # What is not written to Shopify, by decision
//
//   - Orders. Shopify owns them. An order is cancelled in Shopify and the
//     cancellation arrives here; commerce cancels nothing there. A shipment and
//     a refund are recorded against an order that exists.
//   - Collections and product images: not written.
//   - Marketing consent: off until its mutation is checked against 2026-10.
//     It is read.
package shopify
