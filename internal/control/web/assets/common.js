'use strict';
// Shared helpers for the dashboard (/) and the OBS dock (/dock). They talk only
// to the relay's own API. Page content is always written with textContent or
// DOM nodes, never as HTML.
(function () {
  const LSR = (window.LSR = {});
  const $ = (id) => document.getElementById(id);
  LSR.$ = $;

  // ------------------------------------------------------------------ DOM --
  LSR.h = function h(tag, attrs, ...kids) {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k === 'class') el.className = v;
      else if (k === 'text') el.textContent = v;
      else if (k === 'tip') el.setAttribute('data-tip', v);
      else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else el.setAttribute(k, v === true ? '' : v);
    }
    for (const kid of kids.flat()) {
      if (kid == null || kid === false) continue;
      el.append(kid.nodeType ? kid : document.createTextNode(String(kid)));
    }
    return el;
  };
  const h = LSR.h;
  LSR.setText = (id, text) => { const el = $(id); if (el.textContent !== text) el.textContent = text; };

  // Small stroke icons (24x24).
  const ICONS = {
    play: 'M8 5v14l11-7z',
    stop: 'M7 7h10v10H7z',
    camera: 'M4 7h3l2-2h6l2 2h3v12H4zM12 10a3.5 3.5 0 1 0 0 7 3.5 3.5 0 0 0 0-7z',
    server: 'M4 5h16v5H4zM4 14h16v5H4zM8 7.5h.01M8 16.5h.01',
    signal: 'M5 12a7 7 0 0 1 14 0M8.5 12a3.5 3.5 0 0 1 7 0M12 12h.01M12 12v7',
    alert: 'M12 4l9 16H3zM12 10v4M12 17h.01',
    check: 'M5 12.5l4.5 4.5L19 7.5',
    user: 'M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM4 20c0-4 3.5-6 8-6s8 2 8 6',
    link: 'M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1',
    out: 'M9 4H5v16h4M16 8l4 4-4 4M20 12H9',
    plug: 'M9 3v5M15 3v5M7 8h10v3a5 5 0 0 1-10 0zM12 16v5',
    copy: 'M9 9h10v11H9zM5 15V4h10',
    rec: 'M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8z',
    swap: 'M7 7h11l-3-3M17 17H6l3 3',
  };
  LSR.icon = function icon(name) {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('fill', 'none');
    svg.setAttribute('stroke', 'currentColor');
    svg.setAttribute('stroke-width', '2');
    svg.setAttribute('stroke-linecap', 'round');
    svg.setAttribute('stroke-linejoin', 'round');
    svg.setAttribute('aria-hidden', 'true');
    const p = document.createElementNS(ns, 'path');
    p.setAttribute('d', ICONS[name] || '');
    svg.append(p);
    return svg;
  };

  // ------------------------------------------------------------ formatters --
  LSR.fmtBps = (bps) => {
    if (!bps || bps < 1000) return { v: '0', u: 'Mbps' };
    return { v: (bps / 1e6).toFixed(bps >= 1e7 ? 1 : 2), u: 'Mbps' };
  };
  LSR.fmtBytes = (n) => {
    if (n >= 1 << 30) return (n / (1 << 30)).toFixed(2) + ' GiB';
    if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MiB';
    if (n >= 1 << 10) return Math.round(n / 1024) + ' KiB';
    return n + ' B';
  };
  LSR.fmtDuration = (ms) => {
    const s = Math.max(0, Math.floor(ms / 1000));
    const hh = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = s % 60;
    return (hh ? hh + ':' : '') + String(m).padStart(hh ? 2 : 1, '0') + ':' + String(sec).padStart(2, '0');
  };
  // "just now", "5 min ago", "3 h ago", "2 d ago".
  LSR.fmtAgo = (iso, now) => {
    const sec = Math.max(0, Math.round(((now || Date.now()) - new Date(iso).getTime()) / 1000));
    if (sec < 45) return 'just now';
    if (sec < 3600) return Math.max(1, Math.round(sec / 60)) + ' min ago';
    if (sec < 86400) return Math.round(sec / 3600) + ' h ago';
    return Math.round(sec / 86400) + ' d ago';
  };
  LSR.fmtClock = (iso) => new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });

  // --------------------------------------------------------------- tokens --
  const TOKEN_KEY = 'lsr.token';
  LSR.token = {
    get: () => sessionStorage.getItem(TOKEN_KEY) || localStorage.getItem(TOKEN_KEY) || '',
    set: (t, remember) => {
      sessionStorage.setItem(TOKEN_KEY, t);
      if (remember) localStorage.setItem(TOKEN_KEY, t); else localStorage.removeItem(TOKEN_KEY);
    },
    clear: () => { sessionStorage.removeItem(TOKEN_KEY); localStorage.removeItem(TOKEN_KEY); },
  };
  LSR.current = ''; // bearer token in use

  // ------------------------------------------------------------------ api --
  // Every error is an RFC 9457 problem document with a stable "code".
  LSR.api = async function api(method, path, body) {
    const ctl = new AbortController();
    const timer = setTimeout(() => ctl.abort(), 6000);
    try {
      const headers = { Accept: 'application/json' };
      if (LSR.current) headers.Authorization = 'Bearer ' + LSR.current;
      if (body !== undefined) headers['Content-Type'] = 'application/json';
      const resp = await fetch(path, { method, headers, body: body !== undefined ? JSON.stringify(body) : undefined, signal: ctl.signal, cache: 'no-store' });
      let data = null;
      try { data = await resp.json(); } catch { /* empty body */ }
      return { ok: resp.ok, status: resp.status, data, code: !resp.ok && data ? data.code : undefined };
    } catch {
      return { ok: false, status: 0, data: null, code: 'network' };
    } finally {
      clearTimeout(timer);
    }
  };

  // Sends raw bytes (an image) as the request body.
  LSR.upload = async function upload(method, path, blob, contentType) {
    try {
      const resp = await fetch(path, { method, headers: { Authorization: 'Bearer ' + LSR.current, 'Content-Type': contentType, Accept: 'application/json' }, body: blob, cache: 'no-store' });
      let data = null;
      try { data = await resp.json(); } catch { /* empty body */ }
      return { ok: resp.ok, status: resp.status, data, code: !resp.ok && data ? data.code : undefined };
    } catch {
      return { ok: false, status: 0, data: null, code: 'network' };
    }
  };

  const ERRORS = {
    network: 'Relay not reachable',
    unauthorized: 'Signed out',
    forbidden: 'Not allowed',
    not_found: 'Not found',
    invalid_request: 'Invalid request',
    mode_mismatch: 'Mode changed, reload the page',
    mode_active: 'Another mode is running, stop it first',
    no_input: 'OBS is not sending',
    no_fallback: 'No fallback clip yet',
    publish_denied: 'Blocked by the safety lock',
    twitch_reconnect: 'Connect Twitch first, on the Connections tab',
    recording_busy: 'Already recording',
    recording_no_input: 'OBS is not sending',
    recording_length: 'Pick another length',
    recording_disabled: 'Recording is not set up',
    rate_limited: 'Too many attempts, wait a moment',
    unavailable: 'Relay busy, try again',
    upstream_error: 'Twitch is not reachable',
    internal_error: 'Something went wrong',
    generation_busy: 'Already preparing a fallback',
    generation_unavailable: 'Fallback preparation is not available yet',
    unsupported_image: 'Use a PNG or JPEG picture',
    image_too_large: 'That picture is too large',
    not_in_outage: 'Only while the stream is on the fallback',
    stream_running: 'Stop the stream first',
  };
  // A colon is always followed by a capital: the relay's own messages ("input rejected:
  // frame rate changed") are written in lower case, so they are fixed here when shown.
  LSR.cap = (text) => String(text).replace(/: ([a-z])/g, (m, c) => ': ' + c.toUpperCase());

  LSR.errorText = (res) => LSR.cap(ERRORS[res.code] || (res.data && res.data.detail) || 'Something went wrong');

  // ----------------------------------------------------------------- toast --
  let toastTimer = 0;
  // Only problems pop up at the bottom of the page. Things that worked just show their
  // result on the page, with no message.
  LSR.toast = function toast(text, bad) {
    if (!bad) return;
    let box = $('toast');
    if (!box) { box = h('div', { id: 'toast', role: 'status', 'aria-live': 'polite' }); document.body.append(box); }
    box.className = 'toast' + (bad ? ' bad' : '');
    box.textContent = text;
    box.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { box.hidden = true; }, 4500);
  };

  // --------------------------------------------------------------- tooltip --
  (function tooltips() {
    let tip = null, target = null;
    const ensure = () => tip || (tip = $('tip') || document.body.appendChild(h('div', { id: 'tip', role: 'tooltip', hidden: true })));
    // The note sits up and to the right of the cursor and follows it. Without a cursor
    // (keyboard focus, a tap) it sits over the element instead.
    let following = false;
    function place(t, x, y) {
      const tw = t.offsetWidth, th = t.offsetHeight;
      let left = x + 14, top = y - th - 14;
      if (left + tw > window.innerWidth - 8) left = x - tw - 14;
      if (top < 8) top = y + 18;
      t.style.left = Math.max(8, left) + 'px';
      t.style.top = Math.max(8, top) + 'px';
    }
    function show(el, at) {
      const text = el.getAttribute('data-tip');
      if (!text) return;
      const t = ensure();
      target = el;
      t.textContent = text;
      t.classList.remove('show');
      t.hidden = false;
      el.setAttribute('aria-describedby', 'tip');
      following = !!at;
      if (at) place(t, at.x, at.y);
      else {
        const r = el.getBoundingClientRect();
        const tw = t.offsetWidth, th = t.offsetHeight;
        const x = Math.min(Math.max(8, r.left + r.width / 2 - tw / 2), window.innerWidth - tw - 8);
        let y = r.top - th - 8;
        if (y < 8) y = r.bottom + 8;
        t.style.left = x + 'px';
        t.style.top = y + 'px';
      }
      void t.offsetWidth; // start from invisible, then fade in (see #tip in base.css)
      t.classList.add('show');
    }
    function hide() {
      if (tip) { tip.classList.remove('show'); tip.hidden = true; }
      if (target) target.removeAttribute('aria-describedby');
      target = null;
      following = false;
    }
    const find = (e) => (e.target instanceof Element ? e.target.closest('[data-tip]') : null);
    document.addEventListener('mouseover', (e) => { const el = find(e); if (el && el !== target) show(el, { x: e.clientX, y: e.clientY }); });
    document.addEventListener('mousemove', (e) => { if (following && tip) place(tip, e.clientX, e.clientY); });
    document.addEventListener('mouseout', (e) => { const el = find(e); if (el && !el.contains(e.relatedTarget)) hide(); });
    document.addEventListener('focusin', (e) => { const el = find(e); if (el) show(el); });
    document.addEventListener('focusout', hide);
    document.addEventListener('keydown', (e) => { if (e.key === 'Escape') hide(); });
    document.addEventListener('scroll', hide, true);
    // Touch: a tap shows the tip for a moment.
    document.addEventListener('touchstart', (e) => {
      const el = find(e);
      if (el) { show(el); setTimeout(hide, 2500); }
    }, { passive: true });
  })();

  // The numbers under a slider sit exactly under the handle at that value: the handle
  // travels from half its width to half its width short of the end of the track.
  LSR.alignTicks = function alignTicks() {
    for (const t of document.querySelectorAll('.ticks')) {
      const labels = Array.from(t.children);
      labels.forEach((l, i) => {
        const f = labels.length > 1 ? i / (labels.length - 1) : 0;
        l.style.left = 'calc(var(--thumb) / 2 + ' + f + ' * (100% - var(--thumb)))';
      });
    }
  };
  LSR.alignTicks();

  // Escape closes any open dialog (the confirm dialog answers "no" itself).
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    const d = document.querySelector('dialog[open]');
    if (d && d.id !== 'confirm') d.close();
  });

  // --------------------------------------------------------------- confirm --
  // LSR.confirm({title, body, yes, tone}) resolves true only on an explicit
  // press of the confirm button. Escape, clicking outside and Cancel all say no.
  LSR.confirm = function confirmDialog({ title, body, yes, tone }) {
    return new Promise((resolve) => {
      const dlg = $('confirm');
      LSR.setText('confirmTitle', title);
      // The body is a sentence, or several lines (each a string or an element such as a link).
      if (Array.isArray(body)) $('confirmBody').replaceChildren(...body.map((line) => LSR.h('span', { class: 'cline' }, line)));
      else LSR.setText('confirmBody', body || '');
      $('confirmBody').hidden = !body;
      const ok = $('confirmYes'), no = $('confirmNo');
      ok.textContent = yes || 'Confirm';
      ok.className = 'btn ' + (tone === 'danger' ? 'danger' : 'primary');
      dlg.dataset.tone = tone === 'danger' ? 'danger' : 'primary';
      const done = (v) => {
        dlg.removeEventListener('cancel', onCancel);
        dlg.removeEventListener('keydown', onKey);
        dlg.removeEventListener('click', onBackdrop);
        if (dlg.open) dlg.close();
        resolve(v);
      };
      const onCancel = (e) => { e.preventDefault(); done(false); };
      const onKey = (e) => { if (e.key === 'Escape') { e.preventDefault(); done(false); } };
      const onBackdrop = (e) => {
        const r = dlg.getBoundingClientRect();
        if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) done(false);
      };
      ok.onclick = () => done(true);
      no.onclick = () => done(false);
      dlg.addEventListener('cancel', onCancel);
      dlg.addEventListener('keydown', onKey);
      dlg.addEventListener('click', onBackdrop);
      dlg.showModal();
      // Default focus on the safe choice for anything risky.
      (tone === 'danger' ? no : ok).focus();
    });
  };

  // ------------------------------------------------------------------ poll --
  // Calls fn repeatedly; never overlaps itself. In a hidden tab it slows to every
  // 10 s (so a sign-out or an alert is still noticed) instead of every `ms`.
  LSR.every = function every(fn, ms) {
    let running = false, last = 0;
    const tick = async () => {
      if (running) return;
      running = true;
      last = Date.now();
      try { await fn(); } finally { running = false; }
    };
    setInterval(() => { if (!document.hidden || Date.now() - last >= 10000) tick(); }, ms);
    document.addEventListener('visibilitychange', () => { if (!document.hidden) tick(); });
    return tick;
  };

  // ------------------------------------------------------- avatars, copy --
  // Pictures come from the relay (never from Twitch directly) with the bearer
  // token, so they are fetched and shown from a blob URL.
  const avatarCache = new Map();
  LSR.clearAvatars = () => { for (const u of avatarCache.values()) URL.revokeObjectURL(u); avatarCache.clear(); };
  LSR.setAvatar = async function setAvatar(el, path, name) {
    el.replaceChildren();
    el.textContent = (name || '?').slice(0, 1).toUpperCase();
    if (!path) return;
    let url = avatarCache.get(path);
    if (!url) {
      try {
        const resp = await fetch(path, { headers: { Authorization: 'Bearer ' + LSR.current }, cache: 'force-cache' });
        if (!resp.ok) return;
        url = URL.createObjectURL(await resp.blob());
        avatarCache.set(path, url);
      } catch { return; }
    }
    const img = h('img', { src: url, alt: '' });
    el.replaceChildren(img);
  };
  // A field whose text stays hidden until it is clicked: a streamer's screen is often on stream.
  // While hidden the field does not hold the real text at all, only a blurred made-up one of about
  // half the length (it stays inside the box, so the blur fades out at the sides instead of being
  // cut), so nothing can be read or worked out from the picture, however it is sharpened. Clicking
  // shows the real text; it hides again when the field loses focus or after 15 seconds.
  const DECOY = 'abcdefghijklmnopqrstuvwxyz0123456789';
  const decoy = (real) => {
    const n = Math.max(8, Math.min(24, Math.round(String(real).length * 0.45)));
    const r = new Uint32Array(n);
    (globalThis.crypto || window.crypto).getRandomValues(r);
    return Array.from(r, (x) => DECOY[x % DECOY.length]).join('');
  };
  LSR.secret = function secret(input) {
    if (input._secret) return input;
    const st = (input._secret = { real: input.value, timer: 0 });
    input.classList.add('secret');
    input.setAttribute('data-tip', 'Click to show');
    const hide = () => { input.classList.remove('reveal'); clearTimeout(st.timer); input.value = decoy(st.real); };
    input.addEventListener('click', () => {
      input.value = st.real;
      input.classList.add('reveal');
      clearTimeout(st.timer);
      st.timer = setTimeout(hide, 15000);
    });
    input.addEventListener('blur', hide);
    input.value = decoy(st.real);
    return input;
  };
  // Gives a hidden field its real text (shown at once when it is revealed).
  LSR.setSecret = function setSecret(input, value) {
    LSR.secret(input);
    input._secret.real = value;
    input.value = input.classList.contains('reveal') ? value : decoy(value);
  };
  // The real text of a field, hidden or not (what Copy copies).
  LSR.secretValue = (input) => (input._secret ? input._secret.real : input.value);

  // What the Start confirmation says, for the dashboard and the dock. A Test Broadcast
  // is called that, so nobody thinks they are live.
  LSR.startPrompt = function startPrompt(mode) {
    if (mode === 'public') return { title: 'Go live?', body: 'Viewers will see this and followers may be notified', yes: 'Go Live', tone: 'danger' };
    if (mode === 'private-test') {
      const inspector = LSR.h('a', { href: 'https://inspector.twitch.tv/#/', target: '_blank', rel: 'noopener noreferrer', text: 'Twitch Inspector' });
      return {
        title: 'Start Stream?',
        body: ['This will start a Test Broadcast.', 'Nobody can watch it and followers are not notified.', ['See it in the ', inspector, '.']],
        yes: 'Start Test', tone: 'primary',
      };
    }
    return { title: 'Start stream?', body: 'Local test, nothing goes to Twitch', yes: 'Start', tone: 'primary' };
  };

  LSR.copyText = async function copyText(input, label) {
    try { await navigator.clipboard.writeText(LSR.secretValue(input)); LSR.toast((label || 'Text') + ' copied'); } catch { input.select(); LSR.toast('Press Ctrl+C to copy'); }
  };
})();
