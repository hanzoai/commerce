import assert from 'node:assert/strict'
import { describe, it } from 'node:test'

import { internal, move, stripBase, withBase } from './router.ts'

describe('admin router helpers', () => {
  it('strips BASE_PATH and trailing slashes', () => {
    assert.equal(stripBase('/admin'), '/')
    assert.equal(stripBase('/admin/'), '/')
    assert.equal(stripBase('/admin/overview'), '/overview')
    assert.equal(stripBase('/admin/overview/'), '/overview')
    assert.equal(stripBase('/admin/inventory-levels/'), '/inventory-levels')
    assert.equal(stripBase('/'), '/')
  })

  it('prefixes internal routes with BASE_PATH idempotently', () => {
    assert.equal(withBase('/'), '/admin/')
    assert.equal(withBase('/overview'), '/admin/overview')
    assert.equal(withBase('/callback?code=123#hash'), '/admin/callback?code=123#hash')
    assert.equal(withBase('/admin/overview'), '/admin/overview')
    assert.equal(withBase('https://hanzo.ai/pay'), 'https://hanzo.ai/pay')
  })

  it('classifies moves accurately', () => {
    assert.equal(internal('/overview'), true)
    assert.equal(internal('//evil.example'), false)
    assert.equal(move('https://hanzo.ai', '/admin/overview', 'push'), 'leave')
    assert.equal(move('/overview', '/admin/overview', 'push'), 'stay')
    assert.equal(move('/orders', '/admin/overview', 'push'), 'push')
    assert.equal(move('/login', '/admin/overview', 'replace'), 'replace')
  })
})
