'use strict';
// The preview: a button next to Start Stream that opens a window with the relay's video
// converted to 480p: what goes out while a stream runs, what OBS sends before it starts,
// or the fallback when OBS is not there (nothing goes to Twitch for a preview). The
// picture is shown only when enough has been received to play smoothly ("Loading
// Preview" until then), the sound plays when the stream has it (Sound On / Off in the corner),
// and it closes by itself after a minute. The
// Fallback tab opens the same window on the fallback itself (LSR.previewFallback), whatever
// OBS is doing.
// Nothing runs on the relay while it is closed.
(function () {
  const { $, setText } = LSR;
  const A = LSR.app;
  const S = A.S;

  const NOTES = {
    input: 'This is a preview of what the relay is receiving from OBS, converted to 480p.',
    output: 'This is a preview of what the relay is sending, converted to 480p.',
    fallback: 'This is a preview of your fallback, converted to 480p.',
  };
  const READY_SECONDS = 1.5; // how much video is received before it is shown

  let want = '';          // '' for what goes out or what OBS sends, 'fallback' for the fallback clip itself
  let soundOn = true;     // what the viewer chose; a browser that refuses sound starts it off
  let hasSound = false;   // the current preview carries sound
  let run = 0;            // which playback is current (a new one replaces the old)
  let abort = null;       // cancels the request of the current playback
  let timer = 0;
  let closeTimer = 0;
  let urlInUse = '';
  let autoRestarts = 0;   // consecutive restarts after the relay moved the preview (not asked by the viewer)
  // Desktop browsers and Android have MediaSource; iPhones only have ManagedMediaSource (iOS 17.1 and newer).
  const decoder = () => window.MediaSource || window.ManagedMediaSource || null;

  // The Sound button follows the video element: it is there only when the preview has sound.
  function showSound() {
    const b = $('pvSound');
    b.hidden = !hasSound;
    b.setAttribute('aria-pressed', String(!$('pvVideo').muted));
    b.textContent = $('pvVideo').muted ? 'Sound Off' : 'Sound On';
  }

  function message(text) {
    setText('pvMsg', text || '');
    $('pvMsg').hidden = !text;
    $('pvVideo').style.visibility = text ? 'hidden' : 'visible';
  }

  function stopTimers() {
    clearInterval(timer); timer = 0;
    clearTimeout(closeTimer); closeTimer = 0;
    setText('pvTimer', '');
  }

  function release() {
    const v = $('pvVideo');
    try { v.pause(); } catch { /* nothing playing */ }
    v.removeAttribute('src');
    if (urlInUse) { URL.revokeObjectURL(urlInUse); urlInUse = ''; }
    try { v.load(); } catch { /* nothing loaded */ }
  }

  // Ends the current playback: the request is cancelled, so the relay stops at once.
  function stop() {
    run++;
    hasSound = false;
    showSound();
    if (abort) { abort(); abort = null; }
    stopTimers();
    release();
  }

  // Time left, counted from when the relay started the preview; at zero the window closes.
  function countdown(endAt) {
    clearInterval(timer);
    const tick = () => {
      const left = Math.max(0, Math.round((endAt - Date.now()) / 1000));
      setText('pvTimer', Math.floor(left / 60) + ':' + String(left % 60).padStart(2, '0'));
    };
    tick();
    timer = setInterval(tick, 500);
    clearTimeout(closeTimer);
    closeTimer = setTimeout(close, Math.max(0, endAt - Date.now()));
  }

  async function play(again) {
    stop();
    if (!again) autoRestarts = 0;
    const mine = run;
    setText('pvNote', '');
    message('Loading Preview');
    const ctl = new AbortController();
    abort = () => ctl.abort();
    const opened = Date.now();
    let resp;
    try {
      resp = await fetch(A.chPath('/preview' + (want ? '?source=' + want : '')), { headers: { Authorization: 'Bearer ' + LSR.current }, signal: ctl.signal, cache: 'no-store' });
    } catch {
      if (mine === run) failed('The preview is not reachable');
      return;
    }
    if (mine !== run) return;
    if (!resp.ok) {
      let data = null;
      try { data = await resp.json(); } catch { /* no body */ }
      failed(resp.status === 409 ? (want === 'fallback' ? 'There is no fallback to preview yet' : 'There is nothing to preview right now') : LSR.errorText({ code: data && data.code, data }));
      return;
    }
    const codec = resp.headers.get('X-Codec') || '';
    const type = 'video/mp4; codecs="' + codec + '"';
    hasSound = codec.includes('mp4a');
    const MS = decoder();
    if (!MS || !MS.isTypeSupported(type)) {
      ctl.abort();
      failed(MS ? 'This browser cannot play the preview' : 'This browser cannot play the preview, iPhones need iOS 17.1 or newer');
      return;
    }
    setText('pvNote', NOTES[resp.headers.get('X-Preview-Source')] || NOTES.output);
    const max = Number(resp.headers.get('X-Preview-Max-Seconds')) || 60;
    countdown(opened + max * 1000);
    const ms = new MS();
    const video = $('pvVideo');
    video.disableRemotePlayback = true; // ManagedMediaSource (iPhone) needs this, and it does no harm elsewhere
    urlInUse = URL.createObjectURL(ms);
    video.src = urlInUse;
    await new Promise((resolve) => ms.addEventListener('sourceopen', resolve, { once: true }));
    if (mine !== run) return;
    const sb = ms.addSourceBuffer(type);
    const queue = [];
    let shown = false;
    const pump = () => {
      if (mine !== run || sb.updating || ms.readyState !== 'open') return;
      if (queue.length) { try { sb.appendBuffer(queue.shift()); } catch { /* the source buffer was closed */ } return; }
      const b = video.buffered;
      if (!b.length) return;
      const start = b.start(0), end = b.end(b.length - 1);
      if (!shown) {
        // Nothing is shown until there is enough to play without stalling, and it starts from the first picture.
        if (end - start >= READY_SECONDS) {
          shown = true;
          video.currentTime = start;
          message('');
          video.muted = !soundOn;
          showSound();
          video.play().catch(() => {
            // A browser may refuse to play with sound before the viewer has done something: play without it.
            video.muted = true;
            showSound();
            video.play().catch(() => { /* the viewer can press play */ });
          });
        }
        return;
      }
      if (video.currentTime - start > 10) { try { sb.remove(start, video.currentTime - 5); } catch { /* nothing to remove */ } return; }
      if (end - video.currentTime > 1.5) video.currentTime = end - 0.3; // stay at the live edge
    };
    sb.addEventListener('updateend', pump);
    const reader = resp.body.getReader();
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done || mine !== run) break;
        queue.push(value);
        pump();
      }
    } catch {
      if (mine !== run) return; // closed by the viewer
    }
    if (mine !== run) return;
    // The stream ended. At the end of the minute the window closes; earlier it ended
    // because the relay moved the preview (the stream started or stopped, OBS came or
    // went), so it carries on with what is there now.
    const played = Date.now() - opened;
    if (played >= (max - 3) * 1000) { close(); return; }
    if (shown && played >= 1500 && autoRestarts < 5) { autoRestarts++; play(true); return; }
    failed('The preview stopped');
  }

  $('pvSound').onclick = () => {
    const v = $('pvVideo');
    v.muted = !v.muted;
    soundOn = !v.muted;
    showSound();
  };

  function failed(text) {
    stop();
    message(text);
  }

  function open(source) {
    want = source === 'fallback' ? 'fallback' : '';
    const dlg = $('pvDialog');
    if (!dlg.open) dlg.showModal();
    play(false);
  }
  function close() {
    stop();
    const dlg = $('pvDialog');
    if (dlg.open) dlg.close();
  }

  $('pvOpen').onclick = () => open('');
  LSR.previewFallback = () => open('fallback');
  $('pvClose').onclick = close;
  $('pvDialog').addEventListener('close', stop);
  $('pvDialog').addEventListener('cancel', stop);
  A.onChannelChange = ((before) => () => { if (before) before(); close(); })(A.onChannelChange);

  // The button: only where the relay can do it, and only when there is something to show:
  // OBS is sending, a stream is running, or there is a fallback to look at.
  function render(st) {
    const something = !!st && (st.inputConnected || st.output !== 'idle' || (st.fallback && st.fallback.loaded));
    $('pvOpen').hidden = !(A.chan().preview && something && !S.unreachable);
    $('pvOpen').setAttribute('data-tip', 'Watch it for up to a minute, nothing is sent to Twitch for this');
  }
  const tab = A.tabs.dashboard;
  const base = tab && tab.render;
  A.tabs.dashboard = Object.assign({}, tab, { render: (st) => { if (base) base(st); render(st); } });
})();
