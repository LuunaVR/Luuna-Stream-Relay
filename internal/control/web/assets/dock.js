'use strict';
// OBS dock (/dock). Small on purpose: status, start/stop with confirmation,
// fallback switch. Signs in with a limited dock token from the dashboard
// (https://.../dock#t=<token>), kept on this device.
(function () {
  const { $, api, setText } = LSR;
  const KEY = 'lsr.dock';
  const MODES = {
    public: { label: 'Public', cls: 'bad', dest: 'Twitch', tip: 'Public: Viewers see this stream and followers may be notified' },
    'private-test': { label: 'Test', cls: 'warn', dest: 'Twitch', tip: 'Twitch bandwidth test, not a public broadcast' },
    local: { label: 'Local', cls: '', dest: 'Test Receiver', tip: 'Local test, nothing is sent to Twitch' },
  };
  const S = { channel: '', info: null, status: null, busy: false, unreachable: false };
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

  // The last minute of bitrate (input purple, output blue), drawn small. The relay renews the
  // rates five times a second (a one second average, so a keyframe does not make it jump) and the
  // dock asks for them that often: a few bytes each, and a small chart redrawn five times a second,
  // which costs OBS next to nothing. It is also redrawn when the dock is resized.
  const RATE_MS = 200;      // five times a second
  const RING = 300;         // a minute of them
  let hist = null;
  let ratesAt = 0;          // when the last rates arrived
  const ringIn = [], ringOut = [];
  const pushRates = (inn, out) => {
    ringIn.push(inn); ringOut.push(out);
    if (ringIn.length > RING) { ringIn.shift(); ringOut.shift(); }
    hist = { inBps: ringIn, outBps: ringOut };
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
    const inn = (hist && hist.inBps) || [], out = (hist && hist.outBps) || [];
    const n = Math.max(inn.length, out.length);
    if (n < 2) return;
    // The scale starts a little under the lowest value, so a steady stream is a calm line and
    // a real dip is visible (it does not start at zero, which would flatten everything).
    const all = inn.concat(out).filter((v) => v > 0);
    const hi = Math.max(1e6, ...all) * 1.08;
    const lo = all.length ? Math.max(0, Math.min(...all) * 0.6) : 0;
    const x = (i) => (i / (n - 1)) * w;
    const y = (v) => h - 3 - (Math.max(0, v - lo) / Math.max(1, hi - lo)) * (h - 8);
    const pts = (arr) => arr.map((v, i) => [x(i), y(v || 0)]);
    const line = (arr, color, fill) => {
      if (arr.length < 2) return;
      const p = pts(arr);
      if (fill) {
        g.beginPath(); curve(g, p); g.lineTo(w, h); g.lineTo(0, h); g.closePath();
        const grad = g.createLinearGradient(0, 0, 0, h);
        grad.addColorStop(0, 'rgba(169, 112, 255, 0.28)'); grad.addColorStop(1, 'rgba(169, 112, 255, 0)');
        g.fillStyle = grad; g.fill();
      }
      g.beginPath(); curve(g, p);
      g.strokeStyle = color; g.lineWidth = 1.6; g.lineJoin = 'round'; g.stroke();
    };
    line(inn, '#a970ff', true);
    line(out, '#6cc4f5', false);
  }
  // The chart starts from the last minute the relay kept (one value a second, spread over the five
  // a second the live values come in), then follows the live rates.
  async function loadHistory() {
    if (!S.channel) return;
    const r = await api('GET', path('/history?seconds=60'));
    if (!r.ok) return;
    ringIn.length = 0; ringOut.length = 0;
    const a = r.data.inBps || [], b = r.data.outBps || [];
    const per = Math.max(1, Math.round((r.data.intervalSeconds || 1) * 1000 / RATE_MS));
    for (let i = 0; i < Math.max(a.length, b.length); i++) for (let k = 0; k < per; k++) pushRates(a[i] || 0, b[i] || 0);
    drawSpark();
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
      const st = S.status, live = st && st.output !== 'idle';
      setText('nIn', (st && st.inputConnected ? LSR.fmtBps(r.inBps).v : '0') + ' Mbps');
      setText('nOut', (live ? LSR.fmtBps(r.outBps).v : '0') + ' Mbps');
      drawSpark();
    } catch { /* the next one tries again */ } finally { ratesBusy = false; }
  }
  window.addEventListener('resize', drawSpark);

  async function poll() {
    const r = await api('GET', path('/status'));
    if (r.code === 'unauthorized') { showLogin('This link was revoked or is not valid'); return; }
    S.unreachable = !r.ok;
    if (r.ok) S.status = r.data;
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
    LSR.every(() => (LSR.current && !$('dMain').hidden && !ringIn.length ? loadHistory() : null), 3000);
    // A dock link carries its token in the fragment (never sent to a server).
    const frag = new URLSearchParams(location.hash.slice(1));
    const fromLink = frag.get('t');
    if (fromLink) history.replaceState(null, '', location.pathname);
    const token = fromLink || localStorage.getItem(KEY);
    if (token) await start(token); else showLogin('');
  })();
})();
