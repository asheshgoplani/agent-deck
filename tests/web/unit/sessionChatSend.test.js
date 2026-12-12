import { h, options, render } from 'preact'
import { fireEvent, screen } from '@testing-library/preact'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { SessionChat } from '../../../internal/web/static/app/SessionChat.js'
import { applySettings, chatSendSignal, mutationsEnabledSignal, sessionsSignal } from '../../../internal/web/static/app/state.js'

const tick = (ms = 0) => vi.advanceTimersByTimeAsync(ms)
const json = (data, status = 200) => Promise.resolve({ ok: status >= 200 && status < 300, status, json: async () => data })

let root
let seq = 0
let posts
let statusCalls
let statusSends
let answerPost
let timelineTurns
let answerStatus
const originalRAF = options.requestAnimationFrame

function route(url, init = {}) {
  if (url.includes('/timeline?')) return json({ turns: timelineTurns, through_cursor: 'end', before_cursor: '' })
  if (url.endsWith('/input-prompt')) {
    return json({ prompt: { id: 'P1', answerable: true, question: 'Continue?', options: [{ choice: '1', label: 'Proceed' }] }, can_answer: true })
  }
  if (url.endsWith('/send-status')) {
    statusCalls.push(init.signal)
    return answerStatus()
  }
  if (url.endsWith('/send')) {
    posts.push({ url, body: JSON.parse(init.body), signal: init.signal, method: init.method })
    return answerPost(init)
  }
  throw new Error('unexpected fetch ' + url)
}

// Each test uses its own session: sends made from the page are kept per session.
function mount(props = {}) {
  const id = props.sessionId || 'send-' + ++seq
  render(h(SessionChat, { key: id, sessionId: id, active: true, ...props }), root)
  return id
}
const box = () => screen.getByRole('textbox', { name: 'Message' })
const sendButton = () => screen.getByRole('button', { name: 'Send' })
const type = text => fireEvent.input(box(), { target: { value: text } })

