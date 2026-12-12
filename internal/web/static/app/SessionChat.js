import { html } from 'htm/preact'
import { signal } from '@preact/signals'
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { authHeaders } from './api.js'
import { chatRows } from './chatRows.js'
import { InputPromptCard } from './InputPromptCard.js'
import { renderMarkdown } from './miniMarkdown.js'
import { chatSendSignal, mutationsEnabledSignal } from './state.js'

function appendChanges(previous, data) {
  const byId = new Map(previous.map(row => [row.id, row]))
  for (const row of data.turns || []) byId.set(row.id, row)
  for (const patch of data.updates || []) {
    const row = byId.get(patch.id)
    if (!row) continue
    if (patch.queued === false && patch.ts) byId.delete(row.id)
    byId.set(row.id, { ...row, ...patch, meta: { ...row.meta, ...patch.meta } })
  }
  for (const id of data.removed || []) byId.delete(id)
  return [...byId.values()]
}

function Bubble({ row }) {
  if (row.type === 'assistant') return html`<div class="cc-md">${renderMarkdown(row.body || '')}</div>`
  if (row.type === 'user') return html`<div class="chat-user">${row.body}</div>`
  if (row.type === 'tool') {
    const summary = [row.title || row.kind, row.summary].filter(Boolean).join(' · ')
    if (!row.body) return html`<div class="chat-tool">${summary}</div>`
    return html`
      <details class="chat-tool">
        <summary>${summary}</summary>
        <pre>${row.body}</pre>
      </details>`
  }
  const line = (row.title || row.body || row.kind || '').split('\n')[0]
  return html`<div class="chat-note">${line}</div>`
}

const POLL_MS = 2000
const MAX_POLL_MS = 30000
const SEND_TIMEOUT_MS = 15000
const SEND_DONE = ['landed', 'failed', 'cancelled']
const sendUnfinished = send => !send.final && !send.unknown && !SEND_DONE.includes(send.state)
// The POST can finish after Chat unmounts or even after it reopens.
// Both the callback and the current view use the same local session signal.
const pageSends = new Map()
function sendsForSession(id) {
  if (!pageSends.has(id)) pageSends.set(id, signal([]))
  return pageSends.get(id)
}

// Numbers sends in the order they were queued, so a status answer is only
// trusted about sends queued before its request started.
let sendSeq = 0

function newClientId() {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
}

function sendLabel(send) {
  if (send.state === 'landed') return 'Delivered'
  if (send.unknown) return 'Status unknown, check the chat'
  if (send.state === 'failed' || send.state === 'cancelled') return 'Not sent: ' + (send.reason || send.state)
  if (send.final) return 'Sent, delivery not confirmed' + (send.reason ? ': ' + send.reason : '')
  if (send.state === 'queued') return 'Queued, sends when the session is ready'
  return 'Sending'
}

function Composer({ sendPath, onQueued }) {
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // The client_id of the text last sent without a 202. Sending the same text
  // again reuses it, so the server queues it at most once.
  const attempt = useRef(null)

  async function send() {
    if (busy || !text.trim()) return
    const message = text
    if (attempt.current?.text !== message) attempt.current = { text: message, clientId: newClientId() }
    const clientId = attempt.current.clientId
    setBusy(true)
    setError('')
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), SEND_TIMEOUT_MS)
    try {
      const res = await fetch(sendPath, {
        method: 'POST', headers: authHeaders(), signal: controller.signal,
        body: JSON.stringify({ text: message, client_id: clientId }),
      })
      const data = await res.json().catch(() => null)
      if (res.status !== 202) {
        setError(data?.error?.message || 'Send failed (HTTP ' + res.status + ').')
        return
      }
      // Without a readable answer the send may or may not be queued: keep
      // the text and its client_id so a retry gets the same record.
      if (!data?.send_id) {
        setError('Unreadable answer from the server. Send again to retry. It will not be sent twice.')
        return
      }
      attempt.current = null
      setText('')
      onQueued({ message, ...data })
    } catch {
      setError(controller.signal.aborted
        ? 'No answer from the server. Send again to retry. It will not be sent twice.'
        : 'Network error. Send again to retry. It will not be sent twice.')
    } finally {
      clearTimeout(timer)
      setBusy(false)
    }
  }

  function onKeyDown(e) {
    if (e.key !== 'Enter' || e.shiftKey || e.isComposing) return
    // On a touch screen Enter is a newline and the button sends.
    if (window.matchMedia?.('(pointer: coarse)').matches) return
    e.preventDefault()
    void send()
  }

  return html`<div class="chat-composer">
    ${error && html`<p class="chat-composer-error" role="alert">${error}</p>`}
    <div class="chat-composer-row">
      <textarea aria-label="Message" rows="2" placeholder="Message this session" value=${text} readOnly=${busy}
        onInput=${e => setText(e.currentTarget.value)} onKeyDown=${onKeyDown}/>
      <button type="button" disabled=${busy || !text.trim()} onClick=${() => void send()}>Send</button>
    </div>
  </div>`
}

