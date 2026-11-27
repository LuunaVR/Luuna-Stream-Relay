'use strict';
// Advanced tab: tracks, counters, relay process, recent events.
(function () {
  const { $, h, setText } = LSR;
  const A = LSR.app;
  const S = A.S;

  const COUNTERS = [
    ['dropped', 'Dropped', 'Packets not forwarded, this should stay at 0'],
    ['queueFull', 'Queue Full', 'Times the outgoing queue overflowed'],
    ['outputFlushes', 'Flushed', 'Times a backlog to a slow destination was discarded to catch up'],
    ['audioSilentFrames', 'Silence Filled', 'Silent audio frames inserted to bridge a switch'],
    ['malformed', 'Malformed', 'Unreadable input packets'],
    ['fallbackActivations', 'Fallbacks', 'Times the fallback video took over'],
  ];

  function renderTracks(st) {
    const rows = ((st && st.tracks) || []).map((t) => {
      const stale = t.ageMs != null && t.ageMs > 1500;
      return h('div', { class: 'row', tip: t.codec + ' · ' + t.track },
        h('span', { class: 'k' }, h('i', { class: 'dot ' + (stale ? 'warn' : 'accent') }), t.role),
        h('span', { class: 'val muted', text: t.detail || t.codec }));
    });
    $('tracks').replaceChildren(...(rows.length ? rows : [h('p', { class: 'note muted', text: 'No tracks yet' })]));
  }

  function renderCounters(st) {
    const s = (st && st.stats) || {};
    $('counters').replaceChildren(...COUNTERS.map(([k, label, tip]) => h('div', { class: 'row', tip },
      h('span', { class: 'k', text: label }), h('span', { class: 'val num' + (s[k] ? '' : ' muted'), text: String(s[k] || 0) }))));
  }

  // The stream's own numbers. How busy the relay server is lives in the Admin tab.
  function renderStream() {
    const rows = [];
    const row = (k, v, tip) => rows.push(h('div', { class: 'row', tip }, h('span', { class: 'k', text: k }), h('span', { class: 'val num', text: v })));
    const st = S.status;
    if (st) {
      if (st.inputMissingPercent != null) row('Frames Missing', Math.round(st.inputMissingPercent) + '%', 'The share of your frames that did not arrive over the last few seconds');
      row('Buffered', LSR.fmtBytes(st.bufferedBytes || 0), 'Input held back to smooth the stream');
      row('Output Queue', (st.queuedMessages || 0) + ' messages, ' + LSR.fmtBytes(st.queuedBytes || 0));
    }
    $('streamRows').replaceChildren(...rows);
  }

  function renderEvents(st) {
    const ev = ((st && st.events) || []).slice(-20).reverse();
    $('events').replaceChildren(...(ev.length ? ev.map((e) => h('li', {}, h('time', { text: LSR.fmtClock(e.time) }), h('span', { text: LSR.cap(e.message.charAt(0).toUpperCase() + e.message.slice(1)) }))) : [h('li', { class: 'muted', text: 'Nothing yet' })]));
  }

  // Tools: things that are rarely needed, kept out of the way.
  // An On / Off switch: the state is what is highlighted; pressing the other half changes it.
  function setSwitch(id, on, disabled, tip) {
    $(id + 'On').setAttribute('aria-checked', String(on));
    $(id + 'Off').setAttribute('aria-checked', String(!on));
    $(id + 'On').disabled = $(id + 'Off').disabled = disabled;
    $(id + 'Toggle').setAttribute('data-tip', tip);
  }

  function renderTools(st) {
    const live = st && st.output !== 'idle';
    const on = !!(st && st.manualFallback);
    setSwitch('fb', on, !live || S.busy || S.unreachable,
      live ? (on ? 'On: The fallback video is being sent. Off returns the stream to OBS' : 'Off: Viewers see OBS. On sends the fallback video now') : 'Only while the stream is running');
  }

  // Buffer: how long the relay holds the video before sending it on. 0 gives the least
  // delay (for games where chat plays, say) and still has the fallback if OBS drops.
  const bufText = (s) => s.toFixed(1) + ' s';
  const fillRange = (range) => range.style.setProperty('--fill', ((range.value - range.min) / (range.max - range.min)) * 100 + '%');
  function bufferNote(sec) {
    if (sec === 0) return 'No buffer: The least delay. A stall shows for a moment before the fallback takes over';
    if (sec < 1) return 'Small buffer: Low delay, less protection from short stalls';
    return '';
  }
  function renderBuffer(st) {
    const loaded = S.settings && S.settingsFor === S.channel;
    const live = st && st.output !== 'idle';
    const range = $('bufRange');
    range.disabled = !loaded || live || S.busy || S.unreachable;
    if (loaded && document.activeElement !== range) {
      const sec = S.settings.bufferMs / 1000;
      range.value = String(sec);
      setText('bufValue', bufText(sec));
      setText('bufNote', live ? 'Stop the stream to change this' : bufferNote(sec));
      fillRange(range);
    } else if (live) {
      setText('bufNote', 'Stop the stream to change this');
    }
    if (!loaded) A.loadSettings().then((ok) => { if (ok) renderBuffer(S.status); });
  }
  $('bufRange').oninput = () => {
    const sec = Number($('bufRange').value);
    setText('bufValue', bufText(sec));
    setText('bufNote', bufferNote(sec));
    fillRange($('bufRange'));
  };
  $('bufRange').onchange = () => {
    // Read the value now: A.act redraws the page first, which puts the slider back to the saved value.
    const sec = Number($('bufRange').value);
    return A.act(async () => {
      const d = await A.saveSettings({ bufferMs: Math.round(sec * 1000) });
      if (d) LSR.toast('Buffer set to ' + bufText(d.bufferMs / 1000));
    });
  };

  // Test Broadcast: on (the default) Start sends a private Twitch test; off, it goes
  // live for real. Only where the relay allows going live, and not mid-stream.
  function renderTestBroadcast(st) {
    const ch = A.chan();
    const loaded = S.settings && S.settingsFor === S.channel;
    const on = loaded ? S.settings.testBroadcast !== false : true;
    const live = st && st.output !== 'idle';
    setSwitch('tb', on, !ch.modeChoice || !loaded || live || S.busy || S.unreachable, !ch.modeChoice
      ? (ch.mode === 'local' ? 'This channel sends to a local test receiver only' : 'This relay only allows test broadcasts')
      : live ? 'Stop the stream to change this'
        : on ? 'On: Start sends a private Twitch test that nobody can watch. Turn it off to go live for real'
          : 'Off: Start goes live for real and followers may be notified');
    if (!loaded) A.loadSettings().then((ok) => { if (ok) renderTestBroadcast(S.status); });
  }

  async function setTestBroadcast(want) {
    const on = !(S.settings && S.settings.testBroadcast === false);
    if (want === on) return;
    if (on) {
      const ok = await LSR.confirm({ title: 'Turn off Test Broadcast?', body: 'The next Start goes live and followers may be notified', yes: 'Turn Off', tone: 'danger' });
      if (!ok) return;
    }
    await A.act(async () => {
      const d = await A.saveSettings({ testBroadcast: !on });
      if (!d) return;
      LSR.toast(d.testBroadcast ? 'Test Broadcast is on' : 'Test Broadcast is off, Start goes live');
      await A.refreshInfo();
    });
  }
  $('tbOn').onclick = () => setTestBroadcast(true);
  $('tbOff').onclick = () => setTestBroadcast(false);

  // Start With OBS: pressing Start Streaming in OBS starts the broadcast too (the default).
  function renderStartWithObs() {
    const loaded = S.settings && S.settingsFor === S.channel;
    const on = loaded ? S.settings.startWithObs !== false : true;
    setSwitch('sw', on, !loaded || S.busy || S.unreachable,
      on ? 'On: the broadcast starts by itself when you press Start Streaming in OBS. Turn it off to press Start Stream here yourself'
        : 'Off: press Start Stream here (or in the dock) when OBS is streaming');
  }
  const setStartWithObs = (want) => () => {
    const on = !(S.settings && S.settings.startWithObs === false);
    if (want === on) return;
    return A.act(async () => {
      const d = await A.saveSettings({ startWithObs: want });
      if (d) LSR.toast(want ? 'The broadcast starts when OBS starts' : 'Press Start Stream here to start');
    });
  };
  $('swOn').onclick = setStartWithObs(true);
  $('swOff').onclick = setStartWithObs(false);

  // Finish Fallback Video: a recorded or uploaded video is played to its end before the stream goes
  // back to OBS, even if OBS is fine again part-way through (off by default).
  function renderFinishVideo() {
    const loaded = S.settings && S.settingsFor === S.channel;
    const on = !!(loaded && S.settings.finishFallbackVideo);
    setSwitch('ff', on, !loaded || S.busy || S.unreachable,
      on ? 'On: your fallback video plays to its end before the stream goes back to OBS. It applies at once, even while you are live'
        : 'Off: the stream goes back to OBS as soon as it is stable, even in the middle of the video');
  }
  const setFinishVideo = (want) => () => {
    if (want === !!(S.settings && S.settings.finishFallbackVideo)) return;
    return A.act(async () => {
      const d = await A.saveSettings({ finishFallbackVideo: want });
      if (d) LSR.toast(want ? 'The fallback video plays to its end first' : 'Goes back to OBS as soon as it is stable');
    });
  };
  $('ffOn').onclick = setFinishVideo(true);
  $('ffOff').onclick = setFinishVideo(false);

  const forceFallback = (active) => () => {
    if (!!(S.status && S.status.manualFallback) === active) return;
    return A.act(async () => {
      const r = await LSR.api('PUT', A.chPath('/fallback/manual'), { active });
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  };
  $('fbOn').onclick = forceFallback(true);
  $('fbOff').onclick = forceFallback(false);

  A.tab('advanced', { render: (st) => { renderTools(st); renderTestBroadcast(st); renderStartWithObs(); renderFinishVideo(); renderBuffer(st); renderTracks(st); renderCounters(st); renderStream(); renderEvents(st); } });
})();
