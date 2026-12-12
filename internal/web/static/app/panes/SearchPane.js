// panes/SearchPane.js -- Local session search.
//
// The TUI exposes "global search" (G key) across profiles. The web API
// does not have a search endpoint yet, so this pane filters the in-memory
// session list (titles + paths + tools). Adding cross-profile search would
// require a new endpoint per the parity matrix; flagged for follow-up.
//
// Focus: HTML autofocus only fires on first document load, so tab switches
// that remount this pane need an imperative focus() on mount.
//
// History: recent query strings live in localStorage (no SQLite). When the
// field is empty, arrow keys move a highlight across past keywords; Enter or
// click re-runs that search. Typing collapses the history strip.
import { html } from 'htm/preact'
import { useState, useMemo, useEffect, useRef, useCallback } from 'preact/hooks'
import { menuModelSignal } from '../dataModel.js'
import { selectSession } from '../state.js'
import { activeTabSignal } from '../uiState.js'
import { loadSearchHistory, rememberSearchQuery } from '../searchHistory.js'

export function SearchPane() {
  const { sessions } = menuModelSignal.value
  const [q, setQ] = useState('')
  const [history, setHistory] = useState(loadSearchHistory)
  const [histIndex, setHistIndex] = useState(-1)
  const inputRef = useRef(null)

  // Tab remounts this pane; autofocus alone never runs again after first load.
  useEffect(() => {
    const el = inputRef.current
    if (!el) return
    // rAF: let the click that opened the tab finish so it does not steal focus back.
    const id = requestAnimationFrame(() => {
      el.focus({ preventScroll: true })
    })
    return () => cancelAnimationFrame(id)
  }, [])

  const filtered = useMemo(() => {
    if (!q) return sessions
    const t = q.toLowerCase()
    return sessions.filter(s =>
      ((s.title || '') + ' ' + (s.path || '') + ' ' + (s.tool || '') + ' ' + (s.group || ''))
        .toLowerCase().includes(t)
    )
  }, [sessions, q])

  const commitQuery = useCallback((raw) => {
    const next = (raw || '').trim()
    setQ(next)
    setHistIndex(-1)
    if (next) setHistory(prev => rememberSearchQuery(next, prev))
  }, [])

  const onSelect = (id) => {
    if (q.trim()) setHistory(prev => rememberSearchQuery(q, prev))
    selectSession(id)
    activeTabSignal.value = 'terminal'
  }

  const onInput = (e) => {
    setQ(e.target.value)
    setHistIndex(-1)
  }

  const onKeyDown = (e) => {
    const empty = !q
    if (empty && history.length > 0 && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
      e.preventDefault()
      setHistIndex(i => {
        if (e.key === 'ArrowDown') return i < history.length - 1 ? i + 1 : 0
        return i > 0 ? i - 1 : history.length - 1
      })
      return
    }
    if (e.key === 'Enter') {
      if (empty && histIndex >= 0 && history[histIndex]) {
        e.preventDefault()
        commitQuery(history[histIndex])
        return
      }
      if (q.trim()) {
        setHistory(prev => rememberSearchQuery(q, prev))
        setHistIndex(-1)
      }
      return
    }
    if (e.key === 'Escape' && histIndex >= 0) {
      // stopPropagation: AppShell's Escape handler blurs any focused input.
      e.preventDefault()
      e.stopPropagation()
      setHistIndex(-1)
    }
  }

  const historyCollapsed = !!q
  const showHistoryChrome = history.length > 0

  return html`
    <div class="search-wrap" data-testid="search-pane">
      <div class="field">
        <label for="session-search-input">SESSION SEARCH</label>
        <input id="session-search-input" ref=${inputRef}
               placeholder="Search sessions by title, path, tool, group…"
               data-testid="search-input"
               autocomplete="off"
               aria-autocomplete="list"
               aria-controls=${showHistoryChrome ? 'search-history-list' : undefined}
               aria-activedescendant=${histIndex >= 0 ? `search-hist-${histIndex}` : undefined}
               value=${q} onInput=${onInput} onKeyDown=${onKeyDown}/>
      </div>
      ${showHistoryChrome && html`
        <div class=${`search-history ${historyCollapsed ? 'is-collapsed' : ''}`}
             data-testid="search-history"
             aria-hidden=${historyCollapsed ? 'true' : 'false'}>
          <div class="search-history-inner">
            <div class="search-history-label">RECENT</div>
            <ul id="search-history-list" class="search-history-list" role="listbox">
              ${history.map((term, i) => html`
                <li key=${term + ':' + i}
                    id=${`search-hist-${i}`}
                    role="option"
                    aria-selected=${i === histIndex ? 'true' : 'false'}
                    class=${`search-history-item ${i === histIndex ? 'is-active' : ''}`}
                    data-testid="search-history-item"
                    data-query=${term}
                    onClick=${() => commitQuery(term)}>
                  ${term}
                </li>
              `)}
            </ul>
          </div>
        </div>
      `}
      <div data-testid="search-result-count" style="font-family: var(--mono); font-size: 10.5px; color: var(--muted); letter-spacing: 0.08em;">
        ${filtered.length} MATCH${filtered.length === 1 ? '' : 'ES'} · cross-profile search not exposed via web API
      </div>
      ${filtered.map(s => html`
        <div key=${s.id} class="sr" data-testid="search-result" data-session-id=${s.id} onClick=${() => onSelect(s.id)}>
          <div class="sr-h">
            <span class="s">${s.title}</span>
            <span class="w">${s.tool || '—'} · ${s.status}</span>
          </div>
          <div class="sr-b">${s.path || s.group || ''}</div>
        </div>
      `)}
    </div>
  `
}
