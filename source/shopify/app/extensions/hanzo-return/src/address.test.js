import {test} from 'node:test';
import assert from 'node:assert/strict';
import {back} from './address.js';

const settings = {storefront_url: 'https://shop.example/', link_text: 'x'};
const ours = [{key: '_hanzo_cart', value: 'cart/1'}];

test('an order from the storefront links back to its confirmation', () => {
  assert.equal(back(settings, ours), 'https://shop.example/order/cart%2F1/confirmed');
});

test('anything missing shows nothing', () => {
  assert.equal(back(settings, []), '');
  assert.equal(back({...settings, link_text: ''}, ours), '');
  assert.equal(back({...settings, storefront_url: 'javascript:alert(1)'}, ours), '');
});
