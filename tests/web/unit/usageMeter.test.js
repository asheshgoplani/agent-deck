// The footer's per-account usage meter (feature: usage-limit meter, slice 1).
import { describe, it, expect, afterEach } from 'vitest'
import { render } from 'preact'
import { html } from 'htm/preact'
import { accountMeters, resetIn } from '../../../internal/web/static/app/usageMeter.js'

const NOW = 1_800_000_000

describe('resetIn', () => {
  it('renders the provider reset, never an invented one', () => {
    expect(resetIn(undefined, NOW)).toBe('')
    expect(resetIn(NOW - 5, NOW)).toBe('window has reset')
    expect(resetIn(NOW + 30, NOW)).toBe('resets in 1m')
    expect(resetIn(NOW + 80 * 60, NOW)).toBe('resets in 1h20m')
    expect(resetIn(NOW + 3 * 86400 + 4 * 3600, NOW)).toBe('resets in 3d4h')
  })
})

describe('accountMeters', () => {
  it('labels each window and takes the worst level', () => {
    const [m] = accountMeters([{
      name: 'personal', known: true, stale: false, updated_at: NOW - 180,
      five_hour: { percent: 82.4, resets_at: NOW + 80 * 60, level: 'warn' },
      seven_day: { percent: 40, level: 'ok' },
    }], NOW)
    expect(m.text).toBe('personal 5h 82% · 7d 40%')
    expect(m.level).toBe('warn')
    expect(m.title).toBe('personal: 5h 82.4% resets in 1h20m · 7d 40.0% · updated 3m ago')
  })
  it('marks critical and stale', () => {
    const [m] = accountMeters([{ name: 'work', known: true, stale: true, updated_at: NOW - 7200,
      five_hour: { percent: 97, level: 'critical' } }], NOW)
    expect(m.level).toBe('critical')
    expect(m.stale).toBe(true)
    expect(m.text).toBe('work 5h 97% (stale)')
  })
  it('says why an account is unknown instead of showing a number', () => {
    const [a, b] = accountMeters([
      { name: 'spare', known: false, unknown_reason: 'no_feed' },
      { name: 'other', known: true },
    ], NOW)
    expect(a).toMatchObject({ text: 'spare —', level: 'unknown' })
    expect(a.title).toContain('agent-deck hooks install')
    expect(b).toMatchObject({ text: 'other —', level: 'unknown', title: 'other: no current window' })
  })
  it('ignores a missing or malformed block', () => {
    expect(accountMeters(undefined, NOW)).toEqual([])
    expect(accountMeters([null, { known: true }], NOW)).toEqual([])
  })
})

describe('Footer usage meter', () => {
  afterEach(async () => {
    const { systemStatsSignal } = await import('../../../internal/web/static/app/state.js')
    systemStatsSignal.value = null
    document.body.innerHTML = ''
  })
  it('renders one coloured segment per account from /api/system/stats', async () => {
    const { systemStatsSignal } = await import('../../../internal/web/static/app/state.js')
    systemStatsSignal.value = { accounts: [
      { name: 'personal', known: true, stale: false, updated_at: 0, five_hour: { percent: 96, level: 'critical' } },
      { name: 'spare', known: false, unknown_reason: 'no_data' },
    ] }
    const { Footer } = await import('../../../internal/web/static/app/Footer.js')
    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${Footer}/>`, c)
    const segs = [...c.querySelectorAll('[data-testid="footer-usage"]')]
    expect(segs.map(s => s.textContent)).toEqual(['personal 5h 96%', 'spare —'])
    expect(segs[0].dataset.level).toBe('critical')
    expect(segs[0].className).toContain('lvl-critical')
    expect(segs[1].getAttribute('title')).toBe('spare: no usage data yet')
  })
  it('shows no meter when the server sends no accounts block', async () => {
    const { systemStatsSignal } = await import('../../../internal/web/static/app/state.js')
    systemStatsSignal.value = { cpu: { usage_percent: 3 } }
    const { Footer } = await import('../../../internal/web/static/app/Footer.js')
    const c = document.createElement('div')
    document.body.appendChild(c)
    render(html`<${Footer}/>`, c)
    expect(c.querySelector('[data-testid="footer-usage"]')).toBeNull()
  })
})
