'use strict';
// Demo only. This file stands in for the relay: it answers the dashboard's API calls from a small
// simulation that runs inside the page, so nothing here talks to a server, to OBS or to Twitch.
// Every name, key and address below is made up. The simulation is kept in localStorage so the
// dashboard and the OBS dock pages show the same stream.
(function () {
  const REPO = 'https://github.com/LuunaVR/Luuna-Stream-Relay';
  const SAVE = 'lsr.demo.state';
  const SESSION_TOKEN = 'demo-session';
  const DOCK_TOKEN = 'demo-dock';
  const BASE_BPS = 8e6;
  const CONNECT_MS = 1500;   // opening the outgoing connection
  const NOTICE_MS = 2000;    // how long OBS must be quiet before the relay switches to the fallback
  const STABLE_MS = 5000;    // how long OBS must be steady before the relay switches back
  const KEEP_SAMPLES = 1800; // seconds of bitrate history
  const ID = 'demo';

  const iso = (t) => new Date(t).toISOString();
  const rand = (n) => Array.from(crypto.getRandomValues(new Uint8Array(n)), (b) => 'abcdefghjkmnpqrstuvwxyz23456789'[b % 31]).join('');

  function fresh() {
    const now = Date.now();
    return {
      v: 1,
      obs: true, obsSince: now - 600000, obsOffAt: 0,
      output: 'idle', outputSince: 0, liveSince: 0, source: 'none', fallbackSince: 0, outageStart: 0, manual: false,
      settings: { bufferMs: 2000, minFallbackSeconds: 0, finishFallbackVideo: false, startWithObs: true, testBroadcast: true, frameLossPercent: 60, outageLimitMinutes: 10 },
      fallback: { source: 'black', savedImage: false, savedVideo: false },
      twitchConnected: true,
      relayKey: 'demo-' + rand(20), dockToken: DOCK_TOKEN,
      events: [{ time: iso(now - 5000), message: 'OBS connected' }],
      stats: { inBytes: 0, outBytes: 0, dropped: 0, queueFull: 0, outputFlushes: 0, audioSilentFrames: 0, malformed: 0, fallbackActivations: 0 },
      samples: [], lastSample: 0,
    };
  }

  let S;
  function load() {
    try { const s = JSON.parse(localStorage.getItem(SAVE)); if (s && s.v === 1) return s; } catch { /* start over */ }
    return fresh();
  }
  const save = () => { try { localStorage.setItem(SAVE, JSON.stringify(S)); } catch { /* storage full or blocked */ } };
  S = load();

  const event = (message) => { S.events.push({ time: iso(Date.now()), message }); S.events = S.events.slice(-40); };
  const live = () => S.output === 'live';
  const mode = () => (S.settings.testBroadcast ? 'private-test' : 'public');

  // The input bitrate: a steady value with a little wobble and a bump at each keyframe.
  function wobble(sec) {
    return BASE_BPS * (1 + 0.06 * Math.sin(sec / 3.1) + 0.04 * Math.sin(sec * 1.7) + (sec % 2 === 0 ? 0.08 : 0));
  }
  function ratesAt(sec) {
    const input = S.obs ? wobble(sec) : 0;
    const output = live() ? (S.source === 'input' ? input : wobble(sec) * 0.97) : 0;
    return [input, output];
  }

  // Moves the simulation forward to now. Everything depends on the clock, so two pages
  // stepping the same saved state agree.
  function step() {
    S = load();
    const now = Date.now();
    if (S.output === 'connecting' && now - S.outputSince >= CONNECT_MS) {
      S.output = 'live';
      S.liveSince = now;
      S.source = S.obs && !S.manual ? 'input' : 'fallback';
      if (S.source === 'fallback') { S.fallbackSince = now; S.outageStart = now; }
      event('Stream started');
    }
    if (live()) {
      const away = !S.obs && now - S.obsOffAt >= NOTICE_MS;
      if (S.source === 'input' && (away || S.manual)) {
        const at = S.manual ? now : S.obsOffAt + NOTICE_MS; // a page that was asleep still counts from when OBS left
        S.source = 'fallback'; S.fallbackSince = at; S.outageStart = S.manual ? 0 : at;
        S.stats.fallbackActivations++;
        S.stats.audioSilentFrames += 3;
        event(S.manual ? 'Switched to the fallback by hand' : 'OBS stopped sending, switched to the fallback');
      } else if (S.source === 'fallback' && !S.manual) {
        const held = now - S.fallbackSince >= S.settings.minFallbackSeconds * 1000;
        if (S.obs && now - S.obsSince >= STABLE_MS && held) {
          S.source = 'input'; S.outageStart = 0;
          event('OBS is steady again, back on OBS');
        } else if (!S.obs && S.outageStart === 0) {
          S.outageStart = now; // switched by hand, then OBS left: the countdown starts now
        }
        if (!S.obs && now - S.outageStart >= S.settings.outageLimitMinutes * 60000) {
          S.output = 'idle'; S.source = 'none'; S.outageStart = 0;
          event('Stream ended: OBS was away longer than the limit');
        }
      }
    }
    // One bitrate sample for every second that passed.
    const sec = Math.floor(now / 1000);
    let from = S.lastSample + 1;
    if (!S.lastSample || sec - from > 120) from = sec - 600; // first visit: show the last ten minutes
    for (let t = from; t <= sec; t++) { const [i, o] = ratesAt(t); S.samples.push([t, Math.round(i), Math.round(o)]); }
    S.lastSample = sec;
    if (S.samples.length > KEEP_SAMPLES) S.samples = S.samples.slice(-KEEP_SAMPLES);
    if (S.obs) S.stats.inBytes += BASE_BPS / 8;
    if (live()) S.stats.outBytes += BASE_BPS / 8;
    save();
  }

  // ---------------------------------------------------------------- responses --
  const channelInfo = () => ({
    id: ID, mode: mode(), preview: false, modeChoice: true, keySource: 'twitch', twitchConnected: S.twitchConnected,
    ingestUrl: 'rtmp://relay.example.invalid/live', enhancedBroadcasting: true,
    recordingEnabled: true, recordingMinSeconds: 5, recordingMaxSeconds: 60,
  });

  function fallbackClip() {
    const f = S.fallback;
    return {
      loaded: true, durationMs: 16000, bytes: f.source === 'black' ? 1.6e6 : 2.4e6, source: f.source,
      readyBlack: true, readyImage: f.savedImage, readyVideo: f.savedVideo, savedImage: f.savedImage, savedVideo: f.savedVideo,
    };
  }

  function status() {
    const now = Date.now();
    const st = S.output === 'idle' ? 'idle' : S.output;
    const onFallback = live() && S.source === 'fallback';
    const out = {
      channel: ID, output: st, mode: mode(), source: S.output === 'idle' ? 'none' : S.output === 'connecting' ? 'none' : S.source,
      manualFallback: S.manual,
      inputConnected: S.obs, inputStalled: false, inputBehind: false, inputLossy: false, inputMissingPercent: S.obs ? 0 : null,
      fallbackLoaded: true,
      tracks: S.obs ? [
        { track: '0', codec: 'HEVC', role: 'Video', detail: 'HEVC, 2560x1440', width: 2560, height: 1440, ageMs: 20 },
        { track: '1', codec: 'AAC', role: 'Audio (Live)', detail: 'AAC, 48 kHz stereo', width: 0, height: 0, ageMs: 20 },
        { track: '2', codec: 'AAC', role: 'Audio (VOD)', detail: 'AAC, 48 kHz stereo', width: 0, height: 0, ageMs: 20 },
      ] : [],
      inputFps: S.obs ? 60 : null, latencyMs: S.obs ? 38 : null, delayBudgetMs: S.settings.bufferMs,
      inputBitrateBps: S.obs ? ratesAt(Math.floor(now / 1000))[0] : 0,
      outputBitrateBps: ratesAt(Math.floor(now / 1000))[1],
      bufferedBytes: S.obs ? S.settings.bufferMs * BASE_BPS / 8000 : 0, queuedMessages: 0, queuedBytes: 0,
      recording: { state: 'idle', wantSeconds: 0, elapsedMs: 0 },
      generation: { state: 'idle', available: true, cached: false },
      fallback: fallbackClip(),
      pendingAddresses: 0,
      stats: S.stats,
      events: S.events,
    };
    if (live()) { out.liveSince = iso(S.liveSince); out.session = { startedAt: iso(S.liveSince) }; }
    if (onFallback) out.fallbackSince = iso(S.fallbackSince);
    if (onFallback && S.outageStart) {
      const limit = S.settings.outageLimitMinutes * 60;
      out.outage = { limitSeconds: limit, elapsedSeconds: Math.floor((now - S.outageStart) / 1000), remainingSeconds: Math.max(0, limit - Math.floor((now - S.outageStart) / 1000)) };
    }
    if (onFallback && !S.manual && S.obs && S.settings.minFallbackSeconds > 0) {
      const left = Math.ceil((S.settings.minFallbackSeconds * 1000 - (now - S.fallbackSince)) / 1000);
      if (left > 0) out.fallbackHold = { kind: 'time', holdSeconds: S.settings.minFallbackSeconds, remainingSeconds: left, inputReady: now - S.obsSince >= STABLE_MS };
    }
    return out;
  }

  const ME = () => ({
    kind: 'twitch', login: 'demo_streamer', displayName: 'Demo Streamer', avatarUrl: '', userId: '1001', channelId: ID,
    scopes: ['read', 'control', 'manage'], twitchConnected: S.twitchConnected,
    access: { status: 'approved', termsVersion: '1', needsTerms: false }, pendingAccess: 0,
  });
  const DOCK_ME = () => ({ kind: 'dock', login: '', displayName: '', avatarUrl: '', userId: '', channelId: ID, scopes: ['read', 'control'], twitchConnected: S.twitchConnected });

  const problem = (status, code, detail) => ({ status, body: { code, title: detail || code, status, detail } });

  function history(query) {
    const want = Math.min(KEEP_SAMPLES, Number(query.get('seconds')) || 60);
    const rows = S.samples.slice(-want);
    return { intervalSeconds: 1, to: iso(Date.now()), inBps: rows.map((r) => r[1]), outBps: rows.map((r) => r[2]) };
  }

  function route(method, path, query, body, token) {
    // Everything under /api/v1 needs the demo token, as the real one needs a real session.
    if (path === '/api/v1/auth/providers') return { body: { twitch: true, tokenLogin: false } };
    if (path === '/api/v1/about') return { body: { name: 'Luuna Stream Relay', version: 'demo', repositoryUrl: REPO } };
    if (token !== SESSION_TOKEN && token !== DOCK_TOKEN) return problem(401, 'unauthorized');
    if (path === '/api/v1/me') return { body: token === DOCK_TOKEN ? DOCK_ME() : ME() };
    if (path === '/api/v1/sessions/current') return { status: 204 };
    if (path === '/api/v1/me/twitch/connect') { S.twitchConnected = true; save(); return { body: { url: location.pathname + '#connected=1' } }; }
    if (path === '/api/v1/me/twitch') { S.twitchConnected = false; save(); return { status: 204 }; }
    if (path === '/api/v1/channels') return { body: { items: [channelInfo()] } };
    if (path === '/api/v1/system') return problem(403, 'forbidden');

    const m = /^\/api\/v1\/channels\/([^/]+)(\/.*)?$/.exec(path);
    if (!m || m[1] !== ID) return problem(404, 'not_found');
    const sub = m[2] || '';
    const is = (verb, p) => method === verb && sub === p;

    if (is('GET', '')) return { body: channelInfo() };
    if (is('GET', '/status')) return { body: status() };
    if (is('GET', '/rates')) { const [i, o] = ratesAt(Math.floor(Date.now() / 1000)); const t = Date.now() / 1000; return { body: { inBps: S.obs ? i + 3e5 * Math.sin(t * 7) : 0, outBps: live() ? o + 3e5 * Math.sin(t * 7) : 0 } }; }
    if (is('GET', '/history')) return { body: history(query) };
    if (is('GET', '/settings')) return { body: S.settings };
    if (is('PUT', '/settings')) {
      const next = { ...S.settings, ...(body || {}) };
      if (live() && (next.bufferMs !== S.settings.bufferMs || next.testBroadcast !== S.settings.testBroadcast)) return problem(409, 'stream_running');
      S.settings = next; save(); return { body: S.settings };
    }
    if (is('POST', '/output')) {
      if (S.output !== 'idle') return problem(409, 'mode_active');
      if (!S.obs) return problem(409, 'no_input');
      S.output = 'connecting'; S.outputSince = Date.now(); S.manual = false; save();
      return { status: 202, body: { ok: true } };
    }
    if (is('DELETE', '/output')) {
      if (S.output !== 'idle') { S.output = 'idle'; S.source = 'none'; S.manual = false; S.outageStart = 0; event('Stream stopped'); save(); }
      return { status: 204 };
    }
    if (is('POST', '/output/add-time')) {
      if (!(live() && S.source === 'fallback' && S.outageStart)) return problem(409, 'not_in_outage');
      S.outageStart = Date.now(); save();
      return { body: { limitSeconds: S.settings.outageLimitMinutes * 60 } };
    }
    if (is('PUT', '/fallback/manual')) {
      if (!live()) return problem(409, 'no_input');
      S.manual = !!(body && body.active);
      if (!S.manual && S.source === 'fallback') S.fallbackSince = Math.min(S.fallbackSince, Date.now() - S.settings.minFallbackSeconds * 1000);
      save(); return { body: { manualFallback: S.manual } };
    }
    if (is('POST', '/fallback/black')) { S.fallback.source = 'black'; event('Fallback set to the black screen'); save(); return { body: fallbackClip() }; }
    if (is('POST', '/fallback/image')) { S.fallback.savedImage = true; S.fallback.source = 'image'; event('Fallback set to your picture'); save(); return { body: fallbackClip() }; }
    if (is('POST', '/fallback/video')) { S.fallback.savedVideo = true; S.fallback.source = 'video'; event('Fallback set to your video'); save(); return { body: fallbackClip() }; }
    if (is('DELETE', '/fallback')) {
      const kind = query.get('kind');
      if (kind === 'image') S.fallback.savedImage = false;
      if (kind === 'video') S.fallback.savedVideo = false;
      if (!kind || S.fallback.source === kind) S.fallback.source = 'black';
      save(); return { status: 204 };
    }
    if (is('POST', '/fallback/recording')) return problem(409, 'recording_disabled', 'Recording is not part of the demo');
    if (is('DELETE', '/fallback/recording')) return { status: 204 };
    if (is('GET', '/fallback/video')) return problem(404, 'not_found');
    if (is('GET', '/preview')) return problem(409, 'no_input', 'The video preview is not part of the demo');
    if (is('GET', '/relay-key')) return { body: { key: S.relayKey, createdAt: iso(Date.now() - 86400000) } };
    if (is('POST', '/relay-key')) { S.relayKey = 'demo-' + rand(20); save(); return { body: { key: S.relayKey, createdAt: iso(Date.now()) } }; }
    if (is('GET', '/dock')) return { body: { token: S.dockToken, createdAt: iso(Date.now() - 86400000), lastUsedAt: null } };
    if (is('POST', '/dock')) { S.dockToken = DOCK_TOKEN; save(); return { body: { token: S.dockToken, createdAt: iso(Date.now()), lastUsedAt: null } }; }
    if (is('GET', '/addresses')) {
      return { body: { required: true, maxApproved: 5, pending: [], approved: [{ id: 'a1', address: 'Example address', client: 'OBS', firstSeen: iso(Date.now() - 86400000), lastSeen: iso(Date.now() - 60000), attempts: 3, approvedAt: iso(Date.now() - 86000000), expiresAt: iso(Date.now() + 86400000 * 30), you: true }] } };
    }
    if (/^\/addresses\/[^/]+(\/approve)?$/.test(sub)) return { status: 204 };
    return problem(404, 'not_found');
  }

  // ------------------------------------------------------------- the fake fetch --
  const realFetch = window.fetch.bind(window);
  window.fetch = async function demoFetch(input, init) {
    const url = new URL(typeof input === 'string' ? input : input.url, location.href);
    if (!url.pathname.includes('/api/v1/')) return realFetch(input, init);
    const path = url.pathname.slice(url.pathname.indexOf('/api/v1/') - 0);
    const method = ((init && init.method) || 'GET').toUpperCase();
    const auth = (init && init.headers && (init.headers.Authorization || init.headers.authorization)) || '';
    const token = auth.replace(/^Bearer /, '');
    let body;
    if (init && typeof init.body === 'string') { try { body = JSON.parse(init.body); } catch { /* not JSON */ } }
    step();
    const r = route(method, path, url.searchParams, body, token);
    const status = r.status || 200;
    const payload = status === 204 || !r.body ? null : JSON.stringify(r.body);
    return new Response(payload, { status, headers: { 'Content-Type': 'application/json' } });
  };

  // Signing in is one click and a refresh: there is no Twitch to go to.
  if (!sessionStorage.getItem('lsr.token') && !localStorage.getItem('lsr.token') && !sessionStorage.getItem('lsr.demo.out')) {
    sessionStorage.setItem('lsr.token', SESSION_TOKEN);
  }
  if (!localStorage.getItem('lsr.dock')) localStorage.setItem('lsr.dock', DOCK_TOKEN);
  document.addEventListener('click', (e) => {
    if (e.target.closest && e.target.closest('#twitchSignIn')) {
      e.preventDefault(); e.stopImmediatePropagation();
      sessionStorage.removeItem('lsr.demo.out');
      sessionStorage.setItem('lsr.token', SESSION_TOKEN);
      location.reload();
    }
    if (e.target.closest && e.target.closest('#menuOut')) sessionStorage.setItem('lsr.demo.out', '1');
  }, true);

  // ------------------------------------------------------------------- the bar --
  function bar() {
    const el = document.createElement('div');
    el.id = 'demoBar';
    el.setAttribute('role', 'region');
    el.setAttribute('aria-label', 'Demo controls');
    el.innerHTML =
      '<span class="dm-text"><b>Demo.</b> Made-up data. Nothing here connects to OBS, a server or Twitch.</span>' +
      '<span class="dm-btns"><button type="button" id="dmObs"></button><button type="button" id="dmReset">Start Over</button>' +
      '<a id="dmPage"></a><a href="' + REPO + '" target="_blank" rel="noopener noreferrer">Source</a></span>';
    const css = document.createElement('style');
    css.textContent =
      '#demoBar{position:fixed;left:0;right:0;bottom:0;z-index:50;display:flex;flex-wrap:wrap;gap:8px 16px;align-items:center;justify-content:center;' +
      'padding:8px 12px;background:#1d1933;color:#e9e4ff;border-top:1px solid #4c3d8f;font:13px/1.3 system-ui,sans-serif}' +
      '#demoBar a{color:#c9b8ff}#demoBar .dm-btns{display:flex;flex-wrap:wrap;gap:8px;align-items:center}' +
      '#demoBar button{font:inherit;color:#fff;background:#6b4fd6;border:0;border-radius:6px;padding:5px 12px;cursor:pointer}' +
      '#demoBar button:hover{background:#7d63e0}#demoBar #dmReset{background:transparent;border:1px solid #4c3d8f}';
    document.head.append(css);
    document.body.append(el);
    // The bar can wrap onto two lines on a narrow screen, so the page leaves room for its real height.
    const room = () => { document.body.style.paddingBottom = el.offsetHeight + 8 + 'px'; };
    window.addEventListener('resize', room);
    room();
    const onDock = /dock(\.html)?$/.test(location.pathname);
    const page = el.querySelector('#dmPage');
    page.textContent = onDock ? 'Dashboard Demo' : 'OBS Dock Demo';
    page.href = onDock ? 'index.html' : 'dock.html';
    const obs = el.querySelector('#dmObs');
    const sync = () => { S = load(); obs.textContent = S.obs ? 'Cut OBS' : 'Bring OBS Back'; obs.title = S.obs ? 'Pretend OBS lost its connection' : 'Pretend OBS is sending again'; };
    obs.onclick = () => {
      S = load();
      S.obs = !S.obs;
      if (S.obs) { S.obsSince = Date.now(); event('OBS connected'); } else { S.obsOffAt = Date.now(); event('OBS disconnected'); }
      save(); sync();
    };
    el.querySelector('#dmReset').onclick = () => { localStorage.removeItem(SAVE); location.reload(); };
    setInterval(sync, 1000);
    sync();
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', bar); else bar();
})();
