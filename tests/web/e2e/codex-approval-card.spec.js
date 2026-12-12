// e2e/codex-approval-card.spec.js -- the Codex approval card in the Chat tab
// (#3124 step 3). The input-prompt routes are mocked, so no key reaches a pane.
import { expect, test } from '@playwright/test'

test.use({ serviceWorkers: 'block' })

const PROMPT = {
  id: 'prompt-1',
  kind: 'codex_approval',
  answerable: true,
  question: 'Would you like to run the following command?\n$ curl https://example.com/a/very/long/path/that/must/wrap/on/a/phone/screen',
  options: [
    { choice: '1', label: 'Yes, proceed (y)' },
    { choice: '2', label: "Yes, and don't ask again for commands that start with curl (p)" },
    { choice: '3', label: 'No, and tell Codex what to do differently (esc)' },
  ],
}

const timeline = route => route.fulfill({ json: {
  schema: 'agent-deck.recall.rows/v2',
  through_cursor: 'cursor',
  turns: [{ id: 'a', kind: 'assistant', body: 'Running a command' }],
} })

// mockPrompt serves PROMPT until an answer is accepted, then no prompt.
async function mockPrompt(page, id, { answer = { status: 200, json: { outcome: 'answered', option_number: 1, option_label: 'Yes, proceed (y)' } }, canAnswer = true } = {}) {
  const posts = []
  let reads = 0
  let current = PROMPT
  await page.route(`**/api/sessions/${id}/timeline?*`, timeline)
  await page.route(`**/api/sessions/${id}/input-prompt`, route => {
    reads++
    return route.fulfill({ json: { prompt: current, can_answer: canAnswer } })
  })
  await page.route(`**/api/sessions/${id}/input-prompt/choice`, route => {
    posts.push(route.request().postDataJSON())
    if (answer.status === 200) current = null
    return route.fulfill(answer)
  })
  return { posts, reads: () => reads }
}

async function setPhoneView(page) {
  await page.route(url => url.pathname === '/' || url.pathname.startsWith('/s/'), async route => {
    if (route.request().resourceType() !== 'document') return route.fallback()
    const response = await route.fetch()
    const body = (await response.text()).replace(
      '<meta name="agentdeck-phone-view" content="false"', '<meta name="agentdeck-phone-view" content="true"')
    await route.fulfill({ response, body })
  })
}

async function openDesktopChat(page, id) {
  await page.routeWebSocket(`**/ws/session/${id}*`, () => {})
  await page.addInitScript(() => localStorage.setItem('agentdeck.sessionView', 'chat'))
  await page.goto('/s/' + id)
  await expect(page.getByRole('region', { name: 'Chat history' }).getByText('Running a command')).toBeVisible()
}

test.beforeEach(async ({ request }) => {
  await request.post('/__fixture/reset')
})

test('desktop Chat tab answers a Codex approval with one tap', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) <= 720, 'desktop and tablet projects')
  const mock = await mockPrompt(page, 'sess-003')
  await openDesktopChat(page, 'sess-003')
  const card = page.getByRole('region', { name: 'Approval prompt' })
  await expect(card).toContainText('$ curl https://example.com')
  await card.getByRole('button', { name: /Yes, proceed/ }).click()
  await expect(card).toHaveCount(0)
  expect(mock.posts).toEqual([{ prompt_id: 'prompt-1', choice: '1' }])
})

test('a changed prompt says nothing was sent and is not retried', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) <= 720, 'desktop and tablet projects')
  const mock = await mockPrompt(page, 'sess-003', {
    answer: { status: 409, json: { error: { code: 'PROMPT_CHANGED', message: 'the prompt changed, nothing was sent' } } },
  })
  await openDesktopChat(page, 'sess-003')
  const card = page.getByRole('region', { name: 'Approval prompt' })
  await card.getByRole('button', { name: /No, and tell Codex/ }).click()
  await expect(card.getByRole('status')).toHaveText('The prompt changed, nothing was sent.')
  await expect.poll(mock.reads, { timeout: 8000 }).toBeGreaterThan(2)
  expect(mock.posts).toEqual([{ prompt_id: 'prompt-1', choice: '3' }])
})

test('no buttons while web mutations are off', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) <= 720, 'desktop and tablet projects')
  await page.route('**/api/settings', async route => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...(await response.json()), webMutations: false } })
  })
  const mock = await mockPrompt(page, 'sess-003', { canAnswer: false })
  await openDesktopChat(page, 'sess-003')
  const card = page.getByRole('region', { name: 'Approval prompt' })
  await expect(card).toContainText('Yes, proceed (y)')
  await expect(card.getByRole('button')).toHaveCount(0)
  expect(mock.posts).toEqual([])
})

test('a Claude session asks once, then stops when the server refuses its tool', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) <= 720, 'desktop and tablet projects')
  let reads = 0
  await page.route('**/api/sessions/sess-001/timeline?*', timeline)
  await page.route('**/api/sessions/sess-001/input-prompt', route => {
    reads++
    return route.fulfill({ status: 409, json: { error: { code: 'UNSUPPORTED', message: 'input prompts are supported for Codex sessions only' } } })
  })
  await openDesktopChat(page, 'sess-001')
  await page.waitForTimeout(6000)
  expect(reads).toBe(1)
  await expect(page.getByRole('region', { name: 'Approval prompt' })).toHaveCount(0)
})

test('a request that cannot be read in full is left to the terminal', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) <= 720, 'desktop and tablet projects')
  await page.route('**/api/sessions/sess-003/timeline?*', timeline)
  await page.route('**/api/sessions/sess-003/input-prompt', route => route.fulfill({ json: {
    prompt: { id: 'prompt-2', kind: 'codex_approval', answerable: false, question: '', options: [] }, can_answer: true,
  } }))
  await openDesktopChat(page, 'sess-003')
  const card = page.getByRole('region', { name: 'Approval prompt' })
  await expect(card).toContainText('Answer it in the terminal')
  await expect(card.getByRole('button')).toHaveCount(0)
})

test('phone Chat tab shows an approval card that fits a 375 px screen', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) > 720, 'phone project only')
  await page.setViewportSize({ width: 375, height: 812 })
  await setPhoneView(page)
  const mock = await mockPrompt(page, 'sess-003')
  await page.goto('/s/sess-003')
  const shell = page.getByTestId('phone-shell')
  await expect(shell.getByRole('region', { name: 'Chat history' }).getByText('Running a command')).toBeVisible()
  const card = shell.getByRole('region', { name: 'Approval prompt' })
  await expect(card).toBeVisible()
  const buttons = card.getByRole('button')
  await expect(buttons).toHaveCount(3)
  for (const button of await buttons.all()) {
    const box = await button.boundingBox()
    expect(box.height).toBeGreaterThanOrEqual(44)
    expect(box.x + box.width).toBeLessThanOrEqual(375)
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(375)
  await buttons.first().click()
  await expect(card).toHaveCount(0)
  expect(mock.posts).toEqual([{ prompt_id: 'prompt-1', choice: '1' }])
})
