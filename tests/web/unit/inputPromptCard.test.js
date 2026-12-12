import { h, options, render } from 'preact'
import { fireEvent, screen } from '@testing-library/preact'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { InputPromptCard, forgetUnsupportedTools } from '../../../internal/web/static/app/InputPromptCard.js'
import { mutationsEnabledSignal, readOnlySignal, sessionsSignal } from '../../../internal/web/static/app/state.js'

const prompt = (id = 'P1') => ({
  id,
  kind: 'codex_approval',
  answerable: true,
  question: 'Would you like to run the following command?\n$ curl https://example.com',
  options: [
    { choice: '1', label: 'Yes, proceed (y)' },
    { choice: '3', label: 'No, and tell Codex what to do differently (esc)' },
  ],
})
const reply = (data, status = 200) => fetch.mockResolvedValueOnce({ ok: status === 200, status, json: async () => data })
const shown = (p = prompt(), canAnswer = true) => reply({ prompt: p, can_answer: canAnswer })
const conflict = code => reply({ error: { code, message: code } }, 409)
const tick = (ms = 0) => vi.advanceTimersByTimeAsync(ms)
const card = () => screen.queryByRole('region', { name: 'Approval prompt' })
const posts = () => fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
const setTool = (tool, ...more) => {
  sessionsSignal.value = [['one', tool], ...more].map(([id, t]) => ({ type: 'session', session: { id, tool: t, groupPath: 'work' } }))
}

