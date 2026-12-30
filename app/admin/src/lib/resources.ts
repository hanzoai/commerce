/**
 * The admin's resource catalog — DATA, and only data.
 *
 * Every merchant and payments surface is the same thing: a `/v1/commerce/<kind>`
 * or `/v1/billing/<kind>` list rendered by the ONE shared `CommerceResource` from
 * `@hanzo/ui/product`. Adding a surface means adding a row here — the sidebar,
 * the ⌘K palette, and static route generation all read this list.
 *
 * Deliberately free of any component import: `generateStaticParams` runs this
 * module in Node at build time.
 */

/** Any row the API returns — resources are described by columns, not by types. */
export type Row = Record<string, unknown>

import type { Join } from './fulfil'

/** How a cell reads: emphasised first column, muted text, date, money (minor units), count, status tag, or flag. */
export type ColumnSpec = {
  key: string
  header: string
  as: 'name' | 'text' | 'date' | 'money' | 'num' | 'status' | 'flag'
  /** `flag` only — the status shown when the value is truthy / falsy. */
  on?: string
  off?: string
}

/** A row action the list offers beside its columns: inventory adjust, fulfilment ship/cancel, or a vehicle's fitment review. */
export type RowAction = 'adjust' | 'fulfil' | 'fitment'

/** What a row action needs from its list: the active org, and a way to have the list read again. */
export type Ctx = { org: string | null; onChanged: () => void }

export type Resource = {
  /** URL slug AND the sidebar key. */
  slug: string
  /** Backend noun (`/v1/commerce/<kind>`) or explicit `/v1/...` path. */
  kind: string
  label: string
  subtitle: string
  /** Honest empty copy for an org that has none of these yet. */
  empty: string
  columns: ColumnSpec[]
  /** Optional: an action column, and a name join (`join`) read from a second list. */
  act?: RowAction
  join?: Join
}

