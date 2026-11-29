// PhoneShell.js -- the opt-in phone layout: a session list, then one session
// as Chat or Terminal. Loaded on demand by App.js, never on first paint.
import { html } from 'htm/preact'
import { useEffect, useRef, useState } from 'preact/hooks'
import { sessionsLoadedSignal, selectedIdSignal, selectSession } from './state.js'
import { menuModelSignal, toggleGroupOpen, isGroupOpen, isGroupVisible } from './dataModel.js'
import { groupExpandedSignal } from './uiState.js'
import { useDesktopLayout } from './phoneLayout.js'
import { useLazyComponent } from './lazyModule.js'
import { installViewportInsets } from './viewportInsets.js'
import { ToastContainer } from './Toast.js'
import { ATTENTION_LABELS, attentionCount, sessionAttention } from './sessionAttention.js'

function statusLabel(session) {
  const attention = sessionAttention(session)
  return attention ? ATTENTION_LABELS[attention] : session?.status || 'unknown'
}

function StatusMarker({ session }) {
  return html`<span class="phone-status" data-state=${session.status}
    data-attention=${sessionAttention(session) || undefined}>${statusLabel(session)}</span>`
}

function SessionRow({ session, depth, nested, onOpen }) {
  return html`<button type="button" class="phone-session" data-session-id=${session.id}
    data-nested=${nested} style=${{ '--session-depth': depth }} onClick=${() => onOpen(session)}>
    <span class="phone-session-top"><strong>${session.title}</strong><${StatusMarker} session=${session}/></span>
    <span class="phone-session-meta">${session.tool}</span>
  </button>`
}

function SessionList({ onOpen }) {
  const { groups, sessions, byGroup } = menuModelSignal.value
  const expanded = groupExpandedSignal.value
  return html`<main class="phone-sessions">
    <header class="phone-header">
      <h1>Sessions</h1>
      <button type="button" onClick=${() => useDesktopLayout(true)}>Use desktop layout</button>
    </header>
    <div class="phone-list">
      ${!sessionsLoadedSignal.value && html`<p role="status">Loading sessions…</p>`}
      ${sessionsLoadedSignal.value && !sessions.length && html`<p>No sessions yet.</p>`}
      ${groups.filter(g => isGroupVisible(expanded, g.path)).map(g => {
        const open = isGroupOpen(expanded, g.path)
        const needs = attentionCount(sessions, g.path)
        const base = g.depth + 1
        return html`<section key=${g.path} class="phone-group" data-group-path=${g.path} style=${{ '--group-depth': g.depth }}>
          <button type="button" class="phone-group-heading" aria-expanded=${open} onClick=${() => toggleGroupOpen(g.path)}>
            <span class="phone-group-name"><span aria-hidden="true">${open ? '▾' : '▸'}</span> ${g.name}</span>
            <span class="phone-group-counts">
              <span>${g.sessionCount}</span>
              ${needs > 0 && html`<span class="phone-group-attention">${needs} need you</span>`}
            </span>
          </button>
          ${open && (byGroup[g.path] || []).map(s => {
            const depth = Number.isInteger(s.level) && s.level >= base ? s.level - base : 0
            return html`<${SessionRow} key=${s.id} session=${s} depth=${depth} nested=${depth > 0} onOpen=${onOpen}/>`
          })}
        </section>`
      })}
    </div>
  </main>`
}

function SessionScreen({ id, onBack }) {
  const session = menuModelSignal.value.sessions.find(s => s.id === id)
  // On a cold /s/{id} load the tool is unknown until the first session list
  // arrives, so wait for it instead of opening Chat for what may be a shell.
  const pending = !session && !sessionsLoadedSignal.value
  // A shell has no chat, so it opens straight in Terminal.
  const shell = session?.tool === 'shell'
  const [tab, setTab] = useState('chat')
  const [terminalUsed, setTerminalUsed] = useState(false)
  const terminalShown = shell || tab === 'terminal'
  // Mounted on first use, then kept: unmounting would close the WebSocket.
  const Terminal = useLazyComponent(!pending && (shell || terminalUsed), () => import('./TerminalPanel.js'), 'phoneTerminal', m => m.TerminalPanel)
  const Chat = useLazyComponent(!pending && !shell, () => import('./SessionChat.js'), 'sessionChat', m => m.SessionChat)
  const choose = next => {
    setTab(next)
    if (next === 'terminal') setTerminalUsed(true)
  }
  return html`<main class="phone-conversation">
    <header class="phone-header">
      <button type="button" class="phone-back" aria-label="Back to sessions" onClick=${onBack}>‹</button>
      <h1>${session?.title || 'Session'}</h1>
      ${session && html`<${StatusMarker} session=${session}/>`}
    </header>
    ${pending && html`<p class="phone-pending" role="status">Loading…</p>`}
    ${!pending && !shell && html`<div class="phone-tabs" role="group" aria-label="Session view">
      ${['chat', 'terminal'].map(mode => html`
        <button key=${mode} type="button" aria-pressed=${tab === mode} onClick=${() => choose(mode)}>
          ${mode === 'chat' ? 'Chat' : 'Terminal'}
        </button>`)}
    </div>`}
    ${!pending && !shell && html`<div class="phone-chat" hidden=${terminalShown}>
      ${Chat ? html`<${Chat} key=${id} sessionId=${id} active=${!terminalShown}/>` : html`<p role="status">Loading chat…</p>`}
    </div>`}
    ${Terminal && html`<div class="phone-terminal" hidden=${!terminalShown}><${Terminal}/></div>`}
  </main>`
}

export function PhoneShell() {
  const id = selectedIdSignal.value
  const openedHere = useRef(false)

  useEffect(() => {
    const controller = new AbortController()
    installViewportInsets(window, document.documentElement, controller.signal)
    return () => controller.abort()
  }, [])

  const open = session => {
    openedHere.current = true
    selectSession(session.id)
  }
  // A session opened from the list pushed /s/{id}, so Back pops it. A cold
  // load of /s/{id} has nothing to pop, so it replaces the entry instead.
  const back = () => {
    if (openedHere.current) {
      openedHere.current = false
      window.history.back()
    } else {
      window.history.replaceState(null, '', '/')
      selectSession(null)
    }
  }

  return html`<div class="phone-shell" data-testid="phone-shell">
    <div hidden=${!!id} class="phone-screen"><${SessionList} onOpen=${open}/></div>
    ${id && html`<div class="phone-screen"><${SessionScreen} key=${id} id=${id} onBack=${back}/></div>`}
    <${ToastContainer}/>
  </div>`
}