beforeEach(() => {
  root = document.body.appendChild(document.createElement('div'))
  options.requestAnimationFrame = callback => setTimeout(callback, 0)
  vi.useFakeTimers()
  posts = []
  statusCalls = []
  statusSends = []
  timelineTurns = []
  answerStatus = () => json({ sends: statusSends })
  answerPost = () => json({ send_id: 'S' + posts.length, state: 'queued', final: false, created: true }, 202)
  vi.stubGlobal('fetch', vi.fn(route))
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  mutationsEnabledSignal.value = true
  chatSendSignal.value = true
})
afterEach(() => {
  render(null, root)
  root.remove()
  options.requestAnimationFrame = originalRAF
  mutationsEnabledSignal.value = true
  chatSendSignal.value = false
  sessionsSignal.value = []
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

it('shows the composer for a local session only while mutations are on', async () => {
  mount()
  await tick()
  expect(box()).toBeVisible()
  expect(sendButton()).toBeDisabled()
  mutationsEnabledSignal.value = false
  await tick()
  expect(screen.queryByRole('textbox', { name: 'Message' })).toBeNull()
  mutationsEnabledSignal.value = true
  render(null, root)
  mount({ remoteName: 'box' })
  await tick()
  expect(screen.queryByRole('textbox', { name: 'Message' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Send' })).toBeNull()
})

it('posts the text with a client_id, clears it on 202 and shows the queued send', async () => {
  const id = mount()
  await tick()
  type('hello\nthere')
  fireEvent.click(sendButton())
  expect(box().value).toBe('hello\nthere')
  await tick()
  expect(posts).toHaveLength(1)
  expect(posts[0].method).toBe('POST')
  expect(posts[0].url).toBe('/api/sessions/' + id + '/send')
  expect(posts[0].body.text).toBe('hello\nthere')
  expect(posts[0].body.client_id).toMatch(/^[A-Za-z0-9_-]{8,64}$/)
  expect(box().value).toBe('')
  expect(root.querySelector('.chat-send .chat-user').textContent).toBe('hello\nthere')
  expect(screen.getByText(/Queued/)).toBeVisible()
})

it('keeps the text and the client_id when a send fails, and makes a new id for new text', async () => {
  mount()
  await tick()
  answerPost = () => Promise.reject(new TypeError('offline'))
  type('keep me')
  fireEvent.click(sendButton())
  await tick()
  expect(box().value).toBe('keep me')
  expect(screen.getByRole('alert').textContent).toMatch(/will not be sent twice/)

  answerPost = () => json({ error: { code: 'INTERNAL_ERROR', message: 'failed to queue message' } }, 500)
  fireEvent.click(sendButton())
  await tick()
  expect(box().value).toBe('keep me')
  expect(screen.getByRole('alert').textContent).toBe('failed to queue message')
  expect(posts[1].body.client_id).toBe(posts[0].body.client_id)

  type('keep me, edited')
  answerPost = () => json({ send_id: 'S2', state: 'queued', final: false }, 202)
  fireEvent.click(sendButton())
  await tick()
  expect(posts[2].body.client_id).not.toBe(posts[0].body.client_id)
  expect(box().value).toBe('')
  expect(screen.queryByRole('alert')).toBeNull()
  expect(posts).toHaveLength(3)
})

it('gives up on a POST after 15 s, keeps the text and never resends on its own', async () => {
  mount()
  await tick()
  answerPost = init => new Promise((_, reject) => init.signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError'))))
  type('slow')
  fireEvent.click(sendButton())
  await tick(14999)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(box().readOnly).toBe(true)
  await tick(1)
  expect(posts[0].signal.aborted).toBe(true)
  expect(box().value).toBe('slow')
  expect(box().readOnly).toBe(false)
  expect(screen.getByRole('alert').textContent).toMatch(/No answer/)
  await tick(60000)
  expect(posts).toHaveLength(1)
})

it('polls send-status while a send is unfinished and stops once it lands', async () => {
  mount()
  await tick()
  type('hi')
  fireEvent.click(sendButton())
  await tick()
  expect(statusCalls).toHaveLength(0)
  statusSends = [{ send_id: 'S1', state: 'typing', final: false, message: 'hi' }]
  await tick(2000)
  expect(statusCalls).toHaveLength(1)
  expect(screen.getByText('Sending')).toBeVisible()
  statusSends = [{ send_id: 'S1', state: 'landed', final: true, message: 'hi', landed_row_id: 'r1' }]
  await tick(2000)
  expect(statusCalls).toHaveLength(2)
  await tick(20000)
  expect(statusCalls).toHaveLength(2)
  expect(posts).toHaveLength(1)
})

it('keeps a landed send as Delivered until its row reaches the timeline', async () => {
  mount()
  await tick()
  type('hi')
  fireEvent.click(sendButton())
  await tick()
  statusSends = [{ send_id: 'S1', state: 'landed', final: true, message: 'hi', landed_row_id: 'r1' }]
  await tick(2000)
  expect(root.querySelector('.chat-send .chat-send-status').textContent).toBe('Delivered')
  timelineTurns = [{ id: 'r1', kind: 'user', body: 'hi' }]
  await tick(2000)
  expect(root.querySelector('.chat-send')).toBeNull()
  expect(screen.getByText('hi')).toBeVisible()
})

it('marks a send that drops out of send-status as unknown and stops polling for it', async () => {
  mount()
  await tick()
  type('lost')
  fireEvent.click(sendButton())
  await tick()
  statusSends = [{ send_id: 'OTHER', state: 'landed', final: true, message: 'x' }]
  await tick(2000)
  expect(statusCalls).toHaveLength(1)
  const label = root.querySelector('.chat-send .chat-send-status').textContent
  expect(label).toBe('Status unknown, check the chat')
  expect(label).not.toMatch(/Not sent/)
  await tick(20000)
  expect(statusCalls).toHaveLength(1)
})

it('treats an unreadable 202 as a failed request and reuses the client_id on retry', async () => {
  mount()
  await tick()
  answerPost = () => Promise.resolve({ ok: true, status: 202, json: async () => { throw new SyntaxError('bad json') } })
  type('maybe queued')
  fireEvent.click(sendButton())
  await tick()
  expect(box().value).toBe('maybe queued')
  expect(screen.getByRole('alert').textContent).toMatch(/will not be sent twice/)
  expect(root.querySelector('.chat-send')).toBeNull()
  answerPost = () => json({ send_id: 'S1', state: 'queued', final: false, created: false }, 202)
  fireEvent.click(sendButton())
  await tick()
  expect(posts[1].body.client_id).toBe(posts[0].body.client_id)
  expect(box().value).toBe('')
})

it('hides the composer when the settings say the server is read-only', async () => {
  mount()
  await tick()
  expect(box()).toBeVisible()
  applySettings({ webMutations: true, readOnly: true })
  await tick()
  expect(screen.queryByRole('textbox', { name: 'Message' })).toBeNull()
})

it('hides the composer unless the settings turn chat send on', async () => {
  mount()
  await tick()
  expect(box()).toBeVisible()
  applySettings({ webMutations: true })
  await tick()
  expect(screen.queryByRole('textbox', { name: 'Message' })).toBeNull()
  applySettings({ webMutations: true, chatSend: true })
  await tick()
  expect(box()).toBeVisible()
})

it('keeps a failed send with its reason and stops polling', async () => {
  mount()
  await tick()
  type('nope')
  fireEvent.click(sendButton())
  await tick()
  statusSends = [{ send_id: 'S1', state: 'failed', final: true, message: 'nope', reason: 'target not running' }]
  await tick(2000)
  expect(screen.getByText('Not sent: target not running')).toBeVisible()
  await tick(20000)
  expect(statusCalls).toHaveLength(1)
  expect(screen.getByText('Not sent: target not running')).toBeVisible()
  expect(posts).toHaveLength(1)
})

it('stops polling send-status on unmount', async () => {
  mount()
  await tick()
  type('bye')
  fireEvent.click(sendButton())
  await tick()
  statusSends = [{ send_id: 'S1', state: 'queued', final: false, message: 'bye' }]
  await tick(2000)
  expect(statusCalls).toHaveLength(1)
  render(null, root)
  await tick(20000)
  expect(statusCalls).toHaveLength(1)
  expect(statusCalls[0].aborted).toBe(true)
})

it('sends on Enter, adds a newline on Shift+Enter, and leaves Enter alone on a touch screen', async () => {
  mount()
  await tick()
  type('line')
  expect(fireEvent.keyDown(box(), { key: 'Enter', shiftKey: true })).toBe(true)
  await tick()
  expect(posts).toHaveLength(0)
  expect(fireEvent.keyDown(box(), { key: 'Enter' })).toBe(false)
  await tick()
  expect(posts).toHaveLength(1)
  expect(posts[0].body.text).toBe('line')

  vi.stubGlobal('matchMedia', query => ({ matches: query === '(pointer: coarse)' }))
  type('on a phone')
  expect(fireEvent.keyDown(box(), { key: 'Enter' })).toBe(true)
  await tick()
  expect(posts).toHaveLength(1)
  fireEvent.click(sendButton())
  await tick()
  expect(posts).toHaveLength(2)
})

const sendText = async text => {
  type(text)
  fireEvent.click(sendButton())
  await tick()
}
const labels = () => [...root.querySelectorAll('.chat-send .chat-send-status')].map(el => el.textContent)

it('does not mark a send queued during an in-flight status read as unknown', async () => {
  mount()
  await tick()
  await sendText('first')
  let finish
  answerStatus = () => new Promise(resolve => { finish = resolve })
  await tick(2000)
  expect(statusCalls).toHaveLength(1)
  await sendText('second')
  expect(labels()).toHaveLength(2)
  finish({ ok: true, status: 200, json: async () => ({ sends: [{ send_id: 'S1', state: 'queued', final: false, message: 'first' }] }) })
  await tick()
  expect(labels()).toEqual(['Queued, sends when the session is ready', 'Queued, sends when the session is ready'])
})

it('restores the real state of an unknown send when a later answer lists it', async () => {
  mount()
  await tick()
  await sendText('first')
  await sendText('second')
  statusSends = [{ send_id: 'S2', state: 'queued', final: false, message: 'second' }]
  await tick(2000)
  expect(labels()[0]).toBe('Status unknown, check the chat')
  statusSends = [
    { send_id: 'S1', state: 'typing', final: false, message: 'first' },
    { send_id: 'S2', state: 'queued', final: false, message: 'second' },
  ]
  await tick(2000)
  expect(labels()[0]).toBe('Sending')
})

it('keeps the local approval card available when chat sending is toggled', async () => {
  const id = 'local-codex'
  sessionsSignal.value = [{ type: 'session', session: { id, tool: 'codex', groupPath: 'work' } }]
  mount({ sessionId: id })
  await tick()
  const card = () => screen.getByRole('region', { name: 'Approval prompt' })
  expect(card()).toBeVisible()
  expect(box()).toBeVisible()

  chatSendSignal.value = false
  await tick()
  expect(card()).toBeVisible()
  expect(screen.queryByRole('textbox', { name: 'Message' })).toBeNull()
  expect(posts).toHaveLength(0)
})

it.each(['before', 'after'])('tracks a POST accepted %s reopening Chat', async when => {
  const sessionId = mount()
  await tick(20)
  let accept
  answerPost = () => new Promise(resolve => { accept = resolve })
  await sendText('in flight')
  render(null, root)
  if (when === 'after') {
    mount({ sessionId })
    await tick(20)
  }
  accept(json({ send_id: 'S1', state: 'queued', final: false }, 202))
  await tick(20)
  if (when === 'before') {
    mount({ sessionId })
    await tick(20)
  }
  statusSends = [{ send_id: 'S1', state: 'failed', final: true, reason: 'target stopped' }]
  await tick(2100)
  expect(labels()).toEqual(['Not sent: target stopped'])
  expect(screen.getByText('in flight')).toBeVisible()
  expect(posts).toHaveLength(1)
})

it('keeps a delivered retry visible until its timeline row arrives', async () => {
  mount()
  await tick(20)
  answerPost = () => Promise.reject(new TypeError('lost response'))
  await sendText('retry me')
  answerPost = () => json({ send_id: 'S1', state: 'landed', final: true, created: false, landed_row_id: 'r1' }, 202)
  fireEvent.click(sendButton())
  await tick(20)
  expect(posts[1].body.client_id).toBe(posts[0].body.client_id)
  expect(labels()).toEqual(['Delivered'])
  timelineTurns = [{ id: 'r1', kind: 'user', body: 'retry me' }]
  await tick(2100)
  expect(labels()).toEqual([])
  expect(screen.getByText('retry me')).toBeVisible()
  expect(statusCalls).toHaveLength(0)
})

it('retires a displayed send even after it scrolls out of the next timeline tail', async () => {
  const sessionId = mount()
  await tick(20)
  await sendText('already shown')
  statusSends = [{ send_id: 'S1', state: 'landed', final: true, landed_row_id: 'r1' }]
  timelineTurns = [{ id: 'r1', kind: 'user', body: 'already shown' }]
  await tick(2100)
  expect(labels()).toEqual([])
  expect(screen.getByText('already shown')).toBeVisible()
  render(null, root)
  timelineTurns = Array.from({ length: 60 }, (_, i) => ({ id: 'new-' + i, kind: 'user', body: 'later ' + i }))
  mount({ sessionId })
  await tick(20)
  expect(screen.getByText('later 59')).toBeVisible()
  expect(labels()).toEqual([])
  expect(screen.queryByText('already shown')).toBeNull()
})

it('recovers the row ID from status when a delivered retry omits it', async () => {
  mount()
  await tick()
  answerPost = () => Promise.reject(new TypeError('lost response'))
  await sendText('retry without row')
  answerPost = () => json({ send_id: 'S1', state: 'landed', final: true, created: false }, 202)
  fireEvent.click(sendButton())
  await tick()
  expect(posts[1].body.client_id).toBe(posts[0].body.client_id)
  expect(labels()).toEqual(['Delivered'])
  statusSends = [{ send_id: 'S1', state: 'landed', final: true, landed_row_id: 'r1' }]
  timelineTurns = [{ id: 'r1', kind: 'user', body: 'retry without row' }]
  await tick(4100)
  expect(labels()).toEqual([])
  expect(screen.getByText('retry without row')).toBeVisible()
  expect(statusCalls).toHaveLength(1)
})
