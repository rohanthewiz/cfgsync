// cfgsync control panel — page behaviours.
//
// Every page is complete without this file: the server renders all the
// data, and every action is a plain form. What this adds is liveness and
// speed: the top bar's numbers update in place, idle pages reload when the
// repo changes, a sync streams its output, ⌘K jumps anywhere, list pages
// filter as you type. Served from this origin only; the CSP forbids inline
// script, so nothing here is ever injected into a page.
(function () {
  'use strict';

  var $ = function (sel, root) { return (root || document).querySelector(sel); };
  var $$ = function (sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); };

  // ── toasts ──────────────────────────────────────────────────────────────
  function toast(text, action) {
    var box = $('#toasts');
    if (!box) return;
    var t = document.createElement('div');
    t.className = 'toast';
    t.textContent = text;
    if (action) {
      var b = document.createElement('button');
      b.className = 'btn small';
      b.type = 'button';
      b.textContent = action.label;
      b.addEventListener('click', action.run);
      t.appendChild(b);
    }
    box.appendChild(t);
    setTimeout(function () { t.remove(); }, action ? 15000 : 5000);
  }

  // ── idle detection: when is a reload safe? ──────────────────────────────
  // A reload must never throw away something the user is doing: typing in a
  // field, a form they have changed, an open palette, a text selection.
  var formTouched = false;
  document.addEventListener('input', function (ev) {
    if (ev.target.closest && ev.target.closest('form')) formTouched = true;
  });
  function idle() {
    var a = document.activeElement;
    if (a && /^(INPUT|TEXTAREA|SELECT)$/.test(a.tagName)) return false;
    if (formTouched) return false;
    if ($('dialog[open]')) return false;
    var sel = window.getSelection && window.getSelection();
    if (sel && String(sel).length > 0) return false;
    return true;
  }

  // ── live stream ─────────────────────────────────────────────────────────
  // One EventSource per tab. The hub wraps every event as {type, data}.
  var liveBox = $('[data-live-dot]');
  function setLive(state, text) {
    if (!liveBox) return;
    liveBox.classList.remove('on', 'off');
    if (state) liveBox.classList.add(state);
    var t = $('.live-text', liveBox);
    if (t) t.textContent = text;
  }

  function applyPulse(p) {
    var map = {
      machine: p.machine, branch: p.branch || '—', dirty: p.dirty, ahead: p.ahead, behind: p.behind,
      pending: p.pending, fetched: p.fetched, aheadbehind: (p.ahead || 0) + (p.behind || 0)
    };
    Object.keys(map).forEach(function (k) {
      $$('[data-pulse="' + k + '"]').forEach(function (el) {
        el.textContent = map[k];
        if (el.classList.contains('nav-badge')) el.classList.toggle('zero', !map[k]);
      });
    });
    var tones = { dirty: ['warn', p.dirty > 0], ahead: ['info', p.ahead > 0], behind: ['warn', p.behind > 0], pending: ['warn', p.pending > 0] };
    Object.keys(tones).forEach(function (k) {
      $$('[data-pulse-tone="' + k + '"]').forEach(function (el) { el.classList.toggle(tones[k][0], tones[k][1]); });
    });
  }

  var autoRefresh = document.body.getAttribute('data-autorefresh') === '1';
  var pendingReload = false;
  // A flash message is one-shot (the server clears it on display). An
  // action's own effects usually trip the change watcher a moment later,
  // and an automatic reload then would wipe the message before it is read;
  // so for a few seconds after a flash, offer the reload instead.
  var flashUntil = $('.flash') ? Date.now() + 8000 : 0;
  function maybeReload(reason) {
    if (autoRefresh && idle() && Date.now() > flashUntil) { location.reload(); return; }
    if (pendingReload) return;
    pendingReload = true;
    toast(reason, { label: 'Reload', run: function () { location.reload(); } });
  }

  // handleLive applies one hub event to this page.
  function handleLive(ev) {
    if (!ev || !ev.type) return;
    switch (ev.type) {
      case 'pulse':
        applyPulse(ev.data);
        break;
      case 'changed':
        // The job page streams its own updates; reloading it would only
        // restart the stream.
        if (!$('[data-job-key]')) maybeReload('Something changed on disk.');
        break;
      case 'job':
        var d = ev.data || {};
        if (d.state === 'running') {
          toast((d.title || 'Job') + ' started.', { label: 'Watch', run: function () { location.href = '/jobs/' + d.key; } });
        } else {
          if ($('[data-reload-on-job]')) { location.reload(); return; }
          if (!$('[data-job-key="' + d.key + '"]')) {
            toast((d.title || 'Job') + ' ' + d.state + (d.summary ? ': ' + d.summary : '.'),
              { label: 'Open', run: function () { location.href = '/jobs/' + d.key; } });
          }
        }
        break;
      case 'log':
        var pre = $('#server-log');
        if (pre) {
          var atBottom = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 8;
          pre.appendChild(document.createTextNode(ev.data + '\n'));
          if (atBottom) pre.scrollTop = pre.scrollHeight;
        }
        break;
    }
  }

  // ── one connection per browser, not per tab ──
  //
  // Browsers allow six HTTP/1.1 connections per host, and an EventSource
  // holds one for as long as its page lives. Six cfgsync tabs — or pages
  // kept alive in the back/forward cache — would exhaust them, and every
  // further request (a page, a job's stream) would queue indefinitely.
  // So the tabs elect a leader with a Web Lock: only the leader opens
  // /events, and it relays each event to the other tabs over a
  // BroadcastChannel.
  //
  //   tab A (holds lock 'cfgsync-live') ── EventSource /events
  //        │ postMessage(event)
  //        ▼
  //   BroadcastChannel 'cfgsync-live' ──▶ tab B, tab C … handleLive(event)
  //
  // When the leader's page goes away its lock is released and a waiting tab
  // takes over, opening its own stream. Browsers without Web Locks or
  // BroadcastChannel fall back to a stream per tab.
  var liveES = null, releaseLeader = null, liveState = ['', 'connecting…'];
  var bc = window.BroadcastChannel ? new BroadcastChannel('cfgsync-live') : null;

  function openStream(onEvent, onState) {
    liveES = new EventSource('/events');
    liveES.onopen = function () { onState('on', 'live'); };
    liveES.onerror = function () { onState('off', 'reconnecting…'); };
    liveES.onmessage = function (m) {
      var ev;
      try { ev = JSON.parse(m.data); } catch (e) { return; }
      onEvent(ev);
    };
  }

  function connectLive() {
    if (!window.EventSource) return;
    if (!bc || !(navigator.locks && navigator.locks.request)) {
      openStream(handleLive, setLive);
      return;
    }
    var leading = false;
    bc.onmessage = function (m) {
      var d = m.data || {};
      if (d.kind === 'ev' && !leading) handleLive(d.ev);
      else if (d.kind === 'state' && !leading) setLive(d.state, d.text + ' (shared)');
      else if (d.kind === 'hello' && leading) bc.postMessage({ kind: 'state', state: liveState[0], text: liveState[1] });
    };
    bc.postMessage({ kind: 'hello' }); // ask a current leader for its state
    navigator.locks.request('cfgsync-live', function () {
      leading = true;
      return new Promise(function (release) {
        releaseLeader = release;
        openStream(
          function (ev) { handleLive(ev); bc.postMessage({ kind: 'ev', ev: ev }); },
          function (state, text) {
            liveState = [state, text];
            setLive(state, text);
            bc.postMessage({ kind: 'state', state: state, text: text });
          });
      });
    });
  }

  // Leaving the page — or being frozen into the back/forward cache — must
  // give the connection back. pagehide fires in both cases; a page restored
  // from that cache is reloaded, since everything on it is stale anyway.
  window.addEventListener('pagehide', function () {
    if (liveES) { liveES.close(); liveES = null; }
    if (jobES) { jobES.close(); jobES = null; }
    if (releaseLeader) { releaseLeader(); releaseLeader = null; }
  });
  window.addEventListener('pageshow', function (ev) { if (ev.persisted) location.reload(); });
  var jobES = null;
  connectLive();
  var log = $('#server-log');
  if (log) log.scrollTop = log.scrollHeight;

  // ── command palette ─────────────────────────────────────────────────────
  var pal = $('#palette');
  var palEntries = null, palSel = 0, palShown = [];
  function palRender(q) {
    var list = $('.palette-list', pal);
    list.textContent = '';
    q = (q || '').toLowerCase().trim();
    // Subsequence match ("gtcfg" finds "git/.gitconfig"), scored so that a
    // contiguous hit and a hit at the start of the label rank first.
    function score(e) {
      if (!q) return 1;
      var s = (e.label + ' ' + e.hint).toLowerCase();
      var idx = s.indexOf(q);
      if (idx >= 0) return 1000 - idx;
      var i = 0, j = 0, gaps = 0;
      for (; i < s.length && j < q.length; i++) {
        if (s[i] === q[j]) j++; else if (j > 0) gaps++;
      }
      return j === q.length ? 500 - gaps : -1;
    }
    palShown = (palEntries || []).map(function (e) { return { e: e, s: score(e) }; })
      .filter(function (x) { return x.s >= 0; })
      .sort(function (a, b) { return b.s - a.s; })
      .slice(0, 60).map(function (x) { return x.e; });
    palSel = Math.min(palSel, Math.max(palShown.length - 1, 0));
    palShown.forEach(function (e, i) {
      var li = document.createElement('li');
      if (i === palSel) li.className = 'sel';
      var a = document.createElement('a');
      a.href = e.href;
      var left = document.createElement('span');
      var kind = document.createElement('span');
      kind.className = 'p-kind';
      kind.textContent = e.kind;
      left.appendChild(kind);
      left.appendChild(document.createTextNode(e.label));
      var hint = document.createElement('span');
      hint.className = 'p-hint';
      hint.textContent = e.hint;
      a.appendChild(left);
      a.appendChild(hint);
      li.appendChild(a);
      list.appendChild(li);
    });
  }
  function palOpen() {
    if (!pal || !pal.showModal) return;
    var input = $('.palette-input', pal);
    input.value = '';
    palSel = 0;
    pal.showModal();
    input.focus();
    if (palEntries) { palRender(''); return; }
    fetch('/api/palette', { credentials: 'same-origin' })
      .then(function (r) { return r.json(); })
      .then(function (list) { palEntries = list || []; palRender(input.value); })
      .catch(function () { palEntries = []; palRender(''); });
  }
  if (pal) {
    var pin = $('.palette-input', pal);
    pin.addEventListener('input', function () { palSel = 0; palRender(pin.value); });
    pin.addEventListener('keydown', function (ev) {
      if (ev.key === 'ArrowDown') { palSel = Math.min(palSel + 1, palShown.length - 1); palRender(pin.value); ev.preventDefault(); }
      else if (ev.key === 'ArrowUp') { palSel = Math.max(palSel - 1, 0); palRender(pin.value); ev.preventDefault(); }
      else if (ev.key === 'Enter' && palShown[palSel]) { location.href = palShown[palSel].href; ev.preventDefault(); }
    });
    pal.addEventListener('click', function (ev) { if (ev.target === pal) pal.close(); });
  }
  $$('[data-palette-open]').forEach(function (b) { b.addEventListener('click', palOpen); });

  // ── keyboard ────────────────────────────────────────────────────────────
  var gPending = 0;
  var gMap = { d: '/', s: '/sync', i: '/items', g: '/git', m: '/machines', h: '/health', a: '/log', x: '/matrix' };
  document.addEventListener('keydown', function (ev) {
    if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === 'k') { ev.preventDefault(); palOpen(); return; }
    var t = ev.target;
    if (t && (/^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName) || t.isContentEditable)) return;
    if (ev.metaKey || ev.ctrlKey || ev.altKey) return;
    if (ev.key === '/') {
      var f = $('[data-filter-input]');
      if (f) { ev.preventDefault(); f.focus(); }
      return;
    }
    if (gPending && Date.now() - gPending < 1200 && gMap[ev.key]) { location.href = gMap[ev.key]; gPending = 0; return; }
    gPending = ev.key === 'g' ? Date.now() : 0;
  });

  // ── table filters ───────────────────────────────────────────────────────
  // A filter bar names its table with data-filter-for; rows carry the
  // values to match in data-* attributes, so filtering is a show/hide pass
  // over rows already on the page.
  $$('[data-filter-for]').forEach(function (bar) {
    var table = document.getElementById(bar.getAttribute('data-filter-for'));
    if (!table) return;
    var rows = $$('tbody tr', table);
    var count = $('.count', bar);
    function run() {
      var q = (($('[data-filter-input]', bar) || {}).value || '').toLowerCase();
      var stateEl = $('input[name="f-state"]:checked', bar);
      var st = stateEl ? stateEl.value : 'all';
      var tagEl = $('select[data-filter-tag]', bar);
      var tag = tagEl ? tagEl.value : '';
      var shown = 0;
      rows.forEach(function (r) {
        var ok = (!q || (r.getAttribute('data-search') || '').indexOf(q) >= 0) &&
          (st === 'all' || (' ' + (r.getAttribute('data-state') || '') + ' ').indexOf(' ' + st + ' ') >= 0) &&
          (!tag || (' ' + (r.getAttribute('data-tags') || '') + ' ').indexOf(' ' + tag + ' ') >= 0);
        r.classList.toggle('hidden', !ok);
        if (ok) shown++;
      });
      if (count) count.textContent = shown + ' of ' + rows.length;
    }
    bar.addEventListener('input', run);
    bar.addEventListener('change', run);
    // Filters are not form data the user would lose; don't let them block
    // live reload.
    bar.addEventListener('input', function () { setTimeout(function () { formTouched = false; }, 0); });
    run();
  });

  // ── lazy diffs ──────────────────────────────────────────────────────────
  // <details data-diff-src="/git/diff?path=…"> loads its diff the first time
  // it is opened, so a page listing many changed files stays fast.
  $$('details[data-diff-src]').forEach(function (d) {
    d.addEventListener('toggle', function () {
      if (!d.open || d.getAttribute('data-loaded')) return;
      d.setAttribute('data-loaded', '1');
      var slot = $('.diff-slot', d);
      fetch(d.getAttribute('data-diff-src'), { credentials: 'same-origin' })
        .then(function (r) { return r.text(); })
        .then(function (html) {
          // The fragment is server-rendered with every dynamic string
          // escaped (TE), from this origin — the same trust as the page.
          slot.innerHTML = html;
        })
        .catch(function () { slot.textContent = 'Could not load the diff.'; });
    });
  });

  // ── guarded buttons ─────────────────────────────────────────────────────
  // A submit button with data-requires="<checkbox id>" stays disabled until
  // that box is ticked: for the deliberate "publish despite possible
  // secrets" override.
  $$('[data-requires]').forEach(function (btn) {
    var box = document.getElementById(btn.getAttribute('data-requires'));
    if (!box) return;
    var sync = function () { btn.disabled = !box.checked; };
    box.addEventListener('change', sync);
    sync();
  });

  // ── job page ────────────────────────────────────────────────────────────
  var jobEl = $('[data-job-key]');
  if (jobEl && window.EventSource && jobEl.getAttribute('data-job-done') !== '1') {
    var key = jobEl.getAttribute('data-job-key');
    var seq = parseInt(jobEl.getAttribute('data-job-seq') || '0', 10);
    var term = $('#job-term');
    var finished = false;
    var follow = function () { term.scrollTop = term.scrollHeight; };
    follow();

    var addLine = function (text) {
      var span = document.createElement('span');
      if (text.indexOf('› ') === 0) span.className = 'note';
      else if (text.indexOf('$ ') === 0) span.className = 'cmd';
      span.textContent = text + '\n';
      var atBottom = term.scrollTop + term.clientHeight >= term.scrollHeight - 12;
      term.appendChild(span);
      if (atBottom) follow();
    };
    var setStep = function (ev) {
      var li = $('[data-step="' + ev.phase + '"]');
      if (!li) return;
      li.className = 'step ' + ev.state;
      var n = $('.step-note', li);
      if (n) n.textContent = ev.note || ev.state;
    };
    var addHits = function (ev) {
      var box = $('#job-hits');
      if (!box) return;
      box.hidden = false;
      var tb = $('tbody', box);
      (ev.hits || []).forEach(function (h) {
        var tr = document.createElement('tr');
        [h.source, h.where, h.rule, h.excerpt].forEach(function (v, i) {
          var td = document.createElement('td');
          if (i === 1 || i === 3) td.className = 'path';
          td.textContent = v;
          tr.appendChild(td);
        });
        tb.appendChild(tr);
      });
    };
    var es = new EventSource('/jobs/' + encodeURIComponent(key) + '/stream?after=' + seq);
    jobES = es;
    es.onmessage = function (m) {
      var ev;
      try { ev = JSON.parse(m.data); } catch (e) { return; }
      if (ev.seq <= seq) return;
      seq = ev.seq;
      switch (ev.kind) {
        case 'line': addLine(ev.text); break;
        case 'phase': setStep(ev); break;
        case 'hits': addHits(ev); break;
        case 'apply': addLine('› apply: ' + ev.text); break;
        case 'done':
          finished = true;
          es.close();
          // Reload once, so the finished page — outcome banner, next steps,
          // stored transcript — is the server's rendering, not a patch-up.
          setTimeout(function () { location.reload(); }, 400);
          break;
      }
    };
    // The server ends the stream after "done". An error before that means
    // the stream was cut (a dropped connection, a job aged out of memory):
    // rather than trust EventSource's retry to pick up exactly where it
    // left off, reload — the server's rendering of the job is the truth,
    // and a still-running job's page reconnects from its own last event.
    es.onerror = function () {
      es.close();
      if (!finished) setTimeout(function () { location.reload(); }, 1500);
    };
  }
})();
