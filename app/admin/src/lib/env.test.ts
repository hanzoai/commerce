import assert from 'node:assert/strict'
import test from 'node:test'

import { commerceApiUrl, iamClientId, iamServerUrl, readPublicEnv } from './env.ts'

test('readPublicEnv prefers window.__HANZO_SPA_CONFIG__ over process.env and fallback', () => {
  const prevWin = (globalThis as Record<string, unknown>).window
  const prevEnv = process.env.NEXT_PUBLIC_COMMERCE_API_URL
  try {
    ;(globalThis as Record<string, unknown>).window = {
      __HANZO_SPA_CONFIG__: { commerceApiUrl: 'https://spa.example.com' },
    }
    process.env.NEXT_PUBLIC_COMMERCE_API_URL = 'https://env.example.com'
    assert.equal(commerceApiUrl(), 'https://spa.example.com')

    ;(globalThis as Record<string, unknown>).window = { __HANZO_SPA_CONFIG__: {} }
    assert.equal(commerceApiUrl(), 'https://env.example.com')

    delete process.env.NEXT_PUBLIC_COMMERCE_API_URL
    assert.equal(commerceApiUrl(), 'https://api.hanzo.ai')
    assert.equal(iamServerUrl(), 'https://hanzo.ai')
    assert.equal(iamClientId(), 'hanzo-commerce')
    assert.equal(readPublicEnv('commerceApiUrl', 'NEXT_PUBLIC_COMMERCE_API_URL', 'https://default.test'), 'https://default.test')
  } finally {
    if (prevWin === undefined) {
      delete (globalThis as Record<string, unknown>).window
    } else {
      ;(globalThis as Record<string, unknown>).window = prevWin
    }
    if (prevEnv === undefined) {
      delete process.env.NEXT_PUBLIC_COMMERCE_API_URL
    } else {
      process.env.NEXT_PUBLIC_COMMERCE_API_URL = prevEnv
    }
  }
})
