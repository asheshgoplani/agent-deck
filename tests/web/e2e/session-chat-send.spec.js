// e2e/session-chat-send.spec.js -- send from the Chat tab (#3124 step 3).
// The send and send-status routes are mocked, so nothing reaches a session.
import { expect, test } from '@playwright/test'

test.use({ serviceWorkers: 'block' })

const timeline = route => route.fulfill({ json: {
  schema: 'agent-deck.recall.rows/v2',
  through_cursor: 'cursor',
  turns: [{ id: 'a', kind: 'assistant', body: 'Ready when you are' }],
} })

async function mockSend(page) {
  const posts = []
  let status = []
  let failNext = true
  await page.route('**/api/sessions/sess-001/send', async route => {
    posts.push(route.request().postDataJSON())
    if (failNext) {
      failNext = false
      return route.abort('failed')
    }
    return route.fulfill({ status: 202, json: { send_id: 'S1', state: 'queued', final: false, created: true } })
  })
  await page.route('**/api/sessions/sess-001/send-status', route => route.fulfill({ json: { sends: status } }))
  return { posts, setStatus: next => { status = next } }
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

test.beforeEach(async ({ request }) => {
  await request.post('/__fixture/reset')
})

test('desktop Chat tab sends, retries with the same client_id and shows delivery', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) <= 720, 'desktop and tablet projects')
  await page.routeWebSocket('**/ws/session/sess-001*', () => {})
  // The queue worker marks a send landed only with its timeline row, so the
  // row shows up in the timeline once the send lands.
  let landed = false
  await page.route('**/api/sessions/sess-001/timeline?*', route => landed
    ? route.fulfill({ json: { schema: 'agent-deck.recall.rows/v2', through_cursor: 'cursor2', turns: [
      { id: 'a', kind: 'assistant', body: 'Ready when you are' },
      { id: 'u1', kind: 'user', body: 'First line\nsecond line' },
    ] } })
    : timeline(route))
  const send = await mockSend(page)
  await page.goto('/s/sess-001')
  await page.getByRole('group', { name: 'Session view' }).getByRole('button', { name: 'Chat' }).click()
  await expect(page.getByRole('region', { name: 'Chat history' }).getByText('Ready when you are')).toBeVisible()

  const box = page.getByRole('textbox', { name: 'Message' })
  await box.fill('First line')
  await box.press('Shift+Enter')
  await box.pressSequentially('second line')
  await box.press('Enter')
  await expect(page.getByRole('alert')).toContainText('will not be sent twice')
  await expect(box).toHaveValue('First line\nsecond line')
  expect(send.posts).toHaveLength(1)

  await page.getByRole('button', { name: 'Send' }).click()
  await expect(box).toHaveValue('')
  expect(send.posts).toHaveLength(2)
  expect(send.posts[0].text).toBe('First line\nsecond line')
  expect(send.posts[1].client_id).toBe(send.posts[0].client_id)

  const pending = page.locator('.chat-send')
  await expect(pending).toContainText('Queued')
  send.setStatus([{ send_id: 'S1', state: 'landed', final: true, message: 'First line\nsecond line', landed_row_id: 'u1' }])
  await expect(pending).toContainText('Delivered')
  landed = true
  await expect(pending).toHaveCount(0)
  await expect(page.getByRole('region', { name: 'Chat history' }).getByText('second line')).toBeVisible()
  expect(send.posts).toHaveLength(2)
})

test('phone Chat tab shows a composer that fits a 375 px screen', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) > 720, 'phone project only')
  await page.setViewportSize({ width: 375, height: 812 })
  await setPhoneView(page)
  await page.route('**/api/sessions/sess-001/timeline?*', timeline)
  const send = await mockSend(page)
  await page.goto('/s/sess-001')
  const shell = page.getByTestId('phone-shell')
  await expect(shell.getByRole('region', { name: 'Chat history' }).getByText('Ready when you are')).toBeVisible()
  const box = shell.getByRole('textbox', { name: 'Message' })
  const button = shell.getByRole('button', { name: 'Send' })
  await expect(box).toBeVisible()
  expect((await button.boundingBox()).height).toBeGreaterThanOrEqual(44)
  expect((await box.boundingBox()).height).toBeGreaterThanOrEqual(44)
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(375)

  await box.fill('From the phone')
  await button.click()
  await expect(page.getByRole('alert')).toBeVisible()
  await button.click()
  await expect(box).toHaveValue('')
  expect(send.posts[1].client_id).toBe(send.posts[0].client_id)
  await expect(shell.locator('.chat-send')).toContainText('From the phone')
})

test('phone composer stays above the browser toolbar', async ({ page, viewport }) => {
  test.skip((viewport?.width || 1280) > 720, 'phone project only')
  await setPhoneView(page)
  await page.route('**/api/sessions/sess-001/timeline?*', timeline)
  await page.goto('/s/sess-001')
  const shell = page.getByTestId('phone-shell')
  const box = shell.getByRole('textbox', { name: 'Message' })
  await expect(box).toBeVisible()
  // On Chrome for Android 100vh is the height with the toolbars hidden, so
  // while they show, #app-root (min-height: 100vh) is taller than the visible
  // area. Headless Chromium has no toolbar, so add that difference here.
  await page.addStyleTag({ content: '#app-root { min-height: calc(100vh + 100px) }' })
  const m = await page.evaluate(() => {
    const bottom = el => Math.round(el.getBoundingClientRect().bottom)
    return {
      visible: window.innerHeight,
      root: bottom(document.getElementById('app-root')),
      shell: bottom(document.querySelector('.phone-shell')),
    }
  })
  expect(m.root).toBe(m.visible + 100)
  const composer = await box.boundingBox()
  expect(composer.y + composer.height).toBeLessThanOrEqual(m.visible)
  expect(m.shell).toBe(m.visible)
})

test('no composer while web mutations are off', async ({ page }) => {
  await page.route('**/api/settings', async route => {
    const response = await route.fetch()
    const json = { ...(await response.json()), webMutations: false }
    await route.fulfill({ response, json })
  })
  await page.route('**/api/sessions/sess-001/timeline?*', timeline)
  await page.routeWebSocket('**/ws/session/sess-001*', () => {})
  await page.addInitScript(() => localStorage.setItem('agentdeck.sessionView', 'chat'))
  await page.goto('/s/sess-001')
  await expect(page.getByRole('region', { name: 'Chat history' }).getByText('Ready when you are')).toBeVisible()
  await expect(page.getByRole('textbox', { name: 'Message' })).toHaveCount(0)
})

test('no composer while chat send is off', async ({ page }) => {
  await page.route('**/api/settings', async route => {
    const response = await route.fetch()
    const json = { ...(await response.json()), chatSend: false }
    await route.fulfill({ response, json })
  })
  await page.route('**/api/sessions/sess-001/timeline?*', timeline)
  await page.routeWebSocket('**/ws/session/sess-001*', () => {})
  await page.addInitScript(() => localStorage.setItem('agentdeck.sessionView', 'chat'))
  await page.goto('/s/sess-001')
  await expect(page.getByRole('region', { name: 'Chat history' }).getByText('Ready when you are')).toBeVisible()
  await expect(page.getByRole('textbox', { name: 'Message' })).toHaveCount(0)
})
