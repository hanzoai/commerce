import {test} from 'node:test';
import assert from 'node:assert/strict';
import {capture, endpoint, events} from './events.js';

// What a shop's pixel key may send, copied from Hanzo Cloud, apps/event/shop.go
// at 26a0a4393b12 on feat/commerce-pixel-keys. An unknown field or event, money
// or identity refuses the request; a value out of shape is blanked there and the
// event kept.
const allowed = {
  events: ['page_viewed', 'collection_viewed', 'search_submitted', 'product_viewed',
    'product_added_to_cart', 'product_removed_from_cart', 'cart_viewed', 'checkout_started'],
  fields: ['messageId', 'type', 'event', 'timestamp', 'anonymousId', 'distinctId', 'product',
    'site', 'url', 'path', 'utm', 'productId', 'quantity'],
  utm: ['source', 'medium', 'campaign', 'term', 'content'],
};

// Every string anywhere in out, read the ways an address can be hidden.
function said(out) {
  const all = [];
  (function walk(v) {
    if (typeof v === 'string') all.push(v);
    else if (v && typeof v === 'object') Object.values(v).forEach(walk);
  })(out);
  return all.flatMap((s) => {
    const read = [s.normalize('NFKC')];
    for (let i = 0; i < 6; i++) {
      read.push(read[i].replace(/%([0-9a-fA-F]{2})/g, (_, h) => String.fromCharCode(parseInt(h, 16))).normalize('NFKC'));
    }
    return read;
  });
}

