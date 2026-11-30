import { h, options, render } from 'preact'
import { fireEvent, screen } from '@testing-library/preact'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { InputPromptCard } from '../../../internal/web/static/app/InputPromptCard.js'
import { mutationsEnabledSignal, readOnlySignal, sessionsSignal } from '../../../internal/web/static/app/state.js'

const prompt = (id = 'P1') => ({
  id,
  kind: 'codex_approval',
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
const setTool = tool => {
  sessionsSignal.value = [{ type: 'session', session: { id: 'one', tool, groupPath: 'work' } }]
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

it('never polls or shows for a non-Codex session', async () => {
  setTool('claude')
  shown()
  mount()
  await tick(10000)
  expect(fetch).not.toHaveBeenCalled()
  expect(card()).toBeNull()
})

it('stops polling when the server says the session is not supported', async () => {
  reply({ error: { code: 'UNSUPPORTED', message: 'no' } }, 409)
  mount()
  await tick(10000)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(card()).toBeNull()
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

it('says nothing was sent on a 409 and never retries', async () => {
  shown()
  mount()
  await tick()
  conflict('PROMPT_CHANGED')
  fireEvent.click(screen.getByRole('button', { name: /Yes, proceed/ }))
  await tick()
  expect(screen.getByRole('status')).toHaveTextContent('The prompt changed, nothing was sent')
  fetch.mockResolvedValue({ ok: true, status: 200, json: async () => ({ prompt: prompt('P2'), can_answer: true }) })
  await tick(2500)
  await tick(10000)
  expect(posts()).toHaveLength(1)
  expect(screen.getByRole('status')).toHaveTextContent('The prompt changed, nothing was sent')
  expect(screen.getByRole('button', { name: /Yes, proceed/ })).toBeEnabled()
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
