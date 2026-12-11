// unit/terminalPlainLinks.test.js -- plain-text URLs in the web terminal (#3475).
//
// xterm's linkHandler only sees OSC 8 hyperlinks. A bare https:// or file://
// URL printed by a session (Claude Code writes bare URLs in replies) was not
// clickable. terminalLinks.js now registers a link provider that finds plain
// http(s) and file URLs in the buffer and hands them to the same handler, so
// they go through the same openTerminalLink policy as OSC 8 links. No other
// scheme is ever turned into a link.

import { describe, it, expect, vi } from 'vitest'

const load = () => import('../../../internal/web/static/app/terminalLinks.js')

describe('findPlainUrls', () => {
  const urls = async (text) => (await load()).findPlainUrls(text).map((m) => m.url)

  it('finds a bare https URL and its offsets', async () => {
    const { findPlainUrls } = await load()
    const text = 'see https://example.com/docs for more'
    expect(findPlainUrls(text)).toEqual([{ start: 4, end: 28, url: 'https://example.com/docs' }])
  })

  it('finds http, https and file URLs', async () => {
    expect(await urls('a http://x.test/a b HTTPS://Y.test/b c file:///home/me/r.md'))
      .toEqual(['http://x.test/a', 'HTTPS://Y.test/b', 'file:///home/me/r.md'])
  })

  it('keeps percent-encoded spaces in the match', async () => {
    expect(await urls('open file:///Users/me/projects/my%20notes.md now'))
      .toEqual(['file:///Users/me/projects/my%20notes.md'])
  })

  it('drops trailing sentence punctuation', async () => {
    expect(await urls('Done: https://example.com/a.')).toEqual(['https://example.com/a'])
    expect(await urls('see https://example.com/a, then')).toEqual(['https://example.com/a'])
    expect(await urls('really https://example.com/a?!')).toEqual(['https://example.com/a'])
    expect(await urls('"https://example.com/q"')).toEqual(['https://example.com/q'])
    expect(await urls('见 https://example.com/a。')).toEqual(['https://example.com/a'])
  })

  it('drops an unbalanced closing bracket but keeps a balanced one', async () => {
    expect(await urls('(see https://example.com/a)')).toEqual(['https://example.com/a'])
    expect(await urls('[link](https://example.com/b)')).toEqual(['https://example.com/b'])
    expect(await urls('https://en.wikipedia.org/wiki/Foo_(bar)')).toEqual(['https://en.wikipedia.org/wiki/Foo_(bar)'])
    expect(await urls('http://[::1]:8420/x')).toEqual(['http://[::1]:8420/x'])
  })

  it('stops at quotes, angle brackets and backticks', async () => {
    expect(await urls('<https://example.com/a>')).toEqual(['https://example.com/a'])
    expect(await urls('`https://example.com/a`')).toEqual(['https://example.com/a'])
    expect(await urls("href='https://example.com/a'")).toEqual(['https://example.com/a'])
  })

  it('never links another scheme', async () => {
    expect(await urls('javascript://example.com/%0aalert(1)')).toEqual([])
    expect(await urls('data://text/html,<b>x</b>')).toEqual([])
    expect(await urls('javascript:alert(1) data:text/html,x vbscript:x ftp://h/x')).toEqual([])
    expect(await urls('blob:https://example.com/uuid')).toEqual(['https://example.com/uuid'])
  })

  it('does not start a match inside a longer word', async () => {
    expect(await urls('xhttps://example.com/a')).toEqual([])
    expect(await urls('notfile:///etc/hosts')).toEqual([])
  })

  it('trims a long run of trailing brackets in linear time', async () => {
    const { findPlainUrls } = await load()
    const text = 'https://example.com/a' + ')'.repeat(40000) + '.'.repeat(40000)
    const t0 = performance.now()
    expect(findPlainUrls(text).map((m) => m.url)).toEqual(['https://example.com/a'])
    expect(performance.now() - t0).toBeLessThan(500)
  })

  it('needs something after the scheme', async () => {
    expect(await urls('https:// and file://')).toEqual([])
    expect(await urls('https://.')).toEqual([])
  })
})

