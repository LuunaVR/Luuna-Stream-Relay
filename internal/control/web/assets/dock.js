'use strict';
// OBS dock (/dock). Small on purpose: status, start/stop with confirmation,
// fallback switch. Signs in with a limited dock token from the dashboard
// (https://.../dock#t=<token>), kept on this device.
(function () {
  const { $, api, setText } = LSR;
  const KEY = 'lsr.dock';
  const MODES = {
    public: { label: 'Live', cls: 'bad', dest: 'Twitch', tip: 'Live: Viewers see this stream and followers may be notified' },
    'private-test': { label: 'Test Broadcast', cls: 'warn', dest: 'Twitch', tip: 'Twitch bandwidth test, not a public broadcast' },
    local: { label: 'Local', cls: '', dest: 'Test Receiver', tip: 'Local test, nothing is sent to Twitch' },
  };
  const S = { channel: '', info: null, status: null, busy: false, unreachable: false };
  // The channel's own details (its mode, whether Test Broadcast is on) change from the dashboard,
  // so they are read again every few seconds and the dock follows without being reloaded.
  const INFO_MS = 5000;
  let infoAt = 0;
  const mode = () => (S.status && S.status.output !== 'idle' && S.status.mode) || (S.info && S.info.mode) || 'local';
  const path = (suffix) => '/api/v1/channels/' + encodeURIComponent(S.channel) + suffix;

  function showLogin(message) {
    $('dMain').hidden = true;
    $('dLogin').hidden = false;
    if (message) { $('dLoginMsg').textContent = message; $('dLoginMsg').className = 'note bad'; }
    LSR.current = '';
    localStorage.removeItem(KEY);
  }

  async function start(token) {
    LSR.current = token;
    const me = await api('GET', '/api/v1/me');
    if (!me.ok) { showLogin(me.code === 'unauthorized' ? 'This link was revoked or is not valid' : LSR.errorText(me)); return false; }
    let channel = me.data.channelId;
    if (!channel) {
      const list = await api('GET', '/api/v1/channels');
      channel = list.ok && list.data.items[0] && list.data.items[0].id;
    }
    if (!channel) { showLogin('No channel for this sign-in'); return false; }
    S.channel = channel;
    const info = await api('GET', path(''));
    S.info = info.ok ? info.data : null;
    infoAt = Date.now();
    localStorage.setItem(KEY, token);
    $('dLogin').hidden = true;
    $('dMain').hidden = false;
    await poll();
    return true;
  }

  // A row of the signal list: its dot, a word for how it is, and a tooltip.
  function setPill(id, cls, tip, value) {
    const el = $(id);
    el.firstElementChild.className = 'dot ' + cls;
    el.setAttribute('data-tip', tip);
    const v = el.querySelector('.v');
    if (v) v.textContent = value || '';
  }

  function render() {
    const st = S.status;
    const mi = MODES[mode()] || MODES.local;
    const chip = $('dMode');
    chip.className = 'pill' + (mi.cls ? ' ' + mi.cls : '');
    chip.textContent = mi.label;
    chip.setAttribute('data-tip', mi.tip);
    // Only the exceptions are named: a Test Broadcast or a local test. A normal broadcast says nothing.
    chip.hidden = mode() === 'public';
    setText('pOutName', mi.dest);

    let text = 'Connecting', dot = 'off', sub = '', tip = '';
    if (S.unreachable) { text = 'Offline'; dot = 'bad'; tip = 'The dock cannot reach the relay'; }
    else if (st) {
      const live = st.output !== 'idle';
      const since = st.liveSince ? LSR.fmtDuration(Date.now() - Date.parse(st.liveSince)) : '';
      if (!live) { text = 'Waiting...'; dot = 'off'; tip = st.inputConnected ? 'Waiting for you to press Start Stream. OBS is already sending to the relay' : 'Waiting for OBS to start streaming to the relay, and for you to press Start Stream'; }
      else if (st.output === 'connecting') { text = 'Connecting'; dot = 'warn'; }
      else if (st.output === 'reconnecting') { text = 'Reconnecting'; dot = 'warn'; tip = 'The destination dropped, reconnecting'; }
      else if (st.source === 'fallback') { text = 'Fallback'; dot = 'info'; sub = since; tip = 'The fallback video is playing so viewers keep a stream, it ends when OBS reconnects'; }
      else if (st.source === 'none') { text = 'No Video'; dot = 'bad'; tip = 'Nothing is available to send'; }
      else { text = mode() === 'public' ? 'Live' : 'Streaming'; dot = 'ok'; sub = since; tip = mi.tip; }
    }
    $('dDot').className = 'dot ' + dot;
    $('dHero').className = 'hero' + (dot === 'off' ? '' : ' ' + dot);
    setText('dState', text);
    setText('dSub', sub);
    $('dState').setAttribute('data-tip', tip);

    const live = !!st && st.output !== 'idle';
    const t = $('dToggle');
    t.textContent = live ? 'Stop Stream' : 'Start Stream';
    t.className = 'btn dockbtn ' + (live ? 'danger' : 'primary');
    t.disabled = !st || S.unreachable || S.busy;

    // Signal path.
    if (st) {
      let obs = 'off', obsTip = 'OBS is not sending to the relay', obsWord = 'Not sending';
      if (st.inputProblem) { obs = 'bad'; obsTip = LSR.cap('Input rejected: ' + st.inputProblem); obsWord = 'Rejected'; }
      else if (st.inputConnected && (st.inputBehind || st.inputStalled)) { obs = 'warn'; obsTip = st.inputBehind ? 'OBS is falling behind' : 'OBS has stalled'; obsWord = st.inputBehind ? 'Behind' : 'Stalled'; }
      else if (st.inputConnected) { obs = 'ok'; obsTip = 'OBS is sending'; obsWord = 'Sending'; }
      else if (live) { obs = 'bad'; }
      setPill('pObs', obs, obsTip, obsWord);
      const relayCls = live && st.source === 'none' ? 'bad' : live && st.source === 'fallback' ? 'warn' : 'ok';
      const relayWord = !live ? 'Standing by' : st.source === 'fallback' ? 'Fallback' : st.source === 'none' ? 'No video' : 'Passing through';
      setPill('pRelay', relayCls, live ? (st.source === 'fallback' ? 'Playing the fallback video' : 'Passing OBS through') : 'Standing by', relayWord);
      const oc = st.output === 'live' ? 'ok' : st.output === 'idle' ? 'off' : 'warn';
      const outWord = st.output === 'live' ? 'Live' : st.output === 'idle' ? 'Idle' : LSR.cap(st.output);
      setPill('pOut', oc, live ? 'Sending to ' + mi.dest : 'Not streaming', outWord);
      $('lObs').classList.toggle('on', obs === 'ok');
      $('lOut').classList.toggle('on', st.output === 'live');
    }
    // The numbers and the chart move five times a second from /rates; this only fills them in
    // until those have started (or if they stop).
    if (Date.now() - ratesAt > 2000) {
      setText('nIn', (st && st.inputConnected ? LSR.fmtBps(st.inputBitrateBps).v : '0') + ' Mbps');
      setText('nOut', (live ? LSR.fmtBps(st.outputBitrateBps).v : '0') + ' Mbps');
    }
    setText('nFps', st && st.inputConnected && st.inputFps ? st.inputFps.toFixed(1) : '-');

    // Time left before the broadcast ends while OBS is away.
    const o = st && st.outage;
    $('dOutage').hidden = !o;
    if (o) {
      setText('dOutageTime', Math.floor(o.remainingSeconds / 60) + ':' + String(o.remainingSeconds % 60).padStart(2, '0'));
      $('dOutage').classList.toggle('urgent', o.remainingSeconds <= 120);
      $('dAdd').disabled = S.busy || S.unreachable;
      $('dAdd').setAttribute('data-tip', 'Starts the countdown again from the full ' + Math.round(o.limitSeconds / 60) + ' minutes');
    }

    // One line for the most important problem.
    let msg = '', bad = false;
    if (st && st.fallbackHold) { const left = st.fallbackHold.remainingSeconds; msg = (st.fallbackHold.kind === 'video' ? 'OBS is back, finishing the fallback video ' : st.fallbackHold.inputReady ? 'OBS is back, holding the fallback ' : 'Holding the fallback ') + Math.floor(left / 60) + ':' + String(left % 60).padStart(2, '0') + ' more'; }
    else if (st && st.inputProblem) { msg = 'OBS input rejected'; bad = true; }
    else if (st && !st.fallbackLoaded && !live) { msg = 'No fallback yet, set one up in the dashboard'; }
    else if (S.info && S.info.keySource === 'twitch' && S.info.twitchConnected === false) { msg = 'Twitch not connected, connect it on the dashboard'; bad = true; }
    $('dAlert').hidden = !msg;
    $('dAlert').className = 'note-card' + (bad ? ' bad' : '');
    $('dAlert').textContent = msg;
  }

  // The last minute of bitrate (input purple, output blue), drawn small. The relay renews the rates
  // five times a second (the average of the last two seconds, so a keyframe does not make it jump)
  // and the dock asks for them that often: a few bytes each. Each value is smoothed a little more
  // as it arrives, and the chart is drawn about thirty times a second with every value placed by
  // the time it arrived, so the line slides left continuously instead of stepping five times a
  // second. A small canvas drawn thirty times a second costs OBS next to nothing, and nothing is
  // drawn while the dock is hidden.
  const RATE_MS = 200;      // the rates are asked for five times a second
  const SPAN = 60000;       // the chart shows the last minute
  const SMOOTH_MS = 700;    // time constant of the smoothing of each arriving value
  const FRAME_MS = 33;      // redrawn about thirty times a second
  const samples = [];       // { t, i, o }: when it arrived, the input and the output, smoothed
  let ratesAt = 0;          // when the last rates arrived
  // The two numbers under the chart are steadier than the chart: each is smoothed over a few
  // seconds and the text is written once a second, so it can be read.
  const NUM_MS = 2500;      // time constant of the smoothing of the numbers
  const NUM_EVERY = 1000;   // the numbers are rewritten once a second
  let numIn = null, numOut = null, numAt = 0, numLast = 0;
  let scaleHi = 0, scaleLo = 0;
  const pushRates = (inn, out, t) => {
    t = t === undefined ? performance.now() : t;
    const last = samples[samples.length - 1];
    let i = inn, o = out;
    if (last) {
      const k = 1 - Math.exp(-Math.max(1, t - last.t) / SMOOTH_MS);
      i = last.i + (inn - last.i) * k;
      o = last.o + (out - last.o) * k;
    }
    samples.push({ t, i, o });
    while (samples.length > 2 && samples[1].t < t - SPAN - 2000) samples.shift();
  };
  function curve(g, pts) {
    g.moveTo(pts[0][0], pts[0][1]);
    for (let i = 1; i < pts.length; i++) {
      const mx = (pts[i - 1][0] + pts[i][0]) / 2;
      g.bezierCurveTo(mx, pts[i - 1][1], mx, pts[i][1], pts[i][0], pts[i][1]);
    }
  }
  function drawSpark() {
    const c = $('dSpark');
    if (!c || !c.clientWidth) return;
    const w = c.clientWidth, h = c.clientHeight, dpr = window.devicePixelRatio || 1;
    if (c.width !== Math.round(w * dpr) || c.height !== Math.round(h * dpr)) { c.width = Math.round(w * dpr); c.height = Math.round(h * dpr); }
    const g = c.getContext('2d');
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, w, h);
    if (samples.length < 2) return;
    const now = performance.now(), t0 = now - SPAN;
    const vis = samples.filter((p) => p.t >= t0 - 1500);
    if (vis.length < 2) return;
    // The line goes on to the right edge with the latest value, so it never stops short.
    const end = vis[vis.length - 1];
    vis.push({ t: now, i: end.i, o: end.o });
    // The scale starts a little under the lowest value, so a steady stream is a calm line and a
    // real dip is visible (it does not start at zero, which would flatten everything). It eases
    // toward its target, so it does not jump when a high or low value leaves the chart.
    const all = [];
    for (const p of vis) { if (p.i > 0) all.push(p.i); if (p.o > 0) all.push(p.o); }
    const targetHi = Math.max(1e6, ...all) * 1.08;
    const targetLo = all.length ? Math.max(0, Math.min(...all) * 0.6) : 0;
    if (!scaleHi) { scaleHi = targetHi; scaleLo = targetLo; }
    scaleHi += (targetHi - scaleHi) * 0.08;
    scaleLo += (targetLo - scaleLo) * 0.08;
    const x = (t) => ((t - t0) / SPAN) * w;
    const y = (v) => h - 3 - (Math.max(0, v - scaleLo) / Math.max(1, scaleHi - scaleLo)) * (h - 8);
    const line = (key, color, fill) => {
      const p = vis.map((q) => [x(q.t), y(q[key] || 0)]);
      if (fill) {
        g.beginPath(); curve(g, p); g.lineTo(w, h); g.lineTo(x(vis[0].t), h); g.closePath();
        const grad = g.createLinearGradient(0, 0, 0, h);
        grad.addColorStop(0, 'rgba(169, 112, 255, 0.28)'); grad.addColorStop(1, 'rgba(169, 112, 255, 0)');
        g.fillStyle = grad; g.fill();
      }
      g.beginPath(); curve(g, p);
      g.strokeStyle = color; g.lineWidth = 1.6; g.lineJoin = 'round'; g.stroke();
    };
    line('i', '#a970ff', true);
    line('o', '#6cc4f5', false);
  }
  let lastFrame = 0;
  function frame(ts) {
    requestAnimationFrame(frame);
    if (ts - lastFrame < FRAME_MS || document.hidden || $('dMain').hidden) return;
    lastFrame = ts;
    drawSpark();
  }
  requestAnimationFrame(frame);
  // The chart starts from the last minute the relay kept (one value a second), then follows the
  // live rates.
  async function loadHistory() {
    if (!S.channel) return;
    const r = await api('GET', path('/history?seconds=60'));
    if (!r.ok) return;
    samples.length = 0;
    const a = r.data.inBps || [], b = r.data.outBps || [];
    const step = (r.data.intervalSeconds || 1) * 1000, n = Math.max(a.length, b.length), now = performance.now();
    for (let k = 0; k < n; k++) pushRates(a[k] || 0, b[k] || 0, now - (n - 1 - k) * step);
  }
  let ratesBusy = false;
  async function pollRates() {
    if (ratesBusy || !S.channel || !LSR.current || $('dMain').hidden || document.hidden) return;
    ratesBusy = true;
    try {
      const ctl = new AbortController();
      const timer = setTimeout(() => ctl.abort(), 1500);
      const resp = await fetch(path('/rates'), { headers: { Authorization: 'Bearer ' + LSR.current }, cache: 'no-store', signal: ctl.signal });
      clearTimeout(timer);
      if (!resp.ok) return;
      const r = await resp.json();
      ratesAt = Date.now();
      pushRates(r.inBps || 0, r.outBps || 0);
      const now = performance.now();
      if (numIn === null) { numIn = r.inBps || 0; numOut = r.outBps || 0; } else {
        const k = 1 - Math.exp(-Math.max(1, now - numLast) / NUM_MS);
        numIn += ((r.inBps || 0) - numIn) * k;
        numOut += ((r.outBps || 0) - numOut) * k;
      }
      numLast = now;
      if (now - numAt >= NUM_EVERY) {
        numAt = now;
        const st = S.status, live = st && st.output !== 'idle';
        setText('nIn', (st && st.inputConnected ? LSR.fmtBps(numIn).v : '0') + ' Mbps');
        setText('nOut', (live ? LSR.fmtBps(numOut).v : '0') + ' Mbps');
      }
    } catch { /* the next one tries again */ } finally { ratesBusy = false; }
  }

  async function poll() {
    const r = await api('GET', path('/status'));
    if (r.code === 'unauthorized') { showLogin('This link was revoked or is not valid'); return; }
    S.unreachable = !r.ok;
    if (r.ok) S.status = r.data;
    if (r.ok && Date.now() - infoAt >= INFO_MS) {
      infoAt = Date.now();
      const info = await api('GET', path(''));
      if (info.ok) S.info = info.data;
    }
    render();
    if (r.ok && LSR.dockAsk) LSR.dockAsk.update(r.data, path(''));
  }

  async function act(fn) {
    if (S.busy) return;
    S.busy = true;
    render();
    try { await fn(); } finally { S.busy = false; await poll(); }
  }

  $('dToggle').onclick = async () => {
    const st = S.status;
    if (!st || S.busy) return;
    const live = st.output !== 'idle';
    const m = mode();
    const ok = await LSR.confirm(live
      ? { title: 'Stop stream?', body: m === 'public' ? 'Viewers will lose the stream' : 'Ends the session', yes: 'Stop', tone: 'danger' }
      : LSR.startPrompt(m));
    if (!ok) return;
    await act(async () => {
      const r = live ? await api('DELETE', path('/output')) : await api('POST', path('/output'), { confirmMode: m });
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  };
  $('dAdd').onclick = () => act(async () => {
    const r = await api('POST', path('/output/add-time'));
    if (!r.ok) LSR.toast(LSR.errorText(r), true);
  });

  (async () => {
    LSR.every(() => (LSR.current && !$('dMain').hidden ? poll() : null), 1000);
    setInterval(pollRates, RATE_MS);
    LSR.every(() => (LSR.current && !$('dMain').hidden && !samples.length ? loadHistory() : null), 3000);
    // A dock link carries its token in the fragment (never sent to a server).
    const frag = new URLSearchParams(location.hash.slice(1));
    const fromLink = frag.get('t');
    if (fromLink) history.replaceState(null, '', location.pathname);
    const token = fromLink || localStorage.getItem(KEY);
    if (token) await start(token); else showLogin('');
  })();
})();
