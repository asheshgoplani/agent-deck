/*
 * Progressive enhancement for agent-deck.com home page.
 * Zero trackers, zero storage, zero network requests, strict CSP ('self').
 */
(function () {
  'use strict';

  function initInstallTabs() {
    var tabs = document.querySelectorAll('[data-install-tab]');
    var codeEl = document.getElementById('install-cmd');
    if (!tabs.length || !codeEl) return;

    function activate(tab) {
      Array.prototype.forEach.call(tabs, function (t) {
        var active = t === tab;
        t.classList.toggle('is-active', active);
        t.setAttribute('aria-pressed', active ? 'true' : 'false');
      });
      var cmd = tab.getAttribute('data-cmd');
      if (cmd) codeEl.textContent = cmd;
    }

    Array.prototype.forEach.call(tabs, function (tab, idx) {
      tab.addEventListener('click', function () {
        activate(tab);
      });
      tab.addEventListener('keydown', function (ev) {
        if (ev.key === 'ArrowRight' || ev.key === 'ArrowLeft') {
          ev.preventDefault();
          var next = (idx + (ev.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length;
          tabs[next].focus();
          activate(tabs[next]);
        }
      });
    });
  }

  function initCopyButtons() {
    var btns = document.querySelectorAll('[data-copy-target]');
    var status = document.getElementById('copy-status');
    Array.prototype.forEach.call(btns, function (btn) {
      btn.addEventListener('click', function () {
        var id = btn.getAttribute('data-copy-target');
        var target = id ? document.getElementById(id) : null;
        if (!target) return;
        var text = (target.textContent || '').trim();
        if (!text) return;

        function markCopied() {
          var prev = btn.getAttribute('data-prev-label') || btn.textContent;
          btn.setAttribute('data-prev-label', prev);
          btn.textContent = 'Copied';
          btn.classList.add('is-copied');
          if (status) status.textContent = 'Install command copied to clipboard.';
          window.clearTimeout(btn._copyTimer);
          btn._copyTimer = window.setTimeout(function () {
            btn.textContent = prev;
            btn.classList.remove('is-copied');
            if (status) status.textContent = '';
          }, 1800);
        }

        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text).then(markCopied, function () {
            fallbackCopy(text, markCopied);
          });
        } else {
          fallbackCopy(text, markCopied);
        }
      });
    });
  }

  function fallbackCopy(text, onDone) {
    var ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.className = 'sr-copy-tmp';
    document.body.appendChild(ta);
    ta.select();
    try {
      if (document.execCommand('copy')) {
        onDone();
      }
    } catch (e) {
      // Ignore copy failure in restricted environments.
    }
    document.body.removeChild(ta);
  }

  function initMediaTabs() {
    var tabs = document.querySelectorAll('[data-media-tab]');
    var img = document.getElementById('hero-media-img');
    var titleEl = document.getElementById('hero-media-title');
    var captions = document.querySelectorAll('[data-caption-for]');
    if (!tabs.length || !img) return;

    function activate(tab) {
      var key = tab.getAttribute('data-media-tab');
      Array.prototype.forEach.call(tabs, function (t) {
        var active = t === tab;
        t.classList.toggle('is-active', active);
        t.setAttribute('aria-pressed', active ? 'true' : 'false');
      });
      var src = tab.getAttribute('data-media-src');
      var alt = tab.getAttribute('data-media-alt');
      var h = tab.getAttribute('data-media-height');
      var label = tab.getAttribute('data-media-title');
      if (src) img.setAttribute('src', src);
      if (alt) img.setAttribute('alt', alt);
      if (h) img.setAttribute('height', h);
      if (titleEl && label) titleEl.textContent = label;
      Array.prototype.forEach.call(captions, function (c) {
        c.hidden = c.getAttribute('data-caption-for') !== key;
      });
    }

    Array.prototype.forEach.call(tabs, function (tab, idx) {
      tab.addEventListener('click', function () {
        activate(tab);
      });
      tab.addEventListener('keydown', function (ev) {
        if (ev.key === 'ArrowRight' || ev.key === 'ArrowLeft') {
          ev.preventDefault();
          var next = (idx + (ev.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length;
          tabs[next].focus();
          activate(tabs[next]);
        }
      });
    });
  }

  function start() {
    initInstallTabs();
    initCopyButtons();
    initMediaTabs();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', start);
  } else {
    start();
  }
})();
