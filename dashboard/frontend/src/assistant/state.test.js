import assert from 'node:assert/strict'
import { test } from 'node:test'
import { clampWidth, pageOf, questionsOf, recall, secretsIn, tokens, toolTarget } from './state.js'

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

test('the questions asked, recalled with the arrows as a shell does', () => {
  const asked = questionsOf([
    { kind: 'user', text: 'capture 30 s' },
    { kind: 'assistant', text: 'ok' },
    { kind: 'user', text: 'capture 30 s' },
    { kind: 'tool', name: 'x' },
    { kind: 'user', text: 'with SNI' },
  ])
  assert.deepEqual(asked, ['capture 30 s', 'with SNI'])
  assert.equal(recall([], null, '', 'up'), null)
  assert.equal(recall(asked, null, 'draft', 'down'), null)
  let r = recall(asked, null, 'draft', 'up')
  assert.deepEqual(r, { nav: { i: 1, draft: 'draft' }, text: 'with SNI' })
  r = recall(asked, r.nav, r.text, 'up')
  assert.equal(r.text, 'capture 30 s')
  r = recall(asked, r.nav, r.text, 'up') // the oldest: stays
  assert.deepEqual(r, { nav: { i: 0, draft: 'draft' }, text: 'capture 30 s' })
  r = recall(asked, r.nav, r.text, 'down')
  assert.equal(r.text, 'with SNI')
  r = recall(asked, r.nav, r.text, 'down') // past the newest: the draft back
  assert.deepEqual(r, { nav: null, text: 'draft' })
})