let root
const mount = (active = true, id = 'one') => render(h(InputPromptCard, { key: id, sessionId: id, active }), root)
const originalRAF = options.requestAnimationFrame
beforeEach(() => {
  root = document.body.appendChild(document.createElement('div'))
  options.requestAnimationFrame = callback => setTimeout(callback, 0)
  vi.useFakeTimers()
  vi.stubGlobal('fetch', vi.fn())
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  setTool('codex')
  mutationsEnabledSignal.value = true
  readOnlySignal.value = false
})
afterEach(() => {
  render(null, root)
  root.remove()
  options.requestAnimationFrame = originalRAF
  sessionsSignal.value = []
  forgetUnsupportedTools()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

it('shows nothing while no prompt is showing and keeps polling', async () => {
  reply({ prompt: null, can_answer: true })
  mount()
  await tick()
  expect(card()).toBeNull()
  shown()
  await tick(2500)
  expect(card()).not.toBeNull()
  expect(screen.getByText(/\$ curl https:\/\/example\.com/)).toBeVisible()
  expect(fetch.mock.calls.map(([url]) => url)).toEqual(['/api/sessions/one/input-prompt', '/api/sessions/one/input-prompt'])
})

it('asks the server once per tool and stops for a tool it refuses', async () => {
  setTool('claude', ['two', 'claude'], ['three', 'my-codex'])
  conflict('UNSUPPORTED')
  mount()
  await tick(10000)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(card()).toBeNull()
  mount(true, 'two')
  await tick(10000)
  expect(fetch).toHaveBeenCalledTimes(1)
  // A Codex-compatible custom tool is the server's call, not the card's.
  shown()
  mount(true, 'three')
  await tick()
  expect(fetch).toHaveBeenCalledTimes(2)
  expect(screen.getByRole('button', { name: /Yes, proceed/ })).toBeVisible()
})

it('makes no request for a session the menu does not list', async () => {
  shown()
  mount(true, 'unlisted')
  await tick(10000)
  expect(fetch).not.toHaveBeenCalled()
})

it('stops for one SSH session without giving up on its tool', async () => {
  setTool('codex', ['two', 'codex'])
  conflict('UNSUPPORTED_SESSION')
  mount()
  await tick(10000)
  expect(fetch).toHaveBeenCalledTimes(1)
  shown()
  mount(true, 'two')
  await tick()
  expect(fetch).toHaveBeenCalledTimes(2)
  expect(card()).not.toBeNull()
})

it('sends a request it cannot show in full to the terminal', async () => {
  shown({ ...prompt(), answerable: false })
  mount()
  await tick()
  expect(card()).toHaveTextContent('Answer it in the terminal')
  expect(card()).not.toHaveTextContent('curl')
  expect(screen.queryAllByRole('button')).toEqual([])
})

it.each([
  ['mutations off', () => { mutationsEnabledSignal.value = false }, true],
  ['read-only', () => { readOnlySignal.value = true }, true],
  ['server cannot answer', () => {}, false],
])('shows the prompt without buttons when %s', async (_, setup, canAnswer) => {
  setup()
  shown(prompt(), canAnswer)
  mount()
  await tick()
  expect(card()).not.toBeNull()
  expect(screen.getByText('Yes, proceed (y)')).toBeVisible()
  expect(screen.queryAllByRole('button')).toEqual([])
  expect(screen.getByText(/Answer in the terminal/)).toBeVisible()
})

it('posts the prompt id and choice once, with buttons disabled while pending', async () => {
  shown()
  mount()
  await tick()
  let finish
  fetch.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  fireEvent.click(screen.getByRole('button', { name: /Yes, proceed/ }))
  await tick()
  expect(posts()).toHaveLength(1)
  const [url, init] = posts()[0]
  expect(url).toBe('/api/sessions/one/input-prompt/choice')
  expect(JSON.parse(init.body)).toEqual({ prompt_id: 'P1', choice: '1' })
  for (const button of screen.getAllByRole('button')) expect(button).toBeDisabled()
  fireEvent.click(screen.getByRole('button', { name: /No, and tell/ }))
  expect(posts()).toHaveLength(1)
  finish({ ok: true, status: 200, json: async () => ({ outcome: 'answered', option_number: 1 }) })
  await tick()
  expect(card()).toBeNull()
  expect(posts()).toHaveLength(1)
})

it.each([
  ['PROMPT_CHANGED', 'The prompt changed, nothing was sent'],
  ['STALE_PROMPT', 'not read in the last few seconds, nothing was sent'],
])('on %s says nothing was sent, reads the prompt again at once and never retries', async (code, text) => {
  shown()
  mount()
  await tick()
  fetch.mockResolvedValue({ ok: true, status: 200, json: async () => ({ prompt: prompt('P2'), can_answer: true }) })
  conflict(code)
  fireEvent.click(screen.getByRole('button', { name: /Yes, proceed/ }))
  await tick()
  expect(screen.getByRole('status')).toHaveTextContent(text)
  // GET, the refused POST, then a GET right away, before the next poll.
  expect(fetch.mock.calls.map(([url, init]) => (init?.method || 'GET') + ' ' + url)).toEqual([
    'GET /api/sessions/one/input-prompt',
    'POST /api/sessions/one/input-prompt/choice',
    'GET /api/sessions/one/input-prompt',
  ])
  expect(screen.getByRole('button', { name: /Yes, proceed/ })).toBeEnabled()
  await tick(10000)
  expect(posts()).toHaveLength(1)
  expect(screen.getByRole('status')).toHaveTextContent(text)
})

it('locks a prompt whose answer was not confirmed', async () => {
  fetch.mockResolvedValue({ ok: true, status: 200, json: async () => ({ prompt: prompt(), can_answer: true }) })
  mount()
  await tick()
  conflict('ANSWER_UNCONFIRMED')
  fireEvent.click(screen.getByRole('button', { name: /Yes, proceed/ }))
  await tick()
  expect(screen.getByRole('status')).toHaveTextContent('It will not be sent again')
  await tick(2500)
  for (const button of screen.getAllByRole('button')) expect(button).toBeDisabled()
  fireEvent.click(screen.getByRole('button', { name: /No, and tell/ }))
  await tick()
  expect(posts()).toHaveLength(1)
})

it.each([
  ['NOT_SENT', false, 'You can try again'],
  ['INTERNAL_ERROR', true, 'INTERNAL_ERROR'],
])('after a 500 %s the buttons are locked: %s', async (code, locked, text) => {
  fetch.mockResolvedValue({ ok: true, status: 200, json: async () => ({ prompt: prompt(), can_answer: true }) })
  mount()
  await tick()
  reply({ error: { code, message: code } }, 500)
  fireEvent.click(screen.getByRole('button', { name: /Yes, proceed/ }))
  await tick()
  expect(screen.getByRole('status')).toHaveTextContent(text)
  await tick(2500)
  for (const button of screen.getAllByRole('button')) expect(button.disabled).toBe(locked)
  fireEvent.click(screen.getByRole('button', { name: /Yes, proceed/ }))
  await tick()
  expect(posts()).toHaveLength(locked ? 1 : 2)
})

it('pauses while hidden or inactive and stops polling on unmount', async () => {
  fetch.mockImplementation(() => new Promise(() => {}))
  mount()
  await tick()
  expect(fetch).toHaveBeenCalledTimes(1)
  const signal = fetch.mock.calls[0][1].signal
  mount(false)
  await tick()
  expect(signal.aborted).toBe(true)
  await tick(10000)
  expect(fetch).toHaveBeenCalledTimes(1)

  fetch.mockReset()
  fetch.mockResolvedValue({ ok: true, status: 200, json: async () => ({ prompt: null, can_answer: true }) })
  mount()
  await tick()
  expect(fetch).toHaveBeenCalledTimes(1)
  const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
  fireEvent(document, new Event('visibilitychange'))
  await tick(10000)
  expect(fetch).toHaveBeenCalledTimes(1)

  visibility.mockReturnValue('visible')
  fireEvent(document, new Event('visibilitychange'))
  await tick()
  expect(fetch).toHaveBeenCalledTimes(2)
  render(null, root)
  await tick(10000)
  expect(fetch).toHaveBeenCalledTimes(2)
})
