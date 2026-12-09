import assert from 'node:assert/strict'
import { test } from 'node:test'
import { dirty, draftOf, hostOf, leaves, lines, mineDraftOf, mineOf, newConnector, saved, settingsOf } from './admin.js'

const view = {
  policy: { enabled: false, min_role: 'reader', default_connector: 'claude', pseudonymize: false, retention_days: 30, daily_tokens: 0, max_tool_calls: 30, notice_version: 1 },
  mcp: false,
  connectors: [{ id: 'claude', name: 'Claude', kind: 'anthropic', model: 'claude-opus-5-5', tls: {} }],
  locked: false,
  has_key: { claude: true },
}

test('the draft goes back as the API takes it', () => {
  const d = draftOf(view)
  assert.equal(dirty(d, view), false)
  const s = settingsOf(d)
  assert.equal('locked' in s, false)
  assert.equal('has_key' in s, false)
  assert.equal(s.connectors[0].api_key, '')
  d.connectors[0].models = 'claude-sonnet-5-5, claude-fable-5-2,'
  assert.deepEqual(settingsOf(d).connectors[0].models, ['claude-sonnet-5-5', 'claude-fable-5-2'])
  assert.equal(dirty(d, view), true)
  const e = draftOf(view)
  e.connectors[0].api_key = 'sk-ant-new'
  assert.equal(dirty(e, view), true)
})

test('hosts', () => {
  assert.equal(hostOf({ kind: 'anthropic' }), 'api.anthropic.com')
  assert.equal(hostOf({ kind: 'openai', base_url: 'http://192.168.1.5:11434/v1' }), '192.168.1.5:11434')
  assert.equal(leaves(draftOf(view)).host, 'api.anthropic.com')
  assert.equal(newConnector([{ id: 'ai-1' }]).id, 'ai-2')
})

test('no connector saved yet: one added, its ID still editable', () => {
  const fresh = { ...view, policy: { ...view.policy, default_connector: '' }, connectors: null, has_key: {} }
  const d = draftOf(fresh)
  assert.deepEqual(d.connectors, [])
  const c = newConnector(d.connectors)
  assert.equal(saved(fresh, c.id), false)
  assert.equal(saved(view, 'claude'), true)
  assert.equal(saved({ ...view, connectors: [] }, 'claude'), false)
})

test('personal connectors: the private addresses as lines, a user own as sent', () => {
  const view = { policy: { enabled: true, personal_connectors: true, private_hosts: ['10.1.2.3:1235', '192.168.1.0/24'] }, connectors: [] }
  const d = draftOf(view)
  assert.equal(d.policy.private_hosts, '10.1.2.3:1235\n192.168.1.0/24')
  d.policy.private_hosts += '\n  \n fd00::5 '
  assert.deepEqual(settingsOf(d).policy.private_hosts, ['10.1.2.3:1235', '192.168.1.0/24', 'fd00::5'])
  assert.equal(dirty(draftOf(view), view), false)
  assert.equal(leaves(d).personal, true)
  assert.equal(leaves(d).host, '')
  assert.deepEqual(lines(undefined), [])
  const mine = mineDraftOf({ connectors: [{ id: 'lm', kind: 'openai', models: null, api_key: 'never shown' }] })
  assert.equal(mine[0].api_key, '')
  mine[0].models = 'a, b ,'
  assert.deepEqual(mineOf(mine)[0].models, ['a', 'b'])
})
