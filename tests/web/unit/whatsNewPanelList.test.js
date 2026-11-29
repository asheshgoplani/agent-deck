// Fix round 1, defect 2: the What's new items had no bullet markers, so long
// items ran together. Each item is a list item with a visible disc marker and
// some space between items.
import { describe, it, expect } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { render } from 'preact'
import { html } from 'htm/preact'

const css = readFileSync(resolve(import.meta.dirname, '../../../internal/web/static/app/app.css'), 'utf8')
const rule = (sel) => {
  const esc = sel.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const m = css.match(new RegExp('(?:^|\\})\\s*' + esc + '\\s*\\{([^}]*)\\}'))
  return m ? m[1] : null
}

describe("What's new items are a bulleted list", () => {
  it('renders each item as an li inside a ul', async () => {
    const { whatsNewSignal, WhatsNewPanel } = await import('../../../internal/web/static/app/version.js')
    whatsNewSignal.value = { open: true, loading: false, entries: [{ version: '1.16.41', date: '', items: ['one', 'two'] }] }
    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${WhatsNewPanel}/>`, c)
    const items = c.querySelectorAll('ul.wn-items > li[data-testid="whats-new-item"]')
    expect(items.length).toBe(2)
  })

  it('the list shows disc markers (not a flex box, which hides them)', () => {
    const ul = rule('.whats-new .wn-items')
    expect(ul).not.toBeNull()
    expect(ul).toMatch(/list-style:\s*disc/)
    expect(ul).not.toMatch(/display:\s*flex/)
    const li = rule('.whats-new .wn-items li')
    expect(li).not.toBeNull()
    expect(li).toMatch(/display:\s*list-item/)
    expect(li).toMatch(/margin-bottom:\s*\d/)
  })
})
