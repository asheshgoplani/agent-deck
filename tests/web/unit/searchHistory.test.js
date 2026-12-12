// unit/searchHistory.test.js -- localStorage-backed recent Search queries.
import { describe, it, expect, beforeEach } from 'vitest'
import {
  loadSearchHistory, rememberSearchQuery, HISTORY_KEY, HISTORY_CAP,
} from '../../../internal/web/static/app/searchHistory.js'

describe('searchHistory', () => {
  beforeEach(() => {
    localStorage.removeItem(HISTORY_KEY)
  })

  it('starts empty when nothing is stored', () => {
    expect(loadSearchHistory()).toEqual([])
  })

  it('remembers a trimmed query at the front and persists it', () => {
    const next = rememberSearchQuery('  frontend  ')
    expect(next).toEqual(['frontend'])
    expect(JSON.parse(localStorage.getItem(HISTORY_KEY))).toEqual(['frontend'])
  })

  it('dedupes case-insensitively and keeps the latest casing', () => {
    rememberSearchQuery('Claude')
    const next = rememberSearchQuery('claude')
    expect(next).toEqual(['claude'])
  })

  it('moves a repeated query to the front without duplicating', () => {
    rememberSearchQuery('a')
    rememberSearchQuery('b')
    const next = rememberSearchQuery('a')
    expect(next).toEqual(['a', 'b'])
  })

  it('ignores blank queries', () => {
    expect(rememberSearchQuery('   ')).toEqual([])
    expect(localStorage.getItem(HISTORY_KEY)).toBeNull()
  })

  it(`caps history at ${HISTORY_CAP}`, () => {
    for (let i = 0; i < HISTORY_CAP + 5; i++) rememberSearchQuery(`q${i}`)
    const loaded = loadSearchHistory()
    expect(loaded).toHaveLength(HISTORY_CAP)
    expect(loaded[0]).toBe(`q${HISTORY_CAP + 4}`)
    expect(loaded[HISTORY_CAP - 1]).toBe('q5')
  })

  it('tolerates corrupt localStorage JSON', () => {
    localStorage.setItem(HISTORY_KEY, '{not-json')
    expect(loadSearchHistory()).toEqual([])
  })
})
