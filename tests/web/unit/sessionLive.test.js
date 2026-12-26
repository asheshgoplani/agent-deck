import { describe, it, expect } from 'vitest'
import { lifecycleActions } from '../../../internal/web/static/app/sessionLive.js'

const row = (status, substate) => ({ status, raw: { substate } })

describe('lifecycleActions', () => {
  it('offers Stop for every live status, seen ones included', () => {
    for (const s of [row('running'), row('waiting'), row('idle', 'idle-at-empty-prompt')]) {
      expect(lifecycleActions(s)).toEqual({ stop: true, start: false })
    }
  })
  it('offers both for an idle row that may never have started', () => {
    expect(lifecycleActions(row('idle'))).toEqual({ stop: true, start: true })
  })
  it('offers Start when nothing is running', () => {
    for (const s of [row('stopped'), row('error'), row('idle', 'process-exited')]) {
      expect(lifecycleActions(s)).toEqual({ stop: false, start: true })
    }
  })
})
