// CreateSessionDialog.js -- Modal form for creating a new session.
// Restyled (PR-B) to use the bundle's `.dialog` / `.dh` / `.db` / `.df` /
// `.field` / `.seg-row` / `.btn` classes from app.css.
import { html } from 'htm/preact'
import { useState } from 'preact/hooks'
import {
  createSessionDialogSignal, mutationsEnabledSignal,
  toolFilterFallbackSignal, pickerToolsSignal, modelCatalogSignal,
} from './state.js'
import { Icon, ICONS } from './icons.js'
import { apiFetch } from './api.js'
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

// groupPicker lets the user choose the group in the dialog (the phone layout,
// where no group is selected first). onCreated gets the new session id.
export function CreateSessionDialog({ groupPicker = false, onCreated } = {}) {
  const open = createSessionDialogSignal.value
  const ctx = open || { groupPath: '', groupName: '', defaultPath: '', tool: '', modelId: '' }

  const [title, setTitle] = useState('')
  const [tool, setTool] = useState('claude')
  const [modelId, setModelId] = useState('')
  const [customModel, setCustomModel] = useState('')
  const [reasoningEffort, setReasoningEffort] = useState('')
  const [kimiPermissionMode, setKimiPermissionMode] = useState('')
  const [path, setPath] = useState('')
  const [directoryCreation, setDirectoryCreation] = useState(null)
  const [error, setError] = useState(null)
  const [submitting, setSubmitting] = useState(false)
  const [seededFor, setSeededFor] = useState(null)
  const [groupPath, setGroupPath] = useState('')
  // The folder last filled in from a group's default, so a group change only
  // replaces a folder the user did not type.
  const [autoPath, setAutoPath] = useState('')

  // Tools actually offered by the picker (operator-filtered via hidden_tools /
  // show_only_installed_tools). Computed before the seeding effect below so
  // the seed can be checked against it — see next comment.
  const shownTools = resolveCreateSessionPickerTools(pickerToolsSignal.value)
  const pickerGroups = groupPicker ? menuModelSignal.value.groups.filter(g => !g.derived).map(g => g.path) : []

  // Re-seed when the dialog opens for a different group. Keyed on groupPath so
  // SSE-driven re-renders never stomp edits the user is in the middle of, and
  // reopening on another group does not inherit the previous group's values.
  if (open && seededFor !== ctx.groupPath) {
    // Only seed a tool the picker actually shows: an operator-hidden tool
    // (e.g. `claude` filtered via hidden_tools) must never seed a selection
    // no button reflects, which used to submit an invisible/wrong tool on
    // create (review finding #2). Fall back to the first shown tool.
    const seedTool = shownTools.includes(ctx.tool) ? ctx.tool : shownTools[0]
    setTool(seedTool)
    setPath(ctx.defaultPath || '')
    setAutoPath(ctx.defaultPath || '')
    setDirectoryCreation(null)
    // A known id selects its option; an unknown one (newer than this build's
    // list) is carried as a custom id instead of silently dropped (#2388).
    const seeded = seedModelSelection(seedTool, ctx.modelId, modelCatalogSignal.value)
    setModelId(seeded.modelId)
    setCustomModel(seeded.customModel)
    setReasoningEffort('')
    setKimiPermissionMode('')
    setTitle('')
    // The picker offers no derived groups, so one of those starts on "(from folder)".
    setGroupPath(!groupPicker || pickerGroups.includes(ctx.groupPath) ? ctx.groupPath || '' : '')
    setError(null)
    setSeededFor(ctx.groupPath)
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
      const payload = { title, tool, projectPath: path }
      if (directoryCreation?.inputPath === path) {
        payload.createDir = true
        payload.createDirPaths = directoryCreation.missing
      }
      if (groupPath) payload.groupPath = groupPath
      const modelId = selectedModelId()
      if (modelId) payload.modelId = modelId
      if (effectiveEffort) payload.reasoningEffort = effectiveEffort
      if (tool === 'kimi' && kimiPermissionMode) payload.kimiPermissionMode = kimiPermissionMode
      const created = await apiFetch('POST', '/api/sessions', payload)
      // Closed or reopened while the request ran: the session exists, but the
      // user has moved on, so do not navigate to it.
      if (createSessionDialogSignal.value !== open) return
      createSessionDialogSignal.value = null
      if (created?.sessionId) onCreated?.(created.sessionId, groupPath)
    } catch (err) {
      setDirectoryCreation(null)
      setError(err.message)
    } finally {
      setSubmitting(false)
    }
  }

  function selectTool(nextTool) {
    setTool(nextTool)
    setModelId('')
    setCustomModel('')
    setReasoningEffort('')
    setKimiPermissionMode('')
  }

  function selectedModelId() {
    if (modelId === CUSTOM_MODEL) return customModel.trim()
    return modelId || ''
  }

  const close = () => (createSessionDialogSignal.value = null)
  const modelIDs = modelOptionsForTool(tool, modelCatalogSignal.value)
  const reasoningEfforts = effortOptionsForTool(tool, selectedModelId(), modelCatalogSignal.value)
  // The options change with the model (select or custom id) and with the
  // settings hydration; an effort they no longer offer is never submitted.
  const effectiveEffort = reasoningEfforts.some(e => e.value === reasoningEffort) ? reasoningEffort : ''
  const needsCustomModel = modelId === CUSTOM_MODEL
  const submitDisabled = submitting || !title || !path || (needsCustomModel && !customModel.trim())

  return html`
    <div class="overlay path-dialog-overlay" ...${backdropDismiss(close)}>
      <form class="dialog path-dialog" onClick=${e => e.stopPropagation()} onSubmit=${handleSubmit}>
        <div class="dh">
          <span class="kicker">NEW</span>
          <div class="t">New session</div>
          <button type="button" class="icon-btn" onClick=${close} aria-label="Close">
            <${Icon} d=${ICONS.x}/>
          </button>
        </div>
        <div class="db">
          ${groupPicker && html`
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
                }}>
                <option value="">(from folder)</option>
                ${pickerGroups.map(path => html`<option key=${path} value=${path}>${path}</option>`)}
              </select>
            </div>
          `}
          ${!groupPicker && ctx.groupName && html`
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
            <${PathInput} value=${path} onInput=${e => { setPath(e.target.value); setDirectoryCreation(null) }}/>
            <${DirectoryCreationOption} key=${ctx.groupPath} path=${path} refresh=${error} onChange=${setDirectoryCreation}/>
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
            ${toolFilterFallbackSignal.value && html`
              <div style="font-family: var(--mono); font-size: 11px; color: var(--tn-comment, #888);
                          margin-top: 6px;">
                No tools matched PATH; showing all. Set <code>show_only_installed_tools = false</code> to silence.
              </div>
            `}
          </div>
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
          ${tool === 'kimi' && html`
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
