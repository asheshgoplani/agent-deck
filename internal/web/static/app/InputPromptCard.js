import { html } from 'htm/preact'
import { useEffect, useRef, useState } from 'preact/hooks'
import { authHeaders } from './api.js'
import { menuModelSignal } from './dataModel.js'
import { mutationsEnabledSignal, readOnlySignal } from './state.js'

const POLL_MS = 2500

const MESSAGES = {
  PROMPT_CHANGED: 'The prompt changed, nothing was sent.',
  NO_PROMPT: 'The prompt is gone, nothing was sent.',
  ALREADY_ANSWERED: 'An answer was already sent to this prompt. Check the terminal.',
  ANSWER_UNCONFIRMED: 'The answer was sent, but the prompt did not clear. Check the terminal. It will not be sent again.',
  NOT_ANSWERABLE: 'This request cannot be shown in full here. Answer it in the terminal. Nothing was sent.',
  NOT_SENT: 'The answer could not be sent. Nothing reached Codex. You can try again.',
  STALE_PROMPT: 'This prompt was not read in the last few seconds, nothing was sent. Showing the current prompt.',
}

// Answers the server refused because the card's prompt is out of date. The
// card reads the prompt again at once and never resends the answer itself.
const REREAD = ['PROMPT_CHANGED', 'STALE_PROMPT']

// Tools the server answered 409 UNSUPPORTED for (not Codex-compatible). The
// menu only names a session's tool, so the server decides, once per tool and
// page load.
const unsupportedTools = new Set()

export function forgetUnsupportedTools() {
  unsupportedTools.clear()
}

// InputPromptCard shows the approval prompt on screen of a local Codex
// session and answers it with one tap. It never retries an answer on its own.
export function InputPromptCard({ sessionId, active }) {
  const tool = menuModelSignal.value.sessions.find(s => s.id === sessionId)?.tool
  const codex = !!tool && !unsupportedTools.has(tool)
  const [prompt, setPrompt] = useState(null)
  const [canAnswer, setCanAnswer] = useState(false)
  const [unsupported, setUnsupported] = useState(false)
  const [pending, setPending] = useState(false)
  const [message, setMessage] = useState('')
  const [visible, setVisible] = useState(document.visibilityState === 'visible')
  // Prompts whose answer may have reached the pane. Never answered again here.
  const attempted = useRef(new Set())
  const mounted = useRef(true)
  const readNow = useRef(null)
  const path = '/api/sessions/' + encodeURIComponent(sessionId) + '/input-prompt'

  useEffect(() => {
    mounted.current = true
    const changed = () => setVisible(document.visibilityState === 'visible')
    document.addEventListener('visibilitychange', changed)
    return () => {
      mounted.current = false
      document.removeEventListener('visibilitychange', changed)
    }
  }, [])

  useEffect(() => {
    setPrompt(null)
    setMessage('')
    setUnsupported(false)
  }, [path])

  useEffect(() => {
    if (!codex || !active || !visible || unsupported) return
    const controller = new AbortController()
    let timer = null

    // Returns false when polling should stop for this session.
    async function read() {
      try {
        const res = await fetch(path, { headers: authHeaders(), signal: controller.signal, cache: 'no-store' })
        const data = await res.json()
        if (controller.signal.aborted) return false
        if (res.status === 409 && ['UNSUPPORTED', 'UNSUPPORTED_SESSION'].includes(data.error?.code)) {
          if (data.error.code === 'UNSUPPORTED') unsupportedTools.add(tool)
          setUnsupported(true)
          return false
        }
        if (!res.ok) {
          setPrompt(null)
          return ![401, 403, 404].includes(res.status)
        }
        setPrompt(data.prompt || null)
        setCanAnswer(!!data.can_answer)
      } catch {
        if (controller.signal.aborted) return false
        setPrompt(null)
      }
      return true
    }

    async function poll() {
      if (await read()) timer = setTimeout(poll, POLL_MS)
    }

    readNow.current = () => void read()
    void poll()
    return () => {
      readNow.current = null
      clearTimeout(timer)
      controller.abort()
    }
  }, [path, tool, codex, active, visible, unsupported])

  async function choose(choice) {
    if (pending || !prompt || attempted.current.has(prompt.id)) return
    const id = prompt.id
    setPending(true)
    setMessage('')
    try {
      const res = await fetch(path + '/choice', {
        method: 'POST', headers: authHeaders(), body: JSON.stringify({ prompt_id: id, choice }),
      })
      const data = await res.json().catch(() => ({}))
      const code = data.error?.code
      // Only NOT_SENT says no key went out. Any other 5xx may have sent one.
      if (res.ok || code === 'ANSWER_UNCONFIRMED' || (res.status >= 500 && code !== 'NOT_SENT')) attempted.current.add(id)
      if (!mounted.current) return
      if (res.ok) {
        setPrompt(current => current?.id === id ? null : current)
      } else {
        setMessage(MESSAGES[code] || data.error?.message || 'The prompt could not be answered.')
        if (REREAD.includes(code)) readNow.current?.()
      }
    } catch {
      attempted.current.add(id)
      if (mounted.current) setMessage('No reply came back, so the answer may have been sent. Check the terminal. It will not be sent again.')
    } finally {
      if (mounted.current) setPending(false)
    }
  }

  if (!codex || unsupported || (!prompt && !message)) return null
  const buttons = canAnswer && mutationsEnabledSignal.value && !readOnlySignal.value
  const locked = pending || !!prompt?.answered || attempted.current.has(prompt?.id)
  return html`<section class="input-prompt-card" aria-label="Approval prompt">
    ${prompt && !prompt.answerable && html`
      <p class="input-prompt-note">Codex is waiting for an approval that cannot be shown in full here. Answer it in the terminal.</p>`}
    ${prompt?.answerable && html`
      <pre class="input-prompt-question">${prompt.question}</pre>
      ${buttons
        ? html`<div class="input-prompt-options" role="group" aria-label="Answer">
            ${prompt.options.map(option => html`<button key=${option.choice} type="button" disabled=${locked}
              onClick=${() => choose(option.choice)}>${option.choice}. ${option.label}</button>`)}
          </div>`
        : html`<ol class="input-prompt-options">
            ${prompt.options.map(option => html`<li key=${option.choice}>${option.label}</li>`)}
          </ol>
          <p class="input-prompt-note">Answer in the terminal. Answering here is off.</p>`}
      ${prompt.answered && !message && html`<p class="input-prompt-note">An answer was already sent to this prompt. Check the terminal.</p>`}
    `}
    ${message && html`<p class="input-prompt-note" role="status">${message}</p>`}
  </section>`
}
