// CreateSessionDialog.js -- Modal form for creating a new session.
// Restyled (PR-B) to use the bundle's `.dialog` / `.dh` / `.db` / `.df` /
// `.field` / `.seg-row` / `.btn` classes from app.css.
import { html } from 'htm/preact'
import { useEffect, useMemo, useState } from 'preact/hooks'
import {
  createSessionDialogSignal, mutationsEnabledSignal,
  toolFilterFallbackSignal, pickerToolsSignal, modelCatalogSignal,
  remoteFleetSignal, remoteControlEnabledSignal,
} from './state.js'
import { Icon, ICONS } from './icons.js'
import { apiFetch, authHeaders } from './api.js'
import { PathInput } from './PathInput.js'
import { backdropDismiss } from './uiState.js'
import { DirectoryCreationOption } from './DirectoryCreationOption.js'
import { displayLabelForTool, resolveCreateSessionPickerTools } from './pickerTools.js'
import {
  CUSTOM_MODEL, effortOptionsForTool, modelOptionsForTool, seedModelSelection,
} from './modelCatalog.js'
import { menuModelSignal, groupCreateDefaults } from './dataModel.js'

const KIMI_PERMISSION_MODES = [
  { value: 'always-ask', label: 'Always Ask' },
  { value: 'ask-when-needed', label: 'Ask When Needed' },
  { value: 'never-ask', label: 'Never Ask' },
]

function remoteCatalogTools(catalog, fallbackTools) {
  if (!catalog || catalog.legacy || !Array.isArray(catalog.tools) || catalog.tools.length === 0) {
    return fallbackTools
  }
  const seen = new Set()
  const tools = []
  for (const t of catalog.tools) {
    const name = t?.name ? String(t.name) : 'shell'
    if (seen.has(name)) continue
    seen.add(name)
    tools.push(name)
  }
  return tools.length > 0 ? tools : fallbackTools
}

function buildRemoteModelCatalog(catalog, fallbackCatalog) {
  if (catalog?.legacy) return {}
  if (!catalog || !Array.isArray(catalog.tools) || catalog.tools.length === 0) {
    return fallbackCatalog
  }
  const merged = { ...(fallbackCatalog || {}) }
  for (const t of catalog.tools) {
    const name = t?.name ? String(t.name) : 'shell'
    if (Array.isArray(t.models) && t.models.length > 0) {
      merged[name] = {
        models: t.models,
        reasoningEfforts: Array.isArray(t.reasoning_efforts) ? t.reasoning_efforts : [],
        modelEfforts: t.model_efforts || undefined,
      }
    }
  }
  return merged
}

