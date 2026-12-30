import {test} from 'node:test';
import assert from 'node:assert/strict';
import {capture, endpoint, events} from './events.js';

const at = {id: 'e1', timestamp: '2026-12-30T10:00:00Z', clientId: 'c1'};
const on = (href) => ({document: {location: {href}}});

test('a purchase carries its total and no name', () => {
  const out = capture({...at, name: 'checkout_completed',
    context: on('https://s.myshopify.com/checkouts/cn/secret/thank-you?utm_source=hanzo&email=a@b.ie'),
    data: {checkout: {totalPrice: {amount: 50, currencyCode: 'EUR'}, email: 'a@b.ie', order: {id: '1'}}}}, 's.myshopify.com');
  assert.equal(out.revenue, 50);
  assert.equal(out.currency, 'EUR');
  assert.equal(out.path, '/checkouts');
  assert.deepEqual(out.utm, {source: 'hanzo'});
  assert.ok(!JSON.stringify(out).includes('a@b.ie'));
  assert.ok(!JSON.stringify(out).includes('secret'));
});

test('a cart line names the product and how many', () => {
  const out = capture({...at, name: 'product_added_to_cart',
    data: {cartLine: {quantity: 2, merchandise: {id: '11', product: {id: '9'}}}}}, 's');
  assert.equal(out.productId, '9');
  assert.equal(out.quantity, 2);
  assert.equal(out.type, 'event');
});

test('no step that holds contact or payment details is heard', () => {
  assert.ok(events.every((e) => !/contact|address|payment|shipping/.test(e)));
});

test('events go only where the server said', () => {
  assert.equal(endpoint({endpoint: 'https://a.example/v1/event'}), 'https://a.example/v1/event');
  assert.equal(endpoint({endpoint: 'http://127.0.0.1:8080/v1/event'}), 'http://127.0.0.1:8080/v1/event');
  assert.equal(endpoint({}), '');
  assert.equal(endpoint({endpoint: 'http://a.example/v1/event'}), '');
});