function accepted(out) {
  assert.deepEqual(Object.keys(out).filter((k) => !allowed.fields.includes(k)), []);
  assert.ok(allowed.events.includes(out.event), out.event);
  assert.equal(out.type, out.event === 'page_viewed' ? 'pageview' : 'event');
  assert.deepEqual(Object.keys(out.utm || {}).filter((k) => !allowed.utm.includes(k)), []);
  assert.deepEqual(said(out).filter((s) => /[@\uff20\ufe6b]|\u00ef\u00bc\u00a0/.test(s)), []);
  if (out.quantity !== undefined) assert.ok(Number.isInteger(out.quantity) && out.quantity >= 0 && out.quantity < 2 ** 32);
  assert.ok(!/[?#]|secret/.test((out.url || '') + (out.path || '')));
  assert.ok(JSON.stringify({batch: [out]}).length <= 16 * 1024);
}

// Cloud's shapes for a page's path and for campaign values (shopPath,
// shopCatalogue, shopText, shopSearch, shopContent, telephone).
const telephone = (s) => (s.match(/[0-9]+([ ._~-]+[0-9]+)*/g) || [])
  .some((run) => { const n = run.replace(/[^0-9]/g, '').length; return n >= 9 && n <= 15; });
const catalogue = /^(\/[A-Za-z]{2,3}(-[A-Za-z0-9]{2,16}){0,2})?\/(products|collections)\//;
const cloud = {
  path: (v) => v.length <= 512 && /^\/[\p{L}\p{M}0-9._~/-]*$/u.test(decodeURIComponent(v)) && (catalogue.test(v) || !telephone(v)),
  campaign: (v) => v.length <= 100 && !v.includes('@') && /^[\p{L}\p{M}\p{N}\p{P}\p{Sc}\p{Sm} ]*$/u.test(v),
  content: (v) => v.length <= 64 && /^[A-Za-z0-9._-]*$/.test(v) && (/^[0-9]+$/.test(v) || !telephone(v)),
};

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

test('every event the pixel can emit is one the key accepts, naming nobody', () => {
  assert.deepEqual([...events].sort(), [...allowed.events].sort());
  for (const name of events) {
    for (const href of pages) accepted(capture(hostile(name, href), 's.myshopify.com'));
    accepted(capture({id: 'a@b.ie', name, timestamp: 'a@b.ie', clientId: 'a\uff20b.ie'}, 's.myshopify.com'));
  }
});

// What an advertiser and a catalogue put in an address, kept as it was.
test('campaigns, numeric ids, catalogue paths and visitor ids are intact', () => {
  const see = (query, path = '/', over = {}) => capture({...hostile('product_viewed', 'https://s.myshopify.com' + path + query), ...over}, 's');
  // a Google campaign id
  assert.equal(see('?utm_campaign=21987654321&utm_content=123456789012').utm.campaign, '21987654321');
  assert.equal(see('?utm_campaign=21987654321&utm_content=123456789012').utm.content, '123456789012');
  // a campaign name with a space
  assert.equal(see('?utm_campaign=Spring+Sale').utm.campaign, 'Spring Sale');
  assert.equal(see('?utm_campaign=Spring%20Sale').utm.campaign, 'Spring Sale');
  // a handle full of digits
  const handle = '/products/bmw-g80-g82-m3-m4-2021-2024';
  assert.equal(see('', handle).path, handle);
  assert.equal(see('', handle).url, 'https://s.myshopify.com' + handle);
  // Cloud keeps these as sent: an ad id in campaign or content, a name with
  // spaces, and a handle full of digits.
  assert.ok(cloud.campaign('21987654321') && cloud.content('123456789012') && cloud.campaign('Spring Sale'));
  assert.ok(cloud.path(handle) && cloud.path('/products/51712459361'));
  // an 11-digit part number
  assert.equal(see('', '/products/51712459361').path, '/products/51712459361');
  assert.equal(see('?utm_term=51712459361').utm.term, '51712459361');
  // a visitor id that is no UUID
  const out = see('', '/', {clientId: 'shopify_visitor.9f8e7d', id: 'evt-1234'});
  assert.equal(out.anonymousId, 'shopify_visitor.9f8e7d');
  assert.equal(out.distinctId, 'shopify_visitor.9f8e7d');
  assert.equal(out.messageId, 'evt-1234');
});

test('an address that names somebody is left out and the event is kept', () => {
  for (const hidden of ['a@b.ie', 'a%40b.ie', 'a%2540b.ie', 'a%252540b.ie', 'a%EF%BC%A0b.ie', 'a\uff20b.ie', 'a%40b%ZZ']) {
    const out = capture(hostile('page_viewed', 'https://s.myshopify.com/pages/' + hidden + '?utm_source=hanzo&utm_campaign=' + hidden), 's');
    accepted(out);
    assert.equal(out.path, undefined, hidden);
    assert.equal(out.url, undefined, hidden);
    assert.deepEqual(out.utm, {source: 'hanzo'}, hidden);
  }
});

// Only the kinds of page named here have their address sent; any other says
// what kind it is and nothing of where.
const at = (path) => capture(hostile('page_viewed', 'https://s.myshopify.com' + path), 's');

test('a known page keeps its address, under any locale', () => {
  for (const prefix of ['', '/fr', '/en-gb', '/en-europe', '/zh-hant', '/zh-Hant-TW', '/es-419', '/pt-br', '/fil-PH']) {
    for (const page of ['', '/', '/products/bmw-g80-g82-m3-m4-2021-2024', '/collections/all', '/collections',
      '/collections/bonnets/products/gloss', '/search', '/cart', '/pages/about-us', '/blogs/news/first', '/policies/privacy-policy']) {
      const path = prefix + page || '/';
      assert.equal(at(path).path, path, path);
      assert.equal(at(path).url, 'https://s.myshopify.com' + path, path);
      assert.ok(cloud.path(at(path).path), path);
    }
    assert.equal(at(prefix + '/collections/bonnets/secret-tag').path, prefix + '/collections/bonnets');
  }
});

test('every kind of page is a path Cloud keeps', () => {
  for (const kind of ['/account', '/apps', '/cart', '/checkouts', '/gift_cards', '/orders', '/other']) {
    assert.ok(cloud.path(kind), kind);
  }
});

test('any other page says its kind and no address', () => {
  for (const prefix of ['', '/zh-hant', '/es-419', '/55', '/en']) {
    for (const [page, kind] of [['/account/reset/77/SECRET', '/account'], ['/gift_cards/55/SECRET', '/gift_cards'],
      ['/cart/c/SECRET', '/cart'], ['/cart/11:1,12:2', '/cart'], ['/checkouts/cn/SECRET', '/checkouts'], ['/orders/SECRET', '/orders'],
      ['/invoices/SECRET', '/other'], ['/apps/thing/SECRET', '/apps'], ['/a/SECRET', '/other'], ['/tools/x/SECRET', '/other']]) {
      const out = at(prefix + page);
      assert.equal(out.path, kind, prefix + page);
      assert.equal(out.url, undefined, prefix + page);
      // Cloud keeps the kind: neither blanked nor refused.
      assert.ok(cloud.path(out.path), out.path);
      assert.ok(!JSON.stringify(out).includes('SECRET'), prefix + page);
    }
  }
});

test('no money or order is sent', () => {
  for (const name of events) {
    const sent = JSON.stringify(capture(hostile(name, pages[0]), 's'));
    assert.ok(!/revenue|currency|EUR|secret|"order/.test(sent), sent);
  }
});

test('events go only where the server said', () => {
  assert.equal(endpoint({endpoint: 'https://a.example/v1/event'}), 'https://a.example/v1/event');
  assert.equal(endpoint({endpoint: 'http://127.0.0.1:8080/v1/event'}), 'http://127.0.0.1:8080/v1/event');
  assert.equal(endpoint({}), '');
  assert.equal(endpoint({endpoint: 'http://a.example/v1/event'}), '');
});
