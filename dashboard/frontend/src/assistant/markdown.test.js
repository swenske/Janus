import assert from 'node:assert/strict'
import { test } from 'node:test'
import { inline, linkAllowed, parse } from './markdown.js'

test('only the documentation sites and the project on GitHub are links', () => {
  assert.ok(linkAllowed('https://janus.sw-servers.net/docs/guide/ai-assistant.md#asking'))
  assert.ok(linkAllowed('https://docs.haproxy.org/3.4/configuration.html#4-timeout%20client'))
  assert.ok(linkAllowed('https://github.com/swenske/Janus/releases/tag/v2026.12.09-3'))
  assert.ok(linkAllowed('https://github.com/swenske/Janus/pull/826'))
  for (const bad of [
    'https://github.com/swenske/Janus-fork/pull/1',
    'https://github.com/someone/Janus/pull/1',
    'https://github.com/swenske/Janus',
    '/nodes/abc/api/pcap',
    'nodes/abc',
    'http://janus.sw-servers.net/docs',
    'https://janus.sw-servers.net.evil.example/',
    'https://user:pw@janus.sw-servers.net/',
    'javascript:alert(1)',
    'https://example.com/',
    'data:text/html,x',
  ]) {
    assert.equal(linkAllowed(bad), false, bad)
  }
  const [l] = inline('[the guide](https://janus.sw-servers.net/docs/guide/ai-assistant.md)')
  assert.deepEqual(l, { t: 'link', href: 'https://janus.sw-servers.net/docs/guide/ai-assistant.md', c: [{ t: 'text', v: 'the guide' }] })
  assert.deepEqual(inline('[click](/nodes/n1/api/system/reboot)'), [{ t: 'text', v: 'click (/nodes/n1/api/system/reboot)' }])
  assert.deepEqual(inline('see https://evil.example/x.'), [{ t: 'text', v: 'see https://evil.example/x.' }])
  const bare = inline('see https://docs.haproxy.org/3.4/configuration.html.')
  assert.equal(bare[1].t, 'link')
  assert.equal(bare[2].v, '.')
})

test('no image, no HTML', () => {
  assert.deepEqual(inline('![logo](https://janus.sw-servers.net/x.png)'), [{ t: 'text', v: '[image: logo]' }])
  const [p] = parse('<img src=x onerror=alert(1)> <b>bold</b>')
  assert.deepEqual(p.inline, [{ t: 'text', v: '<img src=x onerror=alert(1)> <b>bold</b>' }])
})

test('spans', () => {
  assert.deepEqual(inline('a `timeout client` and **bold** and *it*'), [
    { t: 'text', v: 'a ' },
    { t: 'code', v: 'timeout client' },
    { t: 'text', v: ' and ' },
    { t: 'strong', c: [{ t: 'text', v: 'bold' }] },
    { t: 'text', v: ' and ' },
    { t: 'em', c: [{ t: 'text', v: 'it' }] },
  ])
  assert.deepEqual(inline('be_app_1 and snake_case_name'), [{ t: 'text', v: 'be_app_1 and snake_case_name' }])
  assert.deepEqual(inline('2 * 3 * 4'), [{ t: 'text', v: '2 * 3 * 4' }])
})

test('blocks', () => {
  const md = [
    '## Why the 503s',
    '',
    'The backend has **no server up**:',
    '',
    '- app1: DOWN (L4 timeout)',
    '- app2: MAINT',
    '  since the last reload',
    '',
    '1. check the servers',
    '2. raise `timeout connect`',
    '',
    '```haproxy',
    'backend be_app',
    '    timeout connect 5s',
    '```',
    '',
    '| Server | State |',
    '| --- | :---: |',
    '| app1 | `DOWN` |',
    '| a\\|b | UP |',
    '',
    '> quoted',
    '',
    '---',
  ].join('\n')
  const b = parse(md)
  assert.deepEqual(
    b.map((x) => x.type),
    ['heading', 'paragraph', 'list', 'list', 'code', 'table', 'quote', 'hr'],
  )
  assert.equal(b[0].level, 2)
  assert.equal(b[2].items.length, 2)
  assert.equal(b[2].items[1].inline[0].v, 'app2: MAINT since the last reload')
  assert.equal(b[3].ordered, true)
  assert.equal(b[4].lang, 'haproxy')
  assert.equal(b[4].text, 'backend be_app\n    timeout connect 5s')
  assert.equal(b[5].rows.length, 2)
  assert.deepEqual(b[5].rows[1][0], [{ t: 'text', v: 'a|b' }])
  assert.equal(b[6].blocks[0].type, 'paragraph')
})

test('an unclosed fence takes the rest', () => {
  const b = parse('text\n```\ncode')
  assert.equal(b[1].type, 'code')
  assert.equal(b[1].text, 'code')
})
