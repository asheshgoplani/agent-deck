/*
 * Early-access form for agent-deck.com. No trackers, no cookies, no storage, no
 * third-party scripts. The answers are POSTed (form-encoded, no credentials) straight to
 * the provider set in hugo.toml (params.earlyAccess.action, rendered into the form's
 * data-action); the provider sends the confirmation email (double opt-in) and stores
 * them. The request is "no-cors", so the page cannot read the provider's reply and shows
 * its own "check your inbox" message. The page's Content-Security-Policy allows sending
 * to that provider's origin only; this script also refuses any host it has no adapter for.
 *
 * Every input carries a logical data-key (email, name, company, role, use_case,
 * harnesses, platform, honeypot). The adapter for the provider gives each key the
 * field name that provider expects.
 */
(function () {
  'use strict';

  var ADAPTERS = {
    mailerlite: {
      label: 'MailerLite (EU)',
      hosts: ['assets.mailerlite.com', 'app.mailerlite.com', 'landing.mailerlite.com'],
      // Default fields: email, name, company. Create the text fields role, use_case,
      // harnesses and platform in MailerLite (Subscribers > Fields) with these keys.
      name: function (key) { return 'fields[' + key + ']'; },
      hidden: { 'ml-submit': '1', 'anticsrf': 'true' }
    },
    buttondown: {
      label: 'Buttondown',
      hosts: ['buttondown.com', 'buttondown.email'],
      name: function (key) { return key === 'email' ? 'email' : 'metadata__' + key; },
      hidden: { tag: 'early-access' }
    },
    formspree: {
      label: 'Formspree',
      hosts: ['formspree.io'],
      name: function (key) { return key; },
      hidden: { _subject: 'Agent Deck early access' },
      honeypot: '_gotcha'
    }
  };

  function pickAdapter(url) {
    var host = url.hostname.toLowerCase();
    for (var id in ADAPTERS) {
      if (ADAPTERS[id].hosts.some(function (h) { return host === h || host.slice(-(h.length + 1)) === '.' + h; })) {
        return ADAPTERS[id];
      }
    }
    return null;
  }

  function start() {
    var form = document.getElementById('ea-form');
    var closed = document.getElementById('ea-closed');
    if (!form) return;
    var raw = String(form.getAttribute('data-action') || '').trim();
    if (!raw || form.getAttribute('data-privacy-ready') !== 'true') return;  // off: "opens soon" stays
    var url;
    try { url = new URL(raw); } catch (e) { return; }
    if (url.protocol !== 'https:') return;

    var adapter = pickAdapter(url);
    if (!adapter) return;                                     // not a supported provider
    form.action = url.href;
    form.removeAttribute('target');
    document.getElementById('ea-provider').textContent = adapter.label;

    var inputs = form.querySelectorAll('[data-key]');
    Array.prototype.forEach.call(inputs, function (el) {
      var key = el.getAttribute('data-key');
      if (key === 'honeypot') {
        if (adapter.honeypot) el.name = adapter.honeypot;    // provider drops these itself
        return;
      }
      el.name = adapter.name(key);
    });
    Object.keys(adapter.hidden || {}).forEach(function (k) {
      var h = document.createElement('input');
      h.type = 'hidden'; h.name = k; h.value = adapter.hidden[k];
      form.appendChild(h);
    });

    var shownAt = Date.now();
    var sent = false;
    var err = document.getElementById('ea-err');
    var ok = document.getElementById('ea-ok');
    var email = document.getElementById('ea-email');
    var consent = document.getElementById('ea-consent');
    var button = form.querySelector('button[type=submit]');

    function joinGroup(group) {
      var vals = [];
      Array.prototype.forEach.call(form.querySelectorAll('[data-group="' + group + '"]'), function (b) {
        if (b.checked) vals.push(b.value);
      });
      form.querySelector('[data-key="' + group + '"]').value = vals.join(', ');
      // The joined hidden field is what is sent; the boxes themselves are not.
      Array.prototype.forEach.call(form.querySelectorAll('[data-group="' + group + '"]'), function (b) {
        b.disabled = true;
      });
    }

    form.addEventListener('submit', function (ev) {
      err.textContent = '';
      var trap = document.getElementById('ea-website');
      if (sent || (trap && trap.value)) { ev.preventDefault(); return; }     // bot or double click
      if (!email.value.trim() || !email.checkValidity()) {
        ev.preventDefault(); err.textContent = 'Please enter a valid email address.'; return;
      }
      if (!consent.checked) {
        ev.preventDefault(); err.textContent = 'Please tick the consent box.'; return;
      }
      if (Date.now() - shownAt < 3000) {                                    // faster than a person types
        ev.preventDefault(); err.textContent = 'Please check your answers, then send again.'; return;
      }
      ev.preventDefault();
      joinGroup('harnesses');
      joinGroup('platform');
      var body = new URLSearchParams();
      Array.prototype.forEach.call(form.elements, function (el) {
        if (el.name && !el.disabled && (el.type !== 'checkbox' || el.checked)) body.append(el.name, el.value);
      });
      sent = true;
      button.disabled = true;
      fetch(form.action, {
        method: 'POST', mode: 'no-cors', credentials: 'omit', cache: 'no-store',
        referrerPolicy: 'strict-origin', body: body
      }).then(function () {
        ok.textContent = 'Almost done: if the address is right, a confirmation email is on its way. ' +
          'Click the link in it to finish.';
      }).catch(function () {
        sent = false;
        button.disabled = false;
        Array.prototype.forEach.call(form.querySelectorAll('[data-group]'), function (b) { b.disabled = false; });
        err.textContent = 'That did not go through (network error). Please try again in a moment.';
      });
    });

    form.hidden = false;
    if (closed) closed.hidden = true;
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start);
  else start();
})();
