// The palette behind the top search box finds sessions and commands. It has
// never searched conversations, so the box must not promise that.
import { test, expect } from '@playwright/test'

test.use({ serviceWorkers: 'block' })
test.skip(({ viewport }) => (viewport?.width || 1280) !== 1280, 'sets its own window size; one project is enough')

test('the top search box promises only what it finds', async ({ page, request }) => {
  await request.post('/__fixture/reset')
  await page.setViewportSize({ width: 1920, height: 900 })
  await page.goto('/')
  await expect(page.locator('.top-search input')).toHaveAttribute('placeholder', 'Jump to session, run command…')
})
