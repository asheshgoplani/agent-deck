// unit/state.test.js -- pin the signals exported from state.js (the bridge
// layer between SSE updates and Preact components).

import { describe, it, expect } from 'vitest'

const stateModulePath = '../../../internal/web/static/app/state.js'

describe('module signals export', () => {
  it('exposes the signals that SSE updates and components share', async () => {
    const state = await import(stateModulePath)
    // These names are the parity surface between vanilla SSE handlers and
    // Preact components. Renaming any of these is a breaking change.
    const required = [
      'sessionsSignal',
      'selectedIdSignal',
      'connectionSignal',
      'settingsSignal',
      'authTokenSignal',
      'sessionCostsSignal',
      'createSessionDialogSignal',
      'confirmDialogSignal',
      'pickerToolsSignal',
    ]
    for (const name of required) {
      expect(state[name], `expected exported signal ${name}`).toBeDefined()
      expect(typeof state[name].value).not.toBe('function')
    }
  })
})
