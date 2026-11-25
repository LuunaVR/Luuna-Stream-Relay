'use strict';
// Dashboard tab: state, Start/Stop, signal path, alerts, bitrate.
(function () {
  const { $, h, api, icon, setText } = LSR;
  const A = LSR.app;
  const S = A.S;

  function reasonFallback(st) {
    if (st.manualFallback) return 'Switched manually';
    if (st.inputLossy) return 'Too many frames missing';
    if (st.inputBehind) return 'OBS falling behind';
    if (st.inputStalled) return 'OBS stalled';
    if (!st.inputConnected) return 'OBS disconnected';
    return 'OBS input unavailable';
  }

  function derive(st) {
    const mi = A.modeInfo();
    if (S.unreachable) return { text: 'Offline', dot: 'bad', sub: 'Relay not reachable', tip: 'The page cannot reach the relay right now' };
    if (!st) return { text: 'Connecting', dot: 'off', sub: '', tip: '' };
    if (st.output === 'idle') {
      // Grey until the stream is running, whether or not OBS is already sending.
      return st.inputConnected
        ? { text: 'Waiting...', dot: 'off', sub: 'OBS connected', tip: 'Waiting for you to press Start Stream. OBS is already sending to the relay' }
        : { text: 'Waiting...', dot: 'off', sub: 'OBS not connected', tip: 'Waiting for OBS to start streaming to the relay, and for you to press Start Stream' };
    }
    const since = st.liveSince ? LSR.fmtDuration(Date.now() - Date.parse(st.liveSince)) : '';
    if (st.output === 'connecting') return { text: 'Connecting', dot: 'warn', sub: 'to ' + mi.dest, tip: 'Opening the outgoing connection' };
    if (st.output === 'reconnecting') return { text: 'Reconnecting', dot: 'warn', sub: 'to ' + mi.dest, tip: 'The destination dropped, the relay is reconnecting on the same timeline' };
    if (st.source === 'fallback') return { text: 'Fallback', dot: 'info', sub: reasonFallback(st) + (since ? ' · ' + since : ''), tip: 'The fallback video is playing so viewers keep a stream, it ends when OBS reconnects' };
    if (st.source === 'none') return { text: 'No Video', dot: 'bad', sub: 'No input and no fallback', tip: 'Nothing is available to send' };
    const word = A.mode() === 'public' ? 'Live' : A.mode() === 'private-test' ? 'Test Live' : 'Local Test';
    return { text: word, dot: 'ok', sub: since, tip: mi.tip };
  }

  function nodeState(el, link, cls) {
    el.className = 'node' + (cls ? ' ' + cls : '');
    if (link) link.className = 'link' + (cls === 'ok' || cls === 'warn' ? ' ' + cls : '');
  }
  const videoTrack = (st) => (st.tracks || []).find((t) => /^Video/.test(t.role));

  function renderPath(st) {
    const mi = A.modeInfo();
    setText('outName', mi.dest);
    if (!st || S.unreachable) {
      nodeState($('nodeObs'), $('link1'), 'off'); nodeState($('nodeRelay'), $('link2'), 'bad'); nodeState($('nodeOut'), null, 'off');
      setText('obsSub', '-'); setText('relaySub', S.unreachable ? 'Offline' : '-'); setText('outSub', '-');
      return;
    }
    const live = st.output !== 'idle';
    const vt = videoTrack(st);
    let cls = 'off', txt = 'Waiting';
    if (st.inputProblem) { cls = 'bad'; txt = 'Rejected'; }
    else if (st.inputConnected && st.inputLossy) { cls = 'warn'; txt = 'Dropping Frames'; }
    else if (st.inputConnected && st.inputBehind) { cls = 'warn'; txt = 'Falling Behind'; }
    else if (st.inputConnected && st.inputStalled) { cls = 'warn'; txt = 'Stalled'; }
    else if (st.inputConnected) { cls = 'ok'; txt = vt && vt.width ? vt.width + '×' + vt.height + (st.inputFps ? ' · ' + Math.round(st.inputFps) + ' fps' : '') : 'Connected'; }
    else if (live) { cls = 'bad'; txt = 'Not Connected'; }
    nodeState($('nodeObs'), $('link1'), cls);
    setText('obsSub', txt);
    $('nodeObs').setAttribute('data-tip', st.inputProblem ? 'The relay refused this input: ' + st.inputProblem : vt ? (vt.detail || 'Video') + (st.inputFps ? ', ' + st.inputFps.toFixed(2) + ' fps' : '') : 'OBS is not sending to the relay');

    nodeState($('nodeRelay'), $('link2'), 'ok');
    const src = !live ? 'Standing By' : st.source === 'fallback' ? 'Fallback Video' : st.source === 'input' ? 'Passing OBS Through' : 'No Video';
    if (live && st.source === 'fallback') nodeState($('nodeRelay'), $('link2'), 'warn');
    if (live && st.source === 'none') nodeState($('nodeRelay'), $('link2'), 'bad');
    setText('relaySub', src);
    $('nodeRelay').setAttribute('data-tip', 'The relay copies OBS frames without re-encoding and switches to the fallback video if OBS stops, on the same outgoing connection');

    let oc = 'off', ot = 'Not Streaming';
    if (st.output === 'connecting') { oc = 'warn'; ot = 'Connecting'; }
    else if (st.output === 'reconnecting') { oc = 'warn'; ot = 'Reconnecting'; }
    else if (live) { oc = 'ok'; const b = LSR.fmtBps(st.outputBitrateBps); ot = b.v + ' ' + b.u; }
    nodeState($('nodeOut'), null, oc);
    if (!live) $('link2').className = 'link';
    setText('outSub', ot);
    $('nodeOut').setAttribute('data-tip', mi.tip);
  }

  function renderAlerts(st) {
    const list = [];
    // An alert with a target tab is a button that opens it.
    const add = (cls, text, tip, tab) => list.push(tab
      ? h('button', { class: 'alert action ' + cls, type: 'button', tip, onclick: () => A.showTab(tab) }, icon('alert'), h('span', { text }))
      : h('div', { class: 'alert ' + cls, tip }, icon('alert'), h('span', { text })));
    if (S.unreachable) add('bad', 'Relay not responding');
    else if (st) {
      if (st.inputProblem) add('bad', 'OBS input rejected', st.inputProblem);
      if (st.fallbackProblem) add('bad', 'Fallback clip does not match the stream', st.fallbackProblem);
      if (!st.fallbackLoaded && st.output === 'idle') add('warn', 'No fallback yet, set one up in the Fallback tab', 'The stream cannot start without a compatible fallback video', 'fallback');
      const ch = A.chan();
      if (ch.keySource === 'twitch' && ch.twitchConnected === false) add('bad', 'Connect Twitch to start streaming', 'The relay reads your stream key from Twitch when you start, connect it on the Connections tab', 'connections');
    }
    $('alerts').replaceChildren(...list);
  }

  function renderStats(st) {
    const on = st && st.inputConnected;
    const live = st && st.output !== 'idle';
    setText('tIn', on ? LSR.fmtBps(st.inputBitrateBps).v : '0');
    setText('tOut', live ? LSR.fmtBps(st.outputBitrateBps).v : '0');
    const fps = on && st.inputFps ? st.inputFps.toFixed(1) : '-';
    setText('tFps', fps);
    $('uFps').hidden = fps === '-';
  }

  // The bitrate chart. It can show any stretch up to the length of the running
  // stream; what happened before the page was opened comes from the relay's history,
  // and new samples are added as the page polls.
  const chart = new LSR.Chart($('chart'));
  const CM = LSR.chartMath;
  let zoomKey = null;   // the viewer's choice; null means the default (two minutes)
  let shown = '';       // the zoom buttons as drawn
  let loadedFor = '';   // the channel and stream the history was fetched for
  let reload = false;   // fetch again (zoom changed, page became visible)
  let generation = 0;
  let lastPush = 0;
  let clockShift = 0;   // the relay's clock to this page's, from the last history answer

  // How long the stream has run, in seconds (0 when none is running).
  function streamSeconds(st) {
    const s = st && st.session;
    return s ? Math.max(0, (Date.now() - Date.parse(s.startedAt)) / 1000) : 0;
  }

  async function loadHistory(seconds) {
    const mine = ++generation;
    const r = await api('GET', A.chPath('/history?seconds=' + Math.min(21600, Math.ceil(seconds) + 30)));
    if (mine !== generation) return;
    if (!r.ok) { reload = true; return; }
    const recv = Date.now();
    const shift = recv - Date.parse(r.data.to);
    clockShift = shift;
    const old = CM.historyPoints(r.data).map((p) => ({ t: p.t + shift, in: p.in, out: p.out }));
    const newest = old.length ? old[old.length - 1].t : 0;
    chart.setPoints(old.concat(chart.points.filter((p) => p.t > newest)));
  }

  function syncChart(st) {
    const opts = CM.zoomOptions(streamSeconds(st));
    const pick = CM.pickZoom(opts, zoomKey);
    const seconds = pick ? pick.seconds : 120;
    chart.setWindow(seconds);
    // The whole stream starts at its own start, so the left edge stays put while it grows.
    chart.setStart(pick && pick.key === 'stream' && st.session ? Date.parse(st.session.startedAt) + clockShift : null);

    const box = $('chartZoom');
    box.hidden = opts.length < 2;
    const sig = opts.map((o) => o.key).join(',') + '|' + (pick ? pick.key : '');
    if (sig !== shown) {
      shown = sig;
      box.replaceChildren(...opts.map((o) => h('button', {
        type: 'button', role: 'radio', 'aria-checked': String(!!pick && pick.key === o.key),
        tip: o.key === 'stream' ? 'The whole stream so far' : 'The last ' + CM.words(o.seconds),
        onclick: () => { zoomKey = o.key; reload = true; syncChart(S.status); },
      }, o.label)));
    }

    const key = S.channel + '|' + (st && st.session ? st.session.startedAt : '');
    if (key !== loadedFor || reload) {
      loadedFor = key;
      reload = false;
      loadHistory(seconds);
    }
  }

  A.onStatus = (st) => {
    const now = Date.now();
    const step = Math.max(1, chartStepSeconds()) * 1000;
    if (now - lastPush >= step - 100) {
      lastPush = now;
      chart.push(now, st.inputConnected ? st.inputBitrateBps : 0, st.output !== 'idle' ? st.outputBitrateBps : 0);
    }
    syncChart(st);
  };
  // One live sample per this many seconds, so wide views stay light.
  function chartStepSeconds() { return Math.ceil(chart.windowMs / 1000 / 720); }
  A.onChannelChange = () => { chart.setPoints([]); loadedFor = ''; lastPush = 0; };
  document.addEventListener('visibilitychange', () => { if (!document.hidden) reload = true; });
  chart.start();

  function renderChart(st) { syncChart(st); }

  // Time left before the broadcast ends while OBS is away.
  const clock = (sec) => Math.floor(sec / 60) + ':' + String(sec % 60).padStart(2, '0');
  function renderOutage(st) {
    const o = st && st.outage;
    $('outage').hidden = !o;
    if (!o) return;
    setText('outageTime', clock(o.remainingSeconds));
    $('outage').classList.toggle('urgent', o.remainingSeconds <= 120);
    const b = $('outageAdd');
    b.disabled = S.busy || S.unreachable;
    b.setAttribute('data-tip', 'Starts the countdown again from the full ' + Math.round(o.limitSeconds / 60) + ' minutes');
  }

  function render(st) {
    const d = derive(st);
    $('stateDot').className = 'dot ' + d.dot;
    setText('stateText', d.text);
    setText('stateSub', d.sub);
    $('stateText').setAttribute('data-tip', d.tip);

    const live = st && st.output !== 'idle';
    const t = $('toggle');
    t.textContent = live ? 'Stop Stream' : 'Start Stream';
    t.className = 'btn big ' + (live ? 'danger' : 'primary');
    t.disabled = !st || S.unreachable || S.busy;

    renderPath(st);
    renderOutage(st);
    renderAlerts(st);
    renderStats(st);
    renderChart(st);
  }
  A.tab('dashboard', { render, resize: () => chart.draw(Date.now()) });

  // Start and Stop always ask first.
  $('toggle').onclick = async () => {
    const st = S.status;
    if (!st || S.busy) return;
    const live = st.output !== 'idle';
    const m = A.mode();
    const ok = await LSR.confirm(live
      ? { title: 'Stop stream?', body: m === 'public' ? 'Viewers will lose the stream' : 'Ends the outgoing session', yes: 'Stop', tone: 'danger' }
      : LSR.startPrompt(m));
    if (!ok) return;
    await A.act(async () => {
      const r = live ? await api('DELETE', A.chPath('/output')) : await api('POST', A.chPath('/output'), { confirmMode: m });
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  };

  $('outageAdd').onclick = () => A.act(async () => {
    const r = await api('POST', A.chPath('/output/add-time'));
    if (!r.ok) LSR.toast(LSR.errorText(r), true);
    else LSR.toast('Time added, the stream ends after ' + Math.round(r.data.limitSeconds / 60) + ' min without OBS');
  });

})();
