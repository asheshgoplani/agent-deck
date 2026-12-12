// Runs the real service worker (internal/web/static/sw.js) in a VM with a
// fake ServiceWorkerGlobalScope and checks the approval push actions.
import { describe, it, expect, vi } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import vm from 'node:vm'

const swSource = readFileSync(resolve(import.meta.dirname, '../../../internal/web/static/sw.js'), 'utf8')

function loadSW({ fetchImpl, getSubscription = async () => ({ endpoint: 'https://push.example/sub-a' }) } = {}) {
  const listeners = {}
  const shown = []
  const opened = []
  const fetchCalls = []
  const self = {
    location: { origin: 'https://deck.example' },
    addEventListener: (type, fn) => { listeners[type] = fn },
    registration: {
      showNotification: async (title, options) => { shown.push({ title, options }) },
      pushManager: { getSubscription },
    },
    skipWaiting: () => {},
  }
  const clients = {
    matchAll: async () => [],
    openWindow: async (url) => { opened.push(url) },
  }
  const fetch = vi.fn(async (url, init) => {
    fetchCalls.push({ url, init })
    return fetchImpl ? fetchImpl(url, init) : { ok: true, status: 200 }
  })
  vm.runInNewContext(swSource, { self, clients, fetch, caches: {}, URL, JSON, Response: class {}, console })
  return { listeners, shown, opened, fetchCalls }
}

async function dispatch(listener, event) {
  const pending = []
  listener({ ...event, waitUntil: (p) => pending.push(p) })
  await Promise.all(pending)
}

const approvalPayload = {
  title: 'Agent Deck: worker (waiting)',
  body: 'Codex wants approval. Open the app to review.',
  tag: 'agentdeck-s1-waiting',
  sessionId: 's1',
  path: '/s/s1',
  approval: { kind: 'codex_approval', ticket: 'TICKET1', options: [{ choice: '3', label: 'Deny' }], expiresAt: 'x' },
}

async function push(sw, payload) {
  await dispatch(sw.listeners.push, { data: { json: () => payload } })
  return sw.shown.at(-1)
}

function notificationFrom(shown) {
  return { title: shown.title, tag: shown.options.tag, data: shown.options.data, close: () => {} }
}

describe('service worker approval push', () => {
  it('shows Deny and Review for a push with a ticket, never Approve', async () => {
    const sw = loadSW()
    const shown = await push(sw, approvalPayload)
    expect(shown.options.actions.map((a) => a.action)).toEqual(['deny', 'review'])
    expect(shown.options.requireInteraction).toBe(true)
    expect(JSON.stringify(shown.options.actions).toLowerCase()).not.toContain('approve')
  })

  it('shows only Review without a ticket (Claude, or not answerable)', async () => {
    const sw = loadSW()
    const shown = await push(sw, { ...approvalPayload, approval: { kind: 'claude_permission' } })
    expect(shown.options.actions.map((a) => a.action)).toEqual(['review'])
    expect(shown.options.data.ticket).toBeUndefined()
  })

  it('shows no actions on a plain status push', async () => {
    const sw = loadSW()
    const shown = await push(sw, { title: 't', body: 'b', path: '/s/s1' })
    expect(shown.options.actions).toBeUndefined()
  })

  it('Deny posts the ticket, choice and endpoint with credentials and opens nothing', async () => {
    const sw = loadSW()
    const shown = await push(sw, approvalPayload)
    await dispatch(sw.listeners.notificationclick, { action: 'deny', notification: notificationFrom(shown) })
    expect(sw.fetchCalls).toHaveLength(1)
    const { url, init } = sw.fetchCalls[0]
    expect(url).toBe('/api/push/answer')
    expect(init.method).toBe('POST')
    expect(init.credentials).toBe('same-origin')
    expect(JSON.parse(init.body)).toEqual({ ticket: 'TICKET1', choice: '3', endpoint: 'https://push.example/sub-a' })
    expect(sw.opened).toEqual([])
    expect(sw.shown.at(-1).options.body).toBe('Denied.')
    expect(sw.shown.at(-1).options.tag).toBe('agentdeck-s1-waiting')
  })

  it('a subscription lookup failure says nothing was sent', async () => {
    const sw = loadSW({ getSubscription: async () => { throw new Error('lookup failed') } })
    const shown = await push(sw, approvalPayload)
    await dispatch(sw.listeners.notificationclick, { action: 'deny', notification: notificationFrom(shown) })
    expect(sw.fetchCalls).toHaveLength(0)
    expect(sw.shown.at(-1).options.body).toBe('Not sent. Answer in the app.')
  })

  it('a lost Deny response asks the user to check the session without retrying', async () => {
    const sw = loadSW({ fetchImpl: () => { throw new Error('response lost') } })
    const shown = await push(sw, approvalPayload)
    await dispatch(sw.listeners.notificationclick, { action: 'deny', notification: notificationFrom(shown) })
    expect(sw.fetchCalls).toHaveLength(1)
    const result = sw.shown.at(-1)
    expect(result.options.body).toBe("Couldn't confirm the denial. Check in the app.")
    await dispatch(sw.listeners.notificationclick, { action: '', notification: notificationFrom(result) })
    expect(sw.opened).toEqual(['https://deck.example/s/s1'])
    expect(sw.fetchCalls).toHaveLength(1)
  })

  it('a refused Deny says to answer in the app', async () => {
    for (const fetchImpl of [
      () => ({ ok: false, status: 409 }),
      () => ({ ok: false, status: 409, json: async () => ({ error: { code: 'TICKET_EXPIRED' } }) }),
      () => ({ ok: false, status: 500, json: async () => ({ error: { code: 'NOT_SENT' } }) }),
    ]) {
      const sw = loadSW({ fetchImpl })
      const shown = await push(sw, approvalPayload)
      await dispatch(sw.listeners.notificationclick, { action: 'deny', notification: notificationFrom(shown) })
      expect(sw.shown.at(-1).options.body).toBe('Not sent. Answer in the app.')
    }
  })

  it('an unconfirmed or maybe-sent Deny warns to check in the app instead of claiming not sent', async () => {
    for (const fetchImpl of [
      () => ({ ok: false, status: 409, json: async () => ({ error: { code: 'ANSWER_UNCONFIRMED' } }) }),
      () => ({ ok: false, status: 500, json: async () => ({ error: { code: 'INTERNAL_ERROR' } }) }),
      () => ({ ok: false, status: 502 }),
    ]) {
      const sw = loadSW({ fetchImpl })
      const shown = await push(sw, approvalPayload)
      await dispatch(sw.listeners.notificationclick, { action: 'deny', notification: notificationFrom(shown) })
      expect(sw.shown.at(-1).options.body).toBe('May have been sent. Check in the app.')
    }
  })

  it('Review, or a plain tap, opens the session and posts nothing', async () => {
    for (const action of ['review', '']) {
      const sw = loadSW()
      const shown = await push(sw, approvalPayload)
      await dispatch(sw.listeners.notificationclick, { action, notification: notificationFrom(shown) })
      expect(sw.fetchCalls).toEqual([])
      expect(sw.opened).toEqual(['https://deck.example/s/s1'])
    }
  })
})
