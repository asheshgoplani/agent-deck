// phoneLayout.js -- decides whether the opt-in phone layout replaces AppShell.
// The server switch is `[web] phone_view` (GET /api/settings phoneView), read
// once. A browser can still choose the desktop layout, kept in localStorage.
import { signal, computed } from '@preact/signals'
import { apiFetch } from './api.js'
import { mutationsEnabledSignal } from './state.js'

// A phone in landscape is wider than 720px, so a short touch screen counts too.
export const PHONE_QUERY = '(max-width: 720px), (max-height: 500px) and (pointer: coarse)'
const DESKTOP_KEY = 'agentdeck.phoneDesktop'

function matchesPhone() {
  return typeof window.matchMedia === 'function' && window.matchMedia(PHONE_QUERY).matches
}

function storedDesktop() {
  try { return localStorage.getItem(DESKTOP_KEY) === 'true' } catch (_) { return false }
}

export const phoneViewportSignal = signal(matchesPhone())
// null until /api/settings answers.
export const phoneViewSignal = signal(null)
export const phoneDesktopSignal = signal(storedDesktop())
export const phoneShellSignal = computed(() =>
  phoneViewSignal.value === true && phoneViewportSignal.value && !phoneDesktopSignal.value)

export function useDesktopLayout(value) {
  phoneDesktopSignal.value = value
  try { localStorage.setItem(DESKTOP_KEY, String(value)) } catch (_) {}
}

export function observePhoneViewport() {
  if (typeof window.matchMedia !== 'function') return () => {}
  const media = window.matchMedia(PHONE_QUERY)
  const update = () => { phoneViewportSignal.value = media.matches }
  update()
  media.addEventListener?.('change', update)
  return () => media.removeEventListener?.('change', update)
}

let settingsPromise = null

// AppShell reads /api/settings on its own. The phone shell does not mount
// AppShell, so the one mutation gate group toggles need is hydrated here.
export function loadPhoneView() {
  settingsPromise ||= apiFetch('GET', '/api/settings').then(data => {
    if (typeof data?.webMutations === 'boolean') mutationsEnabledSignal.value = data.webMutations
    phoneViewSignal.value = data?.phoneView === true
  }, () => { phoneViewSignal.value = false })
  return settingsPromise
}
