// unit/sseWake.test.js -- wake decisions for the app's EventSource streams:
// which streams to recycle on wake, and how long a hidden tab must have been
// hidden before an OPEN stream is treated as stale (shorter on touch devices).
import { describe, it, expect } from 'vitest'

import { shouldRecycleSSESource, isHiddenHideStale, SSE_YOUNG_STREAM_MS } from '../../../internal/web/static/app/sseWake.js'

describe('sseWake.js: mobile vs desktop wake decisions', () => {
  it('recycles old CONNECTING, disconnected menu, or forced sources, never CLOSED, healthy OPEN or young CONNECTING', () => {
    const young = SSE_YOUNG_STREAM_MS - 1
    expect(shouldRecycleSSESource({ readyState: 0 }, { kind: 'menu', connectionState: 'connected', ageMs: SSE_YOUNG_STREAM_MS })).toBe(true)
    // A stream that has just started survives a quick tab switch, or visibilitychange then online.
    expect(shouldRecycleSSESource({ readyState: 0 }, { kind: 'menu', connectionState: 'connecting', ageMs: young })).toBe(false)
    expect(shouldRecycleSSESource({ readyState: 0 }, { kind: 'command-center', connectionState: 'connected', ageMs: young })).toBe(false)
    expect(shouldRecycleSSESource({ readyState: 1 }, { kind: 'menu', connectionState: 'disconnected' })).toBe(true)
    expect(shouldRecycleSSESource({ readyState: 1 }, { kind: 'menu', connectionState: 'connected', force: false })).toBe(false)
    expect(shouldRecycleSSESource({ readyState: 1 }, { kind: 'menu', connectionState: 'connected', force: true })).toBe(true)
    expect(shouldRecycleSSESource({ readyState: 2 }, { kind: 'menu', connectionState: 'disconnected', force: true })).toBe(false)
  })

  it('a visible online wake replaces OPEN streams that still say connected, unless they are young', () => {
    const online = { connectionState: 'connected', replaceOpen: true, ageMs: SSE_YOUNG_STREAM_MS }
    expect(shouldRecycleSSESource({ readyState: 1 }, { ...online, kind: 'menu' })).toBe(true)
    expect(shouldRecycleSSESource({ readyState: 1 }, { ...online, kind: 'command-center' })).toBe(true)
    expect(shouldRecycleSSESource({ readyState: 0 }, { ...online, kind: 'menu' })).toBe(true)
    expect(shouldRecycleSSESource({ readyState: 1 }, { ...online, kind: 'menu', ageMs: SSE_YOUNG_STREAM_MS - 1 })).toBe(false)
    expect(shouldRecycleSSESource({ readyState: 0 }, { ...online, kind: 'command-center', ageMs: SSE_YOUNG_STREAM_MS - 1 })).toBe(false)
    expect(shouldRecycleSSESource({ readyState: 2 }, { ...online, kind: 'menu' })).toBe(false)
  })

  it('uses 15s threshold on coarse-pointer mobile and 120s on desktop', () => {
    expect(isHiddenHideStale(14999, true)).toBe(false)
    expect(isHiddenHideStale(15000, true)).toBe(true)
    expect(isHiddenHideStale(15000, false)).toBe(false)
    expect(isHiddenHideStale(120000, false)).toBe(true)
  })
})