// A minimal stand-in for xterm's IBuffer: rows of strings, each cell one char,
// with optional wide chars written as { ch, w: 2 } followed by a '' cell.
function fakeTerminal(rows, cols = 40) {
  const lines = rows.map((row) => {
    const spec = typeof row === 'string' ? { text: row, wrapped: false } : row
    const cells = []
    for (const c of spec.cells || [...spec.text]) {
      if (typeof c === 'object') {
        cells.push({ ch: c.ch, w: 2 })
        cells.push({ ch: '', w: 0 })
      } else {
        cells.push({ ch: c, w: 1 })
      }
    }
    while (cells.length < cols) cells.push({ ch: '', w: 1 })
    return {
      isWrapped: !!spec.wrapped,
      length: cols,
      getCell: (x) => cells[x] && { getChars: () => cells[x].ch, getWidth: () => cells[x].w },
      translateToString: () => cells.map((c) => c.ch || (c.w ? ' ' : '')).join(''),
    }
  })
  const active = { length: lines.length, getLine: (y) => lines[y] }
  return { cols, buffer: { active } }
}

function provide(provider, y) {
  return new Promise((resolve) => provider.provideLinks(y, resolve))
}

describe('createPlainUrlLinkProvider', () => {
  it('links a plain https URL with 1-based inclusive ranges', async () => {
    const { createPlainUrlLinkProvider } = await load()
    const term = fakeTerminal(['$ echo', 'see https://example.com/d ok'])
    const provider = createPlainUrlLinkProvider(term, { activate: vi.fn() })
    const links = await provide(provider, 2)
    expect(links).toHaveLength(1)
    expect(links[0].text).toBe('https://example.com/d')
    expect(links[0].range).toEqual({ start: { x: 5, y: 2 }, end: { x: 25, y: 2 } })
  })

  it('reports no links for a line without URLs', async () => {
    const { createPlainUrlLinkProvider } = await load()
    const provider = createPlainUrlLinkProvider(fakeTerminal(['nothing here']), { activate: vi.fn() })
    expect(await provide(provider, 1)).toBeUndefined()
  })

  it('routes activate, hover and leave through the terminal link handler', async () => {
    const { createPlainUrlLinkProvider, createTerminalLinkHandler } = await load()
    const open = vi.fn()
    const handler = createTerminalLinkHandler({ open })
    const provider = createPlainUrlLinkProvider(fakeTerminal(['file:///home/me/r.md']), handler)
    const [link] = await provide(provider, 1)
    const ev = new MouseEvent('mousemove')
    link.hover(ev, link.text)
    // Cmd-click in a mouse-capturing pane (#2675) reads hoveredLink.
    expect(handler.hoveredLink).toBe('file:///home/me/r.md')
    link.activate(new MouseEvent('click'), link.text)
    expect(open).toHaveBeenCalledWith('file:///home/me/r.md')
    link.leave(ev, link.text)
    expect(handler.hoveredLink).toBe('')
  })

  it('follows a URL across a soft-wrapped line from either row', async () => {
    const { createPlainUrlLinkProvider } = await load()
    const term = fakeTerminal([
      'go https://example.com/aaaa',
      { text: 'bbbb/cc done', wrapped: true },
    ], 27)
    const provider = createPlainUrlLinkProvider(term, { activate: vi.fn() })
    for (const y of [1, 2]) {
      const links = await provide(provider, y)
      expect(links).toHaveLength(1)
      expect(links[0].text).toBe('https://example.com/aaaabbbb/cc')
      expect(links[0].range).toEqual({ start: { x: 4, y: 1 }, end: { x: 7, y: 2 } })
    }
  })

  it('does not join a URL to the next row when that row is not a wrap', async () => {
    const { createPlainUrlLinkProvider } = await load()
    const term = fakeTerminal(['go https://example.com/aaaa', 'bbbb'], 27)
    const provider = createPlainUrlLinkProvider(term, { activate: vi.fn() })
    const [link] = await provide(provider, 1)
    expect(link.text).toBe('https://example.com/aaaa')
    expect(await provide(provider, 2)).toBeUndefined()
  })

  it('maps columns past wide characters', async () => {
    const { createPlainUrlLinkProvider } = await load()
    const term = fakeTerminal([{ cells: [{ ch: '日' }, { ch: '本' }, ' ', ...'https://e.test/x'] }])
    const provider = createPlainUrlLinkProvider(term, { activate: vi.fn() })
    const [link] = await provide(provider, 1)
    expect(link.text).toBe('https://e.test/x')
    expect(link.range).toEqual({ start: { x: 6, y: 1 }, end: { x: 21, y: 1 } })
  })

  it('only offers links that touch the requested row', async () => {
    const { createPlainUrlLinkProvider } = await load()
    const term = fakeTerminal(['https://a.test/1 https://b.test/2', 'plain'])
    const provider = createPlainUrlLinkProvider(term, { activate: vi.fn() })
    expect((await provide(provider, 1)).map((l) => l.text)).toEqual(['https://a.test/1', 'https://b.test/2'])
    expect(await provide(provider, 2)).toBeUndefined()
  })
})
