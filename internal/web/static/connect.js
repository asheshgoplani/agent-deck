// connect.js -- the standalone /connect page: tick scopes, get one block,
// Copy, Test. Talks to the owner endpoints /api/connect/*. The owner token
// (if the server has one) comes from ?token= once, is kept in memory only
// and stripped from the address bar; the token cookie covers later visits.
;(function () {
  'use strict'

  var ownerToken = ''
  try {
    var params = new URLSearchParams(window.location.search)
    ownerToken = params.get('token') || ''
    if (ownerToken) {
      params.delete('token')
      var q = params.toString()
      window.history.replaceState(null, '', window.location.pathname + (q ? '?' + q : ''))
    }
  } catch (e) { /* old browser: cookie auth still works */ }

  var $ = function (id) { return document.getElementById(id) }
  var lastToken = ''
  var lastBlock = ''

  function api(path, body) {
    var headers = { 'Accept': 'application/json' }
    if (ownerToken) headers['Authorization'] = 'Bearer ' + ownerToken
    var opts = { headers: headers, credentials: 'same-origin' }
    if (body !== undefined) {
      opts.method = 'POST'
      headers['Content-Type'] = 'application/json'
      opts.body = JSON.stringify(body)
    }
    return fetch(path, opts).then(function (r) {
      return r.json().catch(function () { return {} }).then(function (j) {
        if (!r.ok) {
          var msg = (j && j.error && (j.error.message || j.error)) || ('HTTP ' + r.status)
          if (r.status === 401) msg = 'Not signed in: open this page from the agent-deck web link (with ?token=).'
          throw new Error(msg)
        }
        return j
      })
    })
  }

  function setStatus(el, text, cls) {
    el.textContent = text
    el.className = 'status' + (cls ? ' ' + cls : '')
  }

  function copyText(text, statusEl) {
    var done = function () { setStatus(statusEl, 'Copied.', 'ok') }
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(done, function () { fallbackCopy(text, statusEl) })
    } else {
      fallbackCopy(text, statusEl)
    }
  }

  function fallbackCopy(text, statusEl) {
    var ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    var ok = false
    try { ok = document.execCommand('copy') } catch (e) { ok = false }
    document.body.removeChild(ta)
    setStatus(statusEl, ok ? 'Copied.' : 'Select the text and copy it by hand.', ok ? 'ok' : 'bad')
  }

  function renderTokens(tokens) {
    var box = $('tokens')
    box.textContent = ''
    if (!tokens || tokens.length === 0) {
      box.textContent = 'None yet.'
      return
    }
    var table = document.createElement('table')
    var head = table.insertRow()
    ;['Name', 'Assistant', 'Scopes'].forEach(function (h) {
      var th = document.createElement('th')
      th.textContent = h
      head.appendChild(th)
    })
    var reissue = []
    tokens.forEach(function (t) {
      var row = table.insertRow()
      row.insertCell().textContent = t.needs_reissue ? t.name + ' (re-issue this token)' : t.name
      row.insertCell().textContent = t.assistant
      row.insertCell().textContent = (t.scopes || []).join(', ')
      if (t.needs_reissue) reissue.push(t)
    })
    box.appendChild(table)
    // Tokens from an older agent-deck that did not record where they were
    // made: still accepted, but a later release will refuse them.
    reissue.forEach(function (t) {
      var p = document.createElement('p')
      p.className = 'reissue-notice'
      p.textContent = 'Re-issue this token: "' + t.name + '" was made by an older agent-deck and a later release will refuse it. Run: ' + t.reissue_command
      box.appendChild(p)
    })
  }

  // A short or repetitive owner token used through a proxy (Tailscale
  // Serve or Funnel): it can be guessed from other machines.
  function renderWeakTokenNotice(weak) {
    var old = document.getElementById('weak-token-notice')
    if (old) old.remove()
    if (!weak) return
    var p = document.createElement('p')
    p.id = 'weak-token-notice'
    p.className = 'reissue-notice'
    p.textContent = 'Your owner token is short or repetitive, and this server is reached through a proxy, where it can be guessed. Use a long random token: (umask 077; openssl rand -hex 32 > ~/.config/agent-deck/web-token) and restart with --token-file ~/.config/agent-deck/web-token.'
    $('tokens').parentNode.insertBefore(p, $('tokens'))
  }

  function renderAuthLockNotice(active) {
    var old = document.getElementById('auth-lock-notice')
    if (old) old.remove()
    if (!active) return
    var p = document.createElement('p')
    p.id = 'auth-lock-notice'
    p.className = 'reissue-notice'
    p.textContent = 'Someone is guessing your web token right now. Devices that have not signed in recently wait until it stops; this machine and your signed-in devices still work. Use a strong token: (umask 077; openssl rand -hex 32 > ~/.config/agent-deck/web-token) and restart with --token-file ~/.config/agent-deck/web-token.'
    $('tokens').parentNode.insertBefore(p, $('tokens'))
  }

  function selectedScopes() {
    var out = []
    document.querySelectorAll('#scopes input[type=checkbox]').forEach(function (cb) {
      if (cb.checked) out.push(cb.value)
    })
    return out
  }

  function load() {
    api('/api/connect/assistants').then(function (info) {
      $('setup-line').textContent = 'Read ' + info.setup_prompt + ' and follow it to connect yourself to agent-deck on my machine. Ask me before each step that changes anything.'

      var scopesBox = $('scopes')
      scopesBox.textContent = ''
      ;(info.scopes || []).forEach(function (sc) {
        var label = document.createElement('label')
        var cb = document.createElement('input')
        cb.type = 'checkbox'
        cb.value = sc.id
        cb.checked = !!sc.default
        if (sc.id !== 'read' && !info.write_scopes) {
          cb.disabled = true
          cb.title = 'This server is read-only'
        }
        var text = document.createElement('span')
        var b = document.createElement('strong')
        b.textContent = sc.id
        text.appendChild(b)
        text.appendChild(document.createTextNode(': ' + sc.description))
        label.appendChild(cb)
        label.appendChild(text)
        scopesBox.appendChild(label)
      })

      var kind = $('kind')
      kind.textContent = ''
      ;(info.assistants || []).forEach(function (k) {
        var opt = document.createElement('option')
        opt.value = k.id
        opt.textContent = k.label
        if (k.id === info.default) opt.selected = true
        kind.appendChild(opt)
      })
      renderTokens(info.tokens)
      renderWeakTokenNotice(info.weak_owner_token_proxied)
      renderAuthLockNotice(info.auth_lock_active)
    }).catch(function (err) {
      setStatus($('status'), err.message, 'bad')
      $('tokens').textContent = ''
      $('copy').disabled = true
    })
  }

  $('copy-setup').addEventListener('click', function () {
    copyText($('setup-line').textContent, $('setup-status'))
  })

  // KISS: no separate "create" step. Copy makes the block (a fresh token
  // with the ticked scopes) when there is none yet or the ticks changed,
  // shows it, and copies it.
  var lastKey = ''
  function formKey() {
    return [$('kind').value, $('name').value.trim(), selectedScopes().join(',')].join('|')
  }

  // makeBlock creates a token for the form as it is now. The block is
  // remembered under the form key captured here, before the request, so a
  // tick cleared while the request is pending can never be paired with the
  // broader block that comes back.
  function makeBlock() {
    var statusEl = $('status')
    var key = formKey()
    setStatus(statusEl, 'Creating token...')
    $('copy').disabled = true
    return api('/api/connect/tokens', {
      assistant: $('kind').value,
      name: $('name').value.trim(),
      scopes: selectedScopes(),
      url: window.location.origin
    }).then(function (conn) {
      lastToken = conn.token
      lastBlock = conn.block
      lastKey = key
      var pre = $('block')
      pre.textContent = conn.block
      pre.hidden = false
      $('test').disabled = false
      setStatus(statusEl, 'Token "' + conn.name + '" ready (' + conn.scopes.join(', ') + ').', 'ok')
      api('/api/connect/assistants').then(function (info) {
        if (info) renderTokens(info.tokens)
      }, function () {})
      return conn
    }).then(function (conn) {
      $('copy').disabled = false
      return conn
    }, function (err) {
      $('copy').disabled = false
      throw err
    })
  }

  $('copy').addEventListener('click', function () {
    if (lastBlock && lastKey === formKey()) {
      copyText(lastBlock, $('status'))
      return
    }
    makeBlock().then(function () {
      if (lastKey !== formKey()) {
        // The ticks changed while the token was being made: this block
        // does not match them, so it is not copied.
        setStatus($('status'), 'The ticks changed while the token was being made. Press Copy again for a block with the current ticks.', 'bad')
        return
      }
      copyText(lastBlock, $('status'))
    }).catch(function (err) {
      setStatus($('status'), err.message, 'bad')
    })
  })

  $('test').addEventListener('click', function () {
    var statusEl = $('status')
    if (!lastToken) return
    setStatus(statusEl, 'Testing...')
    api('/api/connect/test', { token: lastToken }).then(function (res) {
      if (res.ok) {
        setStatus(statusEl, 'Works: list_sessions sees ' + res.sessions + ' session(s).', 'ok')
      } else {
        setStatus(statusEl, 'Test failed: ' + res.error, 'bad')
      }
    }).catch(function (err) {
      setStatus(statusEl, 'Test failed: ' + err.message, 'bad')
    })
  })

  load()
})()
