// phoneLayout.js -- decides whether the opt-in phone layout replaces AppShell.
// The server switch is `[web] phone_view`, written into index.html as a meta
// tag. A browser can still choose the desktop layout, kept in localStorage.
import { signal, computed } from '@preact/signals'
import { apiFetch } from './api.js'
import { mutationsEnabledSignal } from './state.js'

// A phone in landscape is wider than 720px, so a short touch screen counts too.
export const PHONE_QUERY = '(max-width: 720px), (max-height: 500px) and (pointer: coarse)'
const DESKTOP_KEY = 'agentdeck.phoneDesktop'

function matchesPhone() {
  return typeof window.matchMedia === 'function' && window.matchMedia(PHONE_QUERY).matches
}

function servedPhoneView() {
  return document.querySelector('meta[name="agentdeck-phone-view"]')?.content === 'true'
}

function storedDesktop() {
  try { return localStorage.getItem(DESKTOP_KEY) === 'true' } catch (_) { return false }
}

export const phoneViewportSignal = signal(matchesPhone())
export const phoneViewSignal = signal(servedPhoneView())
export const phoneDesktopSignal = signal(storedDesktop())
export const phoneShellSignal = computed(() =>
  phoneViewSignal.value && phoneViewportSignal.value && !phoneDesktopSignal.value)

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
// A failed request is not kept, so the next phone shell mount asks again.
export function loadPhoneSettings() {
  settingsPromise ||= apiFetch('GET', '/api/settings').then(data => {
    if (typeof data?.webMutations === 'boolean') mutationsEnabledSignal.value = data.webMutations
  }, () => { settingsPromise = null })
  return settingsPromise
}
