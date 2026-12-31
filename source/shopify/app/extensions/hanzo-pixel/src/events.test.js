import {test} from 'node:test';
import assert from 'node:assert/strict';
import {capture, endpoint, events} from './events.js';

// What a shop's pixel key may send, copied from Hanzo Cloud,
// apps/event/shop.go (shopEvents, shopEvent and its check): branch
// feat/commerce-pixel-keys, ad94a6fb86. A batch with anything else is refused
// whole, so change this only when that file changes.
const allowed = {
  events: ['page_viewed', 'collection_viewed', 'search_submitted', 'product_viewed',
    'product_added_to_cart', 'product_removed_from_cart', 'cart_viewed', 'checkout_started'],
  fields: ['messageId', 'type', 'event', 'timestamp', 'anonymousId', 'distinctId', 'product',
    'site', 'url', 'path', 'utm', 'productId', 'quantity'],
  utm: ['source', 'medium', 'campaign', 'term', 'content'],
  ids: ['messageId', 'anonymousId', 'distinctId', 'productId'],
};

function accepted(out) {
  assert.deepEqual(Object.keys(out).filter((k) => !allowed.fields.includes(k)), []);
  assert.ok(allowed.events.includes(out.event), out.event);
  assert.equal(out.type, out.event === 'page_viewed' ? 'pageview' : 'event');
  for (const k of allowed.ids) if (out[k] !== undefined) assert.match(out[k], /^[A-Za-z0-9_:/-]{0,128}$/);
  assert.deepEqual(Object.keys(out.utm || {}).filter((k) => !allowed.utm.includes(k)), []);
  for (const s of [out.url, out.path, ...Object.values(out.utm || {})]) {
    if (s === undefined) continue;
    assert.ok(!s.includes('@') && !s.includes('%40'), s);
    assert.ok(!/%(?![0-9A-Fa-f]{2})/.test(s), s);
  }
  assert.ok(!/[?#]/.test((out.url || '') + (out.path || '')));
  if (out.quantity !== undefined) assert.ok(Number.isInteger(out.quantity) && out.quantity >= 0 && out.quantity < 2 ** 32);
  assert.ok(JSON.stringify({batch: [out]}).length <= 16 * 1024);
}

const on = (href) => ({document: {location: {href}}});

// Everything Shopify may put in an event, with a person in all of it.
function hostile(name, href) {
  const merchandise = {id: '11', title: 't', product: {id: 'gid://shopify/Product/9', title: 'p'}};
  return {
    id: 'sh-1a2b', name, timestamp: '2026-12-30T10:00:00.000Z', clientId: 'c-1', seq: 1,
    context: {...on(href), navigator: {userAgent: 'x'}},
    data: {productVariant: merchandise, cartLine: {quantity: 2, merchandise},
      checkout: {totalPrice: {amount: 50, currencyCode: 'EUR'}, email: 'a@b.ie', order: {id: '1'}, currencyCode: 'EUR'},
      searchResult: {query: 'a@b.ie'}, customer: {email: 'a@b.ie'}},
  };
}

const pages = [
  'https://s.myshopify.com/products/hood?variant=1&email=a@b.ie#top',
  'https://s.myshopify.com/checkouts/cn/secret/information?utm_source=hanzo',
  'https://user:pw@s.myshopify.com/collections/a@b.ie',
  'https://s.myshopify.com/pages/100%?utm_campaign=a%40b.ie&utm_source=a%2540b&utm_medium=ok&utm_term=50%',
  'https://s.myshopify.com/' + 'x'.repeat(40000) + '?utm_content=' + 'y'.repeat(40000),
];

test('every event the pixel can emit is one the key accepts', () => {
  assert.deepEqual([...events].sort(), [...allowed.events].sort());
  for (const name of events) {
    for (const href of pages) accepted(capture(hostile(name, href), 's.myshopify.com'));
    accepted(capture({id: 'e', name, timestamp: 't', clientId: 'c'}, 's.myshopify.com'));
  }
});

test('an identifier that is not opaque, or a quantity that is not a count, is left out', () => {
  const e = hostile('product_added_to_cart', 'https://s.myshopify.com/');
  e.id = e.clientId = 'a@b.ie';
  e.data.cartLine.quantity = 1.5;
  e.data.productVariant = {product: {id: 'a b'}};
  const out = capture(e, 's');
  accepted(out);
  assert.equal(out.anonymousId, undefined);
  assert.equal(out.quantity, undefined);
  assert.equal(out.productId, undefined);
});

test('no money, order or person is sent', () => {
  for (const name of events) {
    const sent = JSON.stringify(capture(hostile(name, pages[0]), 's'));
    assert.ok(!/revenue|currency|EUR|a@b\.ie|secret|order/.test(sent), sent);
  }
});

test('a page address keeps its path and campaign tags', () => {
  const out = capture(hostile('page_viewed', pages[1]), 's');
  assert.equal(out.path, '/checkouts');
  assert.deepEqual(out.utm, {source: 'hanzo'});
});

test('events go only where the server said', () => {
  assert.equal(endpoint({endpoint: 'https://a.example/v1/event'}), 'https://a.example/v1/event');
  assert.equal(endpoint({endpoint: 'http://127.0.0.1:8080/v1/event'}), 'http://127.0.0.1:8080/v1/event');
  assert.equal(endpoint({}), '');
  assert.equal(endpoint({endpoint: 'http://a.example/v1/event'}), '');
});
