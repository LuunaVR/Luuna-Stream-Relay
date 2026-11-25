'use strict';
// OBS dock (/dock). Small on purpose: status, start/stop with confirmation,
// fallback switch. Signs in with a limited dock token from the dashboard
// (https://.../dock#t=<token>), kept on this device.
(function () {
  const { $, api, setText } = LSR;
  const KEY = 'lsr.dock';
  const MODES = {
    public: { label: 'Public', cls: 'bad', dest: 'Twitch', tip: 'Public: viewers see this stream and followers may be notified' },
    'private-test': { label: 'Test', cls: 'warn', dest: 'Twitch (Test)', tip: 'Twitch bandwidth test, not a public broadcast' },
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

  function setPill(id, cls, tip) {
    const el = $(id);
    el.firstElementChild.className = 'dot ' + cls;
    el.setAttribute('data-tip', tip);
  }

  function render() {
    const st = S.status;
    const mi = MODES[mode()] || MODES.local;
    const chip = $('dMode');
    chip.className = 'chip' + (mi.cls ? ' ' + mi.cls : '');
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
    setText('dState', text);
    setText('dSub', sub);
    $('dState').setAttribute('data-tip', tip);

    const live = !!st && st.output !== 'idle';
    const t = $('dToggle');
    t.textContent = live ? 'Stop Stream' : 'Start Stream';
    t.className = 'btn big wide ' + (live ? 'danger' : 'primary');
    t.disabled = !st || S.unreachable || S.busy;

    // Signal path.
    if (st) {
      let obs = 'off', obsTip = 'OBS is not sending to the relay';
      if (st.inputProblem) { obs = 'bad'; obsTip = 'Input rejected: ' + st.inputProblem; }
      else if (st.inputConnected && (st.inputBehind || st.inputStalled)) { obs = 'warn'; obsTip = st.inputBehind ? 'OBS is falling behind' : 'OBS has stalled'; }
      else if (st.inputConnected) { obs = 'ok'; obsTip = 'OBS is sending'; }
      else if (live) { obs = 'bad'; }
      setPill('pObs', obs, obsTip);
      setPill('pRelay', live && st.source === 'none' ? 'bad' : live && st.source === 'fallback' ? 'warn' : 'ok', live ? (st.source === 'fallback' ? 'Playing the fallback video' : 'Passing OBS through') : 'Standing by');
      const oc = st.output === 'live' ? 'ok' : st.output === 'idle' ? 'off' : 'warn';
      setPill('pOut', oc, live ? 'Sending to ' + mi.dest : 'Not streaming');
    }
    setText('nIn', st && st.inputConnected ? LSR.fmtBps(st.inputBitrateBps).v : '0');
    setText('nOut', live ? LSR.fmtBps(st.outputBitrateBps).v : '0');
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
    if (st && st.inputProblem) { msg = 'OBS input rejected'; bad = true; }
    else if (st && !st.fallbackLoaded && !live) { msg = 'No fallback yet, set one up in the dashboard'; }
    else if (S.info && S.info.keySource === 'twitch' && S.info.twitchConnected === false) { msg = 'Twitch not connected, connect it on the dashboard'; bad = true; }
    $('dAlert').hidden = !msg;
    $('dAlert').className = 'alert-line' + (bad ? ' bad' : '');
    $('dAlert').textContent = msg;
  }

  async function poll() {
    const r = await api('GET', path('/status'));
    if (r.code === 'unauthorized') { showLogin('This link was revoked or is not valid'); return; }
    S.unreachable = !r.ok;
    if (r.ok) S.status = r.data;
    render();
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
    // A dock link carries its token in the fragment (never sent to a server).
    const frag = new URLSearchParams(location.hash.slice(1));
    const fromLink = frag.get('t');
    if (fromLink) history.replaceState(null, '', location.pathname);
    const token = fromLink || localStorage.getItem(KEY);
    if (token) await start(token); else showLogin('');
  })();
})();
