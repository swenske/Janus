import assert from 'node:assert/strict'
import { test } from 'node:test'
import { clampWidth, pageOf, secretsIn, tokens, toolTarget } from './state.js'

test('the page is a route, nothing else', () => {
  assert.equal(pageOf({ pathname: '/', hash: '#/clusters/edge' }), '#/clusters/edge')
  assert.equal(pageOf({ pathname: '/', hash: '' }), '#/')
  assert.equal(pageOf({ pathname: '/nodes/n-1a2b/', hash: '#/haproxy/backends' }), '/nodes/n-1a2b/haproxy/backends')
  assert.equal(pageOf({ pathname: '/nodes/n-1a2b/', hash: '#/' }), '/nodes/n-1a2b')
  assert.equal(pageOf({ pathname: '/', hash: '#/x?token=abc' }), '#/x')
  assert.equal(pageOf({ pathname: '/', hash: '#/a b<script>' }), '#/abscript')
  // the Controller's pattern: ^#?/[A-Za-z0-9/_.=-]{0,160}$
  for (const p of ['#/clusters/edge', '/nodes/n-1a2b/haproxy/backends']) assert.match(p, /^#?\/[A-Za-z0-9/_.=-]{0,160}$/)
})

test('pasted secrets are seen', () => {
  assert.deepEqual(secretsIn('why does edge-1 return 503?'), [])
  assert.deepEqual(secretsIn('my key sk-ant-api03-abcdefghijklmnopqrstuvwx'), ['an API key'])
  assert.deepEqual(secretsIn('-----BEGIN EC PRIVATE KEY-----\nMHc'), ['a private key'])
  assert.deepEqual(secretsIn('stats auth admin password=hunter22'), ['a password'])
  assert.deepEqual(secretsIn('Authorization: Basic YWRtaW46'), ['a credential header'])
})

test('helpers', () => {
  assert.equal(clampWidth(100, 1600), 340)
  assert.equal(clampWidth(5000, 1600), 1120)
  assert.equal(clampWidth('x', 1600), 440)
  assert.equal(toolTarget({ node: 'lb-1' }), 'lb-1')
  assert.equal(toolTarget({ query: 'timeout' }), 'timeout')
  assert.equal(tokens(0), '0')
  assert.equal(tokens(1234), '1.2k')
  assert.equal(tokens(56789), '57k')
  assert.equal(tokens(2_500_000), '2.5M')
})