export const RESOURCES: Resource[] = [
  {
    slug: 'payments',
    kind: '/v1/billing/transactions',
    label: 'Payments',
    subtitle: 'Incoming payments, top-ups, charges, and wallet transactions for this organization',
    empty: 'No payments or transactions recorded for this organization yet.',
    columns: [
      { key: 'id', header: 'Transaction', as: 'name' },
      { key: 'type', header: 'Type', as: 'status' },
      { key: 'description', header: 'Description', as: 'text' },
      { key: 'amount', header: 'Amount', as: 'money' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'createdAt', header: 'Date', as: 'date' },
    ],
  },
  {
    slug: 'ledger',
    kind: '/v1/billing/ledger',
    label: 'Ledger',
    subtitle: 'Deposits, holds, and metered usage postings across the last 90 days',
    empty: 'No ledger entries in the last 90 days.',
    columns: [
      { key: 'id', header: 'Entry', as: 'name' },
      { key: 'account', header: 'Account', as: 'text' },
      { key: 'description', header: 'Description', as: 'text' },
      { key: 'cents', header: 'Amount', as: 'money' },
      { key: 'date', header: 'Date', as: 'date' },
    ],
  },
  {
    slug: 'orders',
    kind: 'order',
    label: 'Orders',
    subtitle: 'Customer storefront orders and checkout revenue for this organization',
    empty: 'No orders yet.',
    columns: [
      { key: 'number', header: 'Order', as: 'name' },
      { key: 'email', header: 'Customer', as: 'text' },
      { key: 'total', header: 'Total', as: 'money' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'paymentStatus', header: 'Payment', as: 'status' },
      { key: 'test', header: 'Mode', as: 'flag', on: 'test', off: 'live' },
      { key: 'createdAt', header: 'Date', as: 'date' },
    ],
  },
  {
    slug: 'subscriptions',
    kind: '/v1/billing/subscriptions',
    label: 'Subscriptions',
    subtitle: 'Active and historical recurring plans and MRR for this organization',
    empty: 'No subscriptions yet.',
    columns: [
      { key: 'planName', header: 'Plan', as: 'name' },
      { key: 'userId', header: 'Account', as: 'text' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'mrrCents', header: 'MRR', as: 'money' },
      { key: 'providerType', header: 'Processor', as: 'text' },
      { key: 'currentPeriodEnd', header: 'Renews', as: 'date' },
    ],
  },
  {
    slug: 'invoices',
    kind: '/v1/billing/invoices',
    label: 'Invoices',
    subtitle: 'Issued, paid, and open invoices for this organization',
    empty: 'No invoices yet.',
    columns: [
      { key: 'number', header: 'Invoice', as: 'name' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'amountCents', header: 'Amount', as: 'money' },
      { key: 'currency', header: 'Currency', as: 'text' },
      { key: 'createdAt', header: 'Date', as: 'date' },
    ],
  },
  {
    slug: 'payouts',
    kind: '/v1/billing/payouts',
    label: 'Payouts',
    subtitle: 'Outbound disbursements and settlement transfers',
    empty: 'No payouts yet.',
    columns: [
      { key: 'id', header: 'Payout', as: 'name' },
      { key: 'destination', header: 'Destination', as: 'text' },
      { key: 'amountCents', header: 'Amount', as: 'money' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'createdAt', header: 'Date', as: 'date' },
    ],
  },
  {
    slug: 'carts',
    kind: 'cart',
    label: 'Carts',
    subtitle: 'Active and abandoned shopper baskets for this organization',
    empty: 'No active or abandoned carts.',
    columns: [
      { key: 'id', header: 'Cart', as: 'name' },
      { key: 'email', header: 'Shopper', as: 'text' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'itemCount', header: 'Items', as: 'num' },
      { key: 'totalCents', header: 'Total', as: 'money' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
  {
    slug: 'stores',
    kind: 'store',
    label: 'Stores',
    subtitle: 'Storefronts configured in this organization',
    empty: 'No stores configured yet.',
    columns: [
      { key: 'name', header: 'Name', as: 'name' },
      { key: 'slug', header: 'Slug', as: 'text' },
      { key: 'domain', header: 'Domain', as: 'text' },
      { key: 'currency', header: 'Currency', as: 'text' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
  {
    slug: 'products',
    kind: 'product',
    label: 'Products',
    subtitle: 'Manage your product catalog',
    empty: 'No products yet — create one to start selling.',
    columns: [
      { key: 'name', header: 'Name', as: 'name' },
      { key: 'slug', header: 'Slug', as: 'text' },
      { key: 'price', header: 'Price', as: 'money' },
      { key: 'inventory', header: 'Inventory', as: 'num' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
  {
    slug: 'vehicles',
    kind: 'vehicle',
    label: 'Fitment',
    subtitle: 'The vehicles your parts are checked against. Review a vehicle to see each verdict, the evidence behind it and its history.',
    empty: 'No vehicles recorded yet. Fitment is reviewed per vehicle, so it starts once a vehicle is added.',
    columns: [
      { key: 'label', header: 'Vehicle', as: 'name' },
      { key: 'market', header: 'Market', as: 'text' },
    ],
    act: 'fitment',
  },
  {
    slug: 'collections',
    kind: 'collection',
    label: 'Collections',
    subtitle: 'Organize products into collections',
    empty: 'No collections yet.',
    columns: [
      { key: 'name', header: 'Name', as: 'name' },
      { key: 'slug', header: 'Slug', as: 'text' },
      { key: 'published', header: 'State', as: 'flag', on: 'live', off: 'draft' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
  {
    slug: 'discounts',
    kind: 'discount',
    label: 'Discounts',
    subtitle: 'Discount codes and promotional rules',
    empty: 'No discounts yet.',
    columns: [
      { key: 'name', header: 'Name', as: 'name' },
      { key: 'code', header: 'Code', as: 'text' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
  {
    slug: 'returns',
    kind: 'return',
    label: 'Returns',
    subtitle: 'Order returns and refund authorizations',
    empty: 'No returns.',
    columns: [
      { key: 'id', header: 'Return', as: 'name' },
      { key: 'orderId', header: 'Order', as: 'text' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
  {
    slug: 'credits',
    kind: '/v1/billing/credits',
    label: 'Credits',
    subtitle: 'Credit grants, expirations, and promotional balances',
    empty: 'No credit grants yet.',
    columns: [
      { key: 'id', header: 'Grant', as: 'name' },
      { key: 'name', header: 'Name', as: 'text' },
      { key: 'amountCents', header: 'Amount', as: 'money' },
      { key: 'remainingCents', header: 'Remaining', as: 'money' },
      { key: 'expiresAt', header: 'Expires', as: 'date' },
    ],
  },
  {
    slug: 'usage',
    kind: '/v1/billing/usage',
    label: 'Usage',
    subtitle: 'Metered billable events attributed by product and model',
    empty: 'No metered usage recorded.',
    columns: [
      { key: 'transactionId', header: 'Event', as: 'name' },
      { key: 'description', header: 'Product', as: 'text' },
      { key: 'decimal', header: 'Quantity', as: 'text' },
      { key: 'amountCents', header: 'Amount', as: 'money' },
      { key: 'createdAt', header: 'Date', as: 'date' },
    ],
  },
  {
    slug: 'investor',
    kind: '/v1/admin/payments',
    label: 'Investor Dashboard',
    subtitle: 'Reconciled business metrics: MRR, ARR, paid invoices, top-ups, active subscriptions (SuperAdmin only)',
    empty: 'No investor data available.',
    columns: [],
  },
  {
    slug: 'sales-channels',
    kind: 'saleschannel',
    label: 'Sales channels',
    subtitle: 'The storefronts and marketplaces where your products are sold',
    empty: 'No sales channels yet.',
    columns: [
      { key: 'name', header: 'Name', as: 'name' },
      { key: 'description', header: 'Description', as: 'text' },
      { key: 'isDisabled', header: 'Status', as: 'flag', on: 'disabled', off: 'active' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
  {
    slug: 'stock-locations',
    kind: 'stocklocation',
    label: 'Stock locations',
    subtitle: 'The warehouses and stores that hold sellable inventory',
    empty: 'No stock locations yet.',
    columns: [
      { key: 'name', header: 'Name', as: 'name' },
      { key: 'city', header: 'City', as: 'text' },
      { key: 'country', header: 'Country', as: 'text' },
      { key: 'createdAt', header: 'Added', as: 'date' },
    ],
  },
  {
    slug: 'inventory',
    kind: 'inventorylevel',
    label: 'Inventory',
    subtitle: 'Stock on hand, reserved and incoming for each item at each stock location',
    empty: 'No inventory levels yet. A level exists once an item is stocked at a location.',
    columns: [
      { key: 'locationName', header: 'Stock location', as: 'name' },
      { key: 'inventoryItemId', header: 'Item', as: 'text' },
      { key: 'stockedQuantity', header: 'In stock', as: 'num' },
      { key: 'reservedQuantity', header: 'Reserved', as: 'num' },
      { key: 'availableQuantity', header: 'Available', as: 'num' },
      { key: 'incomingQuantity', header: 'Incoming', as: 'num' },
    ],
    act: 'adjust',
    join: { kind: 'stocklocation', key: 'locationId', field: 'name', as: 'locationName' },
  },
  {
    slug: 'fulfilments',
    kind: 'fulfillment',
    label: 'Fulfilments',
    subtitle: 'Shipments for your orders: ship one, or cancel it. Status is whatever the server last recorded.',
    empty: 'No fulfilments recorded for this organization.',
    columns: [
      { key: 'orderId', header: 'Order', as: 'name' },
      { key: 'state', header: 'Status', as: 'status' },
      { key: 'tracking', header: 'Tracking', as: 'text' },
      { key: 'shippedAt', header: 'Shipped', as: 'date' },
      { key: 'canceledAt', header: 'Canceled', as: 'date' },
    ],
    act: 'fulfil',
  },
  {
    slug: 'transfers',
    kind: 'transfer',
    label: 'Transfers',
    subtitle: 'Internal ledger and commerce transfers',
    empty: 'No transfers yet.',
    columns: [
      { key: 'id', header: 'Transfer', as: 'name' },
      { key: 'status', header: 'Status', as: 'status' },
      { key: 'amount', header: 'Amount', as: 'money' },
      { key: 'createdAt', header: 'Created', as: 'date' },
    ],
  },
]

export const resourceBySlug = (slug: string): Resource | undefined => RESOURCES.find((r) => r.slug === slug)