export function SessionChat({ sessionId, remoteName, active }) {
  const [rows, setRows] = useState([])
  const [notice, setNotice] = useState('')
  const [waiting, setWaiting] = useState(false)
  const [visible, setVisible] = useState(document.visibilityState === 'visible')
  const sendStore = remoteName ? null : sendsForSession(sessionId)
  const sends = sendStore?.value || []
  const canSend = !remoteName && mutationsEnabledSignal.value && chatSendSignal.value
  const waitingSend = sends.some(send => sendUnfinished(send) || send.lookupRow)
  const list = useRef(null)
  const scrollAfterRender = useRef(null)
  const fillPane = useRef(null)
  const cursors = useRef({ through: '', before: '' })
  const prefix = remoteName ? '/api/remotes/' + encodeURIComponent(remoteName) : '/api'
  const path = prefix + '/sessions/' + encodeURIComponent(sessionId) + '/timeline?'
  const sendPath = '/api/sessions/' + encodeURIComponent(sessionId) + '/send'

  // A landed retry from an older server may need one status read for its row ID.
  useEffect(() => {
    if (!active || !visible || !waitingSend || remoteName) return
    const controller = new AbortController()
    let timer = null
    async function poll() {
      try {
        const asked = sendSeq
        const res = await fetch(sendPath + '-status', { headers: authHeaders(), signal: controller.signal, cache: 'no-store' })
        if (res.status === 401 || res.status === 403) return
        if (res.ok) {
          const data = await res.json()
          if (controller.signal.aborted) return
          const latest = new Map((data.sends || []).map(send => [send.send_id, send]))
          // An unfinished send the answer should list but does not can no
          // longer be followed. Its outcome is unknown, not failed. A later
          // answer that lists it again restores its real state.
          sendStore.value = sendStore.peek().map(send => {
            if (send.seq > asked) return send
            const status = latest.get(send.send_id)
            if (status) return { ...send, ...status, unknown: false, lookupRow: false }
            if (send.lookupRow) return { ...send, lookupRow: false }
            return sendUnfinished(send) ? { ...send, unknown: true } : send
          })
        }
      } catch {
        // The next poll retries.
      }
      if (!controller.signal.aborted) timer = setTimeout(poll, POLL_MS)
    }
    timer = setTimeout(poll, POLL_MS)
    return () => {
      clearTimeout(timer)
      controller.abort()
    }
  }, [active, visible, waitingSend, sendPath, remoteName])

  function queued(send) {
    const el = list.current
    if (el) scrollAfterRender.current = () => { el.scrollTop = el.scrollHeight }
    const lookupRow = send.state === 'landed' && !send.landed_row_id
    const others = sendStore.peek().filter(s => s.send_id !== send.send_id)
    sendStore.value = [...others, { ...send, seq: ++sendSeq, lookupRow }]
  }

  useEffect(() => {
    const changed = () => setVisible(document.visibilityState === 'visible')
    document.addEventListener('visibilitychange', changed)
    changed()
    return () => document.removeEventListener('visibilitychange', changed)
  }, [])

  useLayoutEffect(() => {
    const restore = scrollAfterRender.current
    if (restore) restore()
    scrollAfterRender.current = null
    fillPane.current?.()
  }, [rows])

  useLayoutEffect(() => {
    const restore = scrollAfterRender.current
    if (restore) restore()
    scrollAfterRender.current = null
  }, [sends])

  useEffect(() => {
    if (!active || !visible || notice) return
    const controller = new AbortController()
    const el = list.current
    const cursor = cursors.current
    let busy = false
    let older = false
    // Failed polls back off from 2 s to 30 s. A good read resets the delay.
    let delay = POLL_MS
    let timer = null
    let stopped = false

    async function read() {
      if (stopped || busy || controller.signal.aborted || document.visibilityState !== 'visible') return
      busy = true
      const paging = older && !!cursor.before
      const tail = !paging && !cursor.through
      const query = paging ? { before: cursor.before, limit: 60 } : tail ? { tail: 60 } : { since: cursor.through }
      let resync = false
      let failed = true
      try {
        const res = await fetch(path + new URLSearchParams(query), {
          headers: authHeaders(), signal: controller.signal, cache: 'no-store',
        })
        if (res.status === 401 || res.status === 403) {
          stopped = true
          if (!controller.signal.aborted) setNotice('Not authorized to read chat. Sign in again, then reopen Chat.')
          return
        }
        const data = await res.json()
        if (controller.signal.aborted) return
        // A new session has no transcript yet. Keep the regular pace until it does.
        if (res.status === 404 && tail) {
          failed = false
          setWaiting(true)
          return
        }
        if (!res.ok) {
          if (res.status === 409 && data.error?.code === 'RESYNC_REQUIRED' && !tail) {
            cursor.through = cursor.before = ''
            older = false
            resync = true
          } else if (res.status === 503 && data.error?.code === 'RECALL_DISABLED') {
            setNotice('To read chat, set [recall] enabled = true in config.toml.')
          } else if ((tail && res.status === 400) || res.status === 501) {
            setNotice(remoteName ? 'No chat for this remote session.' : 'No chat for this session. Use Terminal.')
          }
          return
        }
        failed = false
        setWaiting(false)
        if (tail || paging) cursor.before = data.before_cursor || ''
        if (!paging) cursor.through = data.through_cursor
        const turns = data.turns || []
        if (paging) {
          older = false
          if (!turns.length) return
          const height = el.scrollHeight
          scrollAfterRender.current = () => { el.scrollTop += el.scrollHeight - height }
          setRows(previous => [...turns, ...previous])
        } else if (tail || turns.length || data.updates?.length || data.removed?.length) {
          if (el.scrollHeight - el.scrollTop - el.clientHeight <= 64) {
            scrollAfterRender.current = () => { el.scrollTop = el.scrollHeight }
          }
          setRows(previous => tail ? turns : appendChanges(previous, data))
        }
      } catch {
        // Keep the current page and cursor. The next poll retries this read.
      } finally {
        busy = false
        // A page of older rows leaves the poll delay alone. A failed one must not hold back the since polls.
        if (!paging) delay = failed && !resync ? Math.min(delay * 2, MAX_POLL_MS) : POLL_MS
        else if (failed) older = false
        if (resync) void read()
      }
    }

    async function poll() {
      await read()
      if (!stopped && !controller.signal.aborted) timer = setTimeout(poll, delay)
    }

    function onScroll() {
      if (el.scrollTop > 0 || !cursor.before) return
      older = true
      void read()
    }

    // A first page shorter than the pane has no scroll to reach the top.
    fillPane.current = () => {
      if (!controller.signal.aborted && cursor.before && el.clientHeight > 0 && el.scrollHeight <= el.clientHeight) {
        older = true
        void read()
      }
    }
    void poll()
    el.addEventListener('scroll', onScroll)
    return () => {
      fillPane.current = null
      clearTimeout(timer)
      controller.abort()
      el.removeEventListener('scroll', onScroll)
    }
  }, [active, visible, path, notice])

  // Once the timeline owns a send, retire it even if a later tail omits it.
  useLayoutEffect(() => {
    if (!sends.length || !rows.length) return
    const rowIds = new Set(rows.map(row => row.id))
    const pending = sends.filter(send => !send.landed_row_id || !rowIds.has(send.landed_row_id))
    if (pending.length !== sends.length) sendStore.value = pending
  }, [rows, sends, sendStore])

  return html`<section ref=${list} class="session-chat" aria-label="Chat history">
    ${notice && html`<p role="status">${notice}</p>`}
    ${!notice && waiting && !rows.length && !sends.length && html`<p role="status">No messages yet.</p>`}
    ${chatRows(rows).map(row => html`<${Bubble} key=${row.id} row=${row}/>`)}
    ${sends.map(send => html`<div key=${'send-' + send.send_id} class="chat-send" data-state=${send.state}>
      <div class="chat-user">${send.message}</div>
      <p class="chat-send-status">${sendLabel(send)}</p>
    </div>`)}
  </section>
  ${!remoteName && html`<${InputPromptCard} sessionId=${sessionId} active=${active}/>`}
  ${canSend && html`<${Composer} sendPath=${sendPath} onQueued=${queued}/>`}`
}