// groupPicker lets the user choose the group in the dialog (the phone layout,
// where no group is selected first). onCreated gets (sessionId, groupPath, remoteName, tool).
export function CreateSessionDialog({ groupPicker = false, remotes: providedRemotes, onCreated } = {}) {
  const open = createSessionDialogSignal.value
  const ctx = open || { groupPath: '', groupName: '', defaultPath: '', tool: '', modelId: '', remoteName: '' }

  const [title, setTitle] = useState('')
  const [tool, setTool] = useState('claude')
  const [modelId, setModelId] = useState('')
  const [customModel, setCustomModel] = useState('')
  const [reasoningEffort, setReasoningEffort] = useState('')
  const [kimiPermissionMode, setKimiPermissionMode] = useState('')
  const [path, setPath] = useState('')
  const [directoryCreation, setDirectoryCreation] = useState(null)
  const [remoteCreateDir, setRemoteCreateDir] = useState(false)
  const [targetHost, setTargetHost] = useState('')
  const [account, setAccount] = useState('')
  const [userPickedTool, setUserPickedTool] = useState(false)
  const [fetchedRemotes, setFetchedRemotes] = useState([])
  const [remoteCatalogs, setRemoteCatalogs] = useState({})
  const [error, setError] = useState(null)
  const [submitting, setSubmitting] = useState(false)
  const [seededFor, setSeededFor] = useState(null)
  const [groupPath, setGroupPath] = useState('')
  const [localGroupPath, setLocalGroupPath] = useState('')
  const [remoteGroupPath, setRemoteGroupPath] = useState('')
  const [localPath, setLocalPath] = useState('')
  const [localAutoPath, setLocalAutoPath] = useState('')
  const [remotePath, setRemotePath] = useState('')
  // The folder last filled in from a group's default, so a group change only
  // replaces a folder the user did not type.
  const [autoPath, setAutoPath] = useState('')

  const remoteControlEnabled = remoteControlEnabledSignal.value

  // Load configured remotes when opened without a caller-supplied list.
  useEffect(() => {
    if (!open || !remoteControlEnabled || providedRemotes !== undefined) return
    const controller = new AbortController()
    fetch('/api/remotes', { headers: authHeaders(), signal: controller.signal, cache: 'no-store' })
      .then(r => (r.ok ? r.json() : null))
      .then(data => {
        if (!controller.signal.aborted && Array.isArray(data?.remotes)) {
          setFetchedRemotes(data.remotes)
        }
      })
      .catch(() => {})
    return () => controller.abort()
  }, [open, remoteControlEnabled, providedRemotes])

  // Load the selected remote's creation catalog (tools, models, accounts).
  useEffect(() => {
    if (!open || !remoteControlEnabled || !targetHost || Object.hasOwn(remoteCatalogs, targetHost)) return
    const controller = new AbortController()
    fetch('/api/remotes/' + encodeURIComponent(targetHost) + '/catalog', {
      headers: authHeaders(),
      signal: controller.signal,
      cache: 'no-store',
    })
      .then(r => (r.ok ? r.json() : null))
      .then(data => {
        if (!controller.signal.aborted && data) {
          setRemoteCatalogs(prev => ({ ...prev, [targetHost]: data }))
        }
      })
      .catch(() => {})
    return () => controller.abort()
  }, [open, targetHost, remoteCatalogs])

  const sharedRemotes = Array.isArray(remoteFleetSignal.value?.remotes) ? remoteFleetSignal.value.remotes : null
  const effectiveRemotes = providedRemotes !== undefined ? providedRemotes : (sharedRemotes || fetchedRemotes)
  const onlineRemotes = useMemo(
    () => (remoteControlEnabled && Array.isArray(effectiveRemotes) ? effectiveRemotes.filter(r => r && r.online && !r.stale) : []),
    [remoteControlEnabled, effectiveRemotes],
  )
  const isRemote = remoteControlEnabled && !!targetHost
  const activeRemoteCatalog = isRemote && Object.hasOwn(remoteCatalogs, targetHost) ? remoteCatalogs[targetHost] : null
  const isLegacyRemote = isRemote && !!activeRemoteCatalog?.legacy

  // Tools actually offered by the picker (operator-filtered via hidden_tools /
  // show_only_installed_tools). Computed before the seeding effect below so
  // the seed can be checked against it — see next comment.
  const localShownTools = resolveCreateSessionPickerTools(pickerToolsSignal.value)
  const shownTools = isRemote ? remoteCatalogTools(activeRemoteCatalog, localShownTools) : localShownTools
  const localModelCatalog = modelCatalogSignal.value
  const effectiveModelCatalog = useMemo(
    () => (isRemote ? buildRemoteModelCatalog(activeRemoteCatalog, localModelCatalog) : localModelCatalog),
    [isRemote, activeRemoteCatalog, localModelCatalog],
  )
  const remoteAccounts = isRemote && Array.isArray(activeRemoteCatalog?.accounts) ? activeRemoteCatalog.accounts : []
  const pickerGroups = groupPicker ? menuModelSignal.value.groups.filter(g => !g.derived).map(g => g.path) : []

  // When a remote catalog arrives and the user hasn't picked a tool yet (or
  // the seeded local tool isn't installed on that remote), adopt the remote's
  // default tool so hubs with no local agent CLIs still preselect a real tool.
  useEffect(() => {
    if (!open || !isRemote || !activeRemoteCatalog) return
    if (!userPickedTool) {
      const def = activeRemoteCatalog.defaultTool || ''
      const preferred = (def && shownTools.includes(def) ? def : shownTools.find(t => t !== 'shell')) || shownTools[0]
      if (preferred && preferred !== tool) {
        setTool(preferred)
        setModelId('')
        setCustomModel('')
        setReasoningEffort('')
        setKimiPermissionMode('')
      }
    } else if (!shownTools.includes(tool) && shownTools[0]) {
      setTool(shownTools[0])
      setModelId('')
      setCustomModel('')
      setReasoningEffort('')
      setKimiPermissionMode('')
    }
  }, [open, isRemote, activeRemoteCatalog, userPickedTool, shownTools, tool])

  // Re-seed when the dialog opens for a different group or remote host. Keyed
  // on groupPath + remoteName so SSE-driven re-renders never stomp edits the
  // user is in the middle of.
  const seedKey = `${ctx.groupPath || ''}|${ctx.remoteName || ''}`
  if (open && seededFor !== seedKey) {
    // Only seed a tool the picker actually shows: an operator-hidden tool
    // (e.g. `claude` filtered via hidden_tools) must never seed a selection
    // no button reflects, which used to submit an invisible/wrong tool on
    // create (review finding #2). Fall back to the first shown tool.
    const seedTool = localShownTools.includes(ctx.tool) ? ctx.tool : localShownTools[0]
    const initialLocalGroup = !groupPicker || pickerGroups.includes(ctx.groupPath) ? ctx.groupPath || '' : ''
    const initialRemote = remoteControlEnabled ? (ctx.remoteName || '') : ''
    setTargetHost(initialRemote)
    setAccount('')
    setUserPickedTool(false)
    setRemoteCreateDir(false)
    setTool(seedTool)
    const initialPath = ctx.defaultPath || ''
    setPath(initialPath)
    setAutoPath(initialPath)
    setLocalPath(initialPath)
    setLocalAutoPath(initialPath)
    setRemotePath('')
    setDirectoryCreation(null)
    // A known id selects its option; an unknown one (newer than this build's
    // list) is carried as a custom id instead of silently dropped (#2388).
    const seeded = seedModelSelection(seedTool, ctx.modelId, localModelCatalog)
    setModelId(seeded.modelId)
    setCustomModel(seeded.customModel)
    setReasoningEffort('')
    setKimiPermissionMode('')
    setTitle('')
    // The picker offers no derived groups, so one of those starts on "(from folder)".
    setLocalGroupPath(initialLocalGroup)
    setRemoteGroupPath('')
    setGroupPath(initialRemote ? '' : initialLocalGroup)
    setError(null)
    setSeededFor(seedKey)
  }

  // WEB-P0-4 prevention layer: when mutations are disabled (server
  // webMutations=false), do not render the dialog at all. Hooks order is
  // preserved by placing this guard AFTER all useState calls.
  if (!mutationsEnabledSignal.value) return null

  async function handleSubmit(e) {
    e.preventDefault()
    setError(null)
    setSubmitting(true)
    try {
      const selectedModel = selectedModelId()
      if (isRemote) {
        const payload = { title, tool, projectPath: path }
        if (remoteCreateDir) payload.createDir = true
        if (groupPath) payload.groupPath = groupPath
        if (account) payload.account = account
        if (!isLegacyRemote) {
          if (selectedModel) payload.modelId = selectedModel
          if (effectiveEffort) payload.reasoningEffort = effectiveEffort
          if (tool === 'kimi' && kimiPermissionMode) payload.kimiPermissionMode = kimiPermissionMode
        }
        const created = await apiFetch('POST', '/api/remotes/' + encodeURIComponent(targetHost) + '/sessions', payload)
        if (createSessionDialogSignal.value !== open) return
        createSessionDialogSignal.value = null
        if (created?.sessionId) onCreated?.(created.sessionId, groupPath, created.remoteName || targetHost, tool)
      } else {
        const payload = { title, tool, projectPath: path }
        if (directoryCreation?.inputPath === path) {
          payload.createDir = true
          payload.createDirPaths = directoryCreation.missing
        }
        if (groupPath) payload.groupPath = groupPath
        if (selectedModel) payload.modelId = selectedModel
        if (effectiveEffort) payload.reasoningEffort = effectiveEffort
        if (tool === 'kimi' && kimiPermissionMode) payload.kimiPermissionMode = kimiPermissionMode
        const created = await apiFetch('POST', '/api/sessions', payload)
        // Closed or reopened while the request ran: the session exists, but the
        // user has moved on, so do not navigate to it.
        if (createSessionDialogSignal.value !== open) return
        createSessionDialogSignal.value = null
        if (created?.sessionId) onCreated?.(created.sessionId, groupPath, '', tool)
      }
    } catch (err) {
      setDirectoryCreation(null)
      setError(err.message)
    } finally {
      setSubmitting(false)
    }
  }

  function selectTool(nextTool) {
    setUserPickedTool(true)
    setTool(nextTool)
    setModelId('')
    setCustomModel('')
    setReasoningEffort('')
    setKimiPermissionMode('')
  }

  function selectHost(nextHost) {
    if (nextHost === targetHost) return
    if (isRemote) {
      setRemoteGroupPath(groupPath)
      setRemotePath(path)
    } else {
      setLocalGroupPath(groupPath)
      setLocalPath(path)
      setLocalAutoPath(autoPath)
    }
    setTargetHost(nextHost)
    setGroupPath(nextHost ? remoteGroupPath : localGroupPath)
    setAccount('')
    setUserPickedTool(false)
    setModelId('')
    setCustomModel('')
    setReasoningEffort('')
    setKimiPermissionMode('')
    setDirectoryCreation(null)
    setRemoteCreateDir(false)
    setError(null)
    if (nextHost) {
      if (!isRemote) {
        setPath(remotePath)
        setAutoPath('')
      }
    } else {
      if (!localShownTools.includes(tool) && localShownTools[0]) {
        setTool(localShownTools[0])
      }
      setPath(localPath)
      setAutoPath(localAutoPath)
    }
  }

  function selectedModelId() {
    if (modelId === CUSTOM_MODEL) return customModel.trim()
    return modelId || ''
  }

  const close = () => (createSessionDialogSignal.value = null)
  const modelIDs = isLegacyRemote ? [] : modelOptionsForTool(tool, effectiveModelCatalog)
  const reasoningEfforts = isLegacyRemote ? [] : effortOptionsForTool(tool, selectedModelId(), effectiveModelCatalog)
  // The options change with the model (select or custom id) and with the
  // settings hydration; an effort they no longer offer is never submitted.
  const effectiveEffort = reasoningEfforts.some(e => e.value === reasoningEffort) ? reasoningEffort : ''
  const needsCustomModel = !isLegacyRemote && modelId === CUSTOM_MODEL
  const submitDisabled = submitting || !title || !path || (needsCustomModel && !customModel.trim())
  const showHostPicker = onlineRemotes.length > 0 || isRemote

  return html`
    <div class="overlay path-dialog-overlay" ...${backdropDismiss(close)}>
      <form class="dialog path-dialog" onClick=${e => e.stopPropagation()} onSubmit=${handleSubmit}>
        <div class="dh">
          <span class="kicker">NEW</span>
          <div class="t">${isRemote ? `New session on ${targetHost}` : 'New session'}</div>
          <button type="button" class="icon-btn" onClick=${close} aria-label="Close">
            <${Icon} d=${ICONS.x}/>
          </button>
        </div>
        <div class="db">
          ${showHostPicker && html`
            <div class="field">
              <label for="create-session-host-picker">HOST</label>
              <select id="create-session-host-picker" data-testid="create-session-host-picker"
                value=${targetHost} onChange=${e => selectHost(e.target.value)}>
                <option value="">Local</option>
                ${isRemote && !onlineRemotes.some(r => r.name === targetHost) && html`
                  <option key=${targetHost} value=${targetHost}>${targetHost}</option>
                `}
                ${onlineRemotes.map(r => html`
                  <option key=${r.name} value=${r.name}>${r.name}${r.latencyMs ? ` (${r.latencyMs}ms)` : ''}</option>
                `)}
              </select>
            </div>
          `}
          ${isRemote
            ? html`
              <div class="field">
                <label for="create-session-remote-group">GROUP</label>
                <input id="create-session-remote-group" data-testid="create-session-remote-group"
                  value=${groupPath} onInput=${e => { setGroupPath(e.target.value); setRemoteGroupPath(e.target.value) }} placeholder="optional (e.g. project/feature)"/>
              </div>
            `
            : groupPicker
              ? html`
                <div class="field">
                  <label for="create-session-group-picker">GROUP</label>
                  <select id="create-session-group-picker" data-testid="create-session-group-picker" value=${groupPath}
                    onChange=${e => {
                      const next = e.target.value
                      // Follow the new group's default folder unless the user typed one.
                      if (path === autoPath) {
                        const nextPath = groupCreateDefaults(next).defaultPath || ''
                        setPath(nextPath)
                        setAutoPath(nextPath)
                      }
                      setGroupPath(next)
                      setLocalGroupPath(next)
                    }}>
                    <option value="">(from folder)</option>
                    ${pickerGroups.map(path => html`<option key=${path} value=${path}>${path}</option>`)}
                  </select>
                </div>
              `
              : ctx.groupName && html`
                <div class="field">
                  <label>GROUP</label>
                  <div class="ro-value" data-testid="create-session-group">${ctx.groupName}</div>
                </div>
              `}
          <div class="field">
            <label>NAME</label>
            <input autofocus required value=${title} onInput=${e => setTitle(e.target.value)} placeholder="session-name"/>
          </div>
          <div class="field">
            <label for="create-session-path">WORKING DIR</label>
            ${isRemote
              ? html`
                <input id="create-session-path" required value=${path}
                  onInput=${e => setPath(e.target.value)} placeholder="/path/on/remote"/>
                <label style="display: flex; align-items: center; gap: 6px; margin-top: 6px; font-size: 11px; text-transform: none; letter-spacing: 0;">
                  <input type="checkbox" data-testid="create-session-remote-createdir"
                    checked=${remoteCreateDir} onChange=${e => setRemoteCreateDir(e.target.checked)}/>
                  Create folder on remote if missing
                </label>
              `
              : html`
                <${PathInput} value=${path} onInput=${e => { setPath(e.target.value); setDirectoryCreation(null) }}/>
                <${DirectoryCreationOption} key=${ctx.groupPath} path=${path} refresh=${error} onChange=${setDirectoryCreation}/>
              `}
          </div>
          <div class="field">
            <label>TOOL</label>
            <div class="seg-row">
              ${shownTools.map(t => html`
                <button type="button" key=${t}
                        class=${`seg-btn ${tool === t ? 'on' : ''}`}
                        onClick=${() => selectTool(t)}>${displayLabelForTool(t)}</button>
              `)}
            </div>
            ${!isRemote && toolFilterFallbackSignal.value && html`
              <div style="font-family: var(--mono); font-size: 11px; color: var(--tn-comment, #888);
                          margin-top: 6px;">
                No tools matched PATH; showing all. Set <code>show_only_installed_tools = false</code> to silence.
              </div>
            `}
          </div>
          ${isRemote && remoteAccounts.length > 0 && html`
            <div class="field">
              <label for="create-session-account">ACCOUNT</label>
              <select id="create-session-account" data-testid="create-session-account"
                value=${account} onChange=${e => setAccount(e.target.value)}>
                <option value="">Remote default</option>
                ${remoteAccounts.map(a => html`<option key=${a} value=${a}>${a}</option>`)}
              </select>
            </div>
          `}
          ${modelIDs.length > 0 && html`
            <div class="field">
              <label>MODEL ID</label>
              <select value=${modelId} onInput=${e => setModelId(e.target.value)}>
                <option value="">Tool default</option>
                ${modelIDs.map(m => html`
                  <option key=${m.value} value=${m.value}>${m.value} — ${m.label}</option>
                `)}
                <option value=${CUSTOM_MODEL}>Custom model ID…</option>
              </select>
            </div>
            ${needsCustomModel && html`
              <div class="field">
                <label>MODEL ID</label>
                <input required value=${customModel} onInput=${e => setCustomModel(e.target.value)} placeholder="provider/model-or-version"/>
              </div>
            `}
          `}
          ${reasoningEfforts.length > 0 && html`
            <div class="field">
              <label>REASONING EFFORT</label>
              <select value=${effectiveEffort} onInput=${e => setReasoningEffort(e.target.value)}>
                <option value="">Tool default</option>
                ${reasoningEfforts.map(effort => html`
                  <option key=${effort.value} value=${effort.value}>${effort.label} — ${effort.value}</option>
                `)}
              </select>
            </div>
          `}
          ${tool === 'kimi' && !isLegacyRemote && html`
            <div class="field">
              <label for="create-session-kimi-permission">KIMI PERMISSIONS</label>
              <select id="create-session-kimi-permission" aria-label="Kimi permission mode"
                      value=${kimiPermissionMode} onInput=${e => setKimiPermissionMode(e.target.value)}>
                <option value="">Configured default</option>
                ${KIMI_PERMISSION_MODES.map(mode => html`
                  <option key=${mode.value} value=${mode.value}>${mode.label}</option>
                `)}
              </select>
            </div>
          `}
          ${error && html`
            <div style="font-family: var(--mono); font-size: 11.5px; color: var(--tn-red); padding: 8px 10px;
                        border: 1px solid rgba(247,118,142,0.3); border-radius: 4px; background: rgba(247,118,142,0.06);">
              ${error}
            </div>
          `}
        </div>
        <div class="df">
          <button type="button" class="btn ghost" onClick=${close}>Cancel</button>
          <button type="submit" class="btn primary" disabled=${submitDisabled}>
            ${submitting ? 'Creating…' : html`Create session <span class="kbd">⏎</span>`}
          </button>
        </div>
      </form>
    </div>
  `
}
