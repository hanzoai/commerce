import {test} from 'node:test';
import assert from 'node:assert/strict';
import {capture, endpoint, events} from './events.js';

// What a shop's pixel key may send, copied from Hanzo Cloud,
// apps/event/shop.go (shopEvents, shopEvent.clean, unfold, telephone,
// shopAddress): branch feat/commerce-pixel-keys, cdbd4fa2bd. A batch with
// anything else is refused whole, so change this only when that file changes.
const allowed = {
  events: ['page_viewed', 'collection_viewed', 'search_submitted', 'product_viewed',
    'product_added_to_cart', 'product_removed_from_cart', 'cart_viewed', 'checkout_started'],
  fields: ['messageId', 'type', 'event', 'timestamp', 'anonymousId', 'distinctId', 'product',
    'site', 'url', 'path', 'utm', 'productId', 'quantity'],
  utm: ['source', 'medium', 'campaign', 'term', 'content'],
  id: /^(sh[a-z]?-)?[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$/,
  productId: /^(gid:\/\/shopify\/Product\/)?[0-9]{1,20}$/,
  time: /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/,
  tag: /^[A-Za-z0-9._-]*$/,
  path: /^\/[\p{L}\p{M}0-9._~/-]*$/u,
  host: /^[a-z0-9.-]{1,253}(:[0-9]{1,5})?$/,
};

function unfold(s) {
  s = s.normalize('NFKC');
  for (let i = 0; i <= 3; i++) {
    const d = decodeURIComponent(s).normalize('NFKC');
    if (d === s) return s;
    s = d;
  }
  return null;
}

const telephone = (s) => (s.match(/[0-9]+([._~-]+[0-9]+)*/g) || [])
  .some((run) => { const n = run.replace(/[^0-9]/g, '').length; return n >= 9 && n <= 15; });

function shaped(s, shape, most, what) {
  const p = unfold(s);
  assert.ok(p !== null && Buffer.byteLength(p) <= most && shape.test(p) && !telephone(p), `${what}: ${s}`);
}

function accepted(out) {
  assert.deepEqual(Object.keys(out).filter((k) => !allowed.fields.includes(k)), []);
  assert.ok(allowed.events.includes(out.event), out.event);
  assert.equal(out.type, out.event === 'page_viewed' ? 'pageview' : 'event');
  for (const k of ['messageId', 'anonymousId', 'distinctId']) if (out[k]) assert.match(out[k], allowed.id);
  if (out.productId) assert.match(out.productId, allowed.productId);
  if (out.timestamp) assert.match(out.timestamp, allowed.time);
  assert.deepEqual(Object.keys(out.utm || {}).filter((k) => !allowed.utm.includes(k)), []);
  for (const v of Object.values(out.utm || {})) shaped(v, allowed.tag, 64, 'tag');
  if (out.path) shaped(out.path, allowed.path, 512, 'path');
  if (out.url) {
    assert.ok(!/[?#]/.test(out.url), out.url);
    const u = new URL(out.url);
    assert.ok(['https:', 'http:'].includes(u.protocol) && !u.username && !u.password, out.url);
    assert.match(u.host, allowed.host);
    assert.ok(!telephone(u.hostname), out.url);
    if (u.pathname) shaped(u.pathname, allowed.path, 512, 'url path');
  }
  if (out.quantity !== undefined) assert.ok(Number.isInteger(out.quantity) && out.quantity >= 0 && out.quantity < 2 ** 32);
  assert.ok(JSON.stringify({batch: [out]}).length <= 16 * 1024);
}

const eventID = 'sh-1a2b3c4d-1111-4222-8333-123456789abc';
const visitor = '0f1e2d3c-1111-4222-8333-123456789abc';

const on = (href) => ({document: {location: {href}}});

// Everything Shopify may put in an event, with a person in all of it.
function hostile(name, href) {
  const merchandise = {id: '11', title: 't', product: {id: 'gid://shopify/Product/9', title: 'p'}};
  return {
    id: eventID, name, timestamp: '2026-12-30T10:00:00.000Z', clientId: visitor, seq: 1,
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
  'https://s.myshopify.com/collections/all?utm_campaign=spring+sale&utm_source=news%20letter&utm_medium=087-123-4567&utm_term=353871234567',
  'https://s.myshopify.com/pages/353871234567?utm_content=a%EF%BC%A0b&utm_campaign=a%252540b',
  'https://s.myshopify.com/products/caf%C3%A9-(large)!,x?utm_campaign=%C3%28',
  'https://s_shop.myshopify.com/products/a%2F..%2Fb%00',
  'ftp://s.myshopify.com/products/hood',
];

test('every event the pixel can emit is one the key accepts', () => {
  assert.deepEqual([...events].sort(), [...allowed.events].sort());
  for (const name of events) {
    for (const href of pages) accepted(capture(hostile(name, href), 's.myshopify.com'));
    accepted(capture({id: 'e', name, timestamp: 'yesterday', clientId: 'c'}, 's.myshopify.com'));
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

test('a value the key would refuse is dropped and the event is kept', () => {
  const out = capture(hostile('product_viewed',
    'https://s.myshopify.com/products/caf%C3%A9?utm_source=hanzo&utm_campaign=spring+sale&utm_term=353871234567&utm_content=2026-12-30'), 's');
  accepted(out);
  assert.equal(out.event, 'product_viewed');
  assert.equal(out.path, '/products/caf%C3%A9');
  assert.deepEqual(out.utm, {source: 'hanzo', content: '2026-12-30'});
  assert.equal(out.messageId, eventID);
  assert.equal(out.anonymousId, visitor);
  assert.equal(out.productId, 'gid://shopify/Product/9');
});
