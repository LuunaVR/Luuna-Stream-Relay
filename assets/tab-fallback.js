'use strict';
// Fallback tab: what plays when OBS is gone. Black Screen, Image or Video (uploaded or
// recorded from OBS): the one you pick is the one in use, and what you can do with it
// is centred under the choices. Below it, how long the stream may stay on the fallback.
(function () {
  const { $, api, setText } = LSR;
  const A = LSR.app;
  const S = A.S;

  // The card each kind of clip belongs to. A clip loaded from the configuration
  // file counts as Video.
  const CARD_OF = { black: 'black', image: 'image', video: 'video', recorded: 'video', file: 'video' };
  const VIDEO_MAX = 100 << 20; // the relay's limit (and 60 seconds), checked again there
  let uploading = ''; // 'video' while a video is being sent to the relay
  let downloading = false; // the saved video is being fetched
  let seconds = 15;
  let selected = '';   // the card shown as chosen
  let lastActive = ''; // to follow a change of the clip in use

  const limits = () => {
    const c = A.chan();
    return { enabled: c.recordingEnabled !== false, min: c.recordingMinSeconds || 1, max: c.recordingMaxSeconds || 60 };
  };

  const activeCard = (st) => {
    const fb = (st && st.fallback) || {};
    return fb.loaded ? CARD_OF[fb.source] || 'video' : '';
  };

  // A picture or a video that was uploaded is kept whichever fallback is in use, so only a
  // recording (or a clip from the configuration file) is lost when something else is chosen.
  const needsConfirm = (st) => {
    const fb = (st && st.fallback) || {};
    return !!fb.loaded && (fb.source === 'recorded' || fb.source === 'file');
  };

  async function replaceOk() {
    if (!needsConfirm(S.status)) return true;
    return LSR.confirm({ title: 'Replace the fallback?', body: 'This replaces your current recording', yes: 'Replace', tone: 'primary' });
  }

  // Uploading again replaces the one that is saved.
  async function replaceSavedOk(kind) {
    const fb = (S.status && S.status.fallback) || {};
    if (!(kind === 'image' ? fb.savedImage : fb.savedVideo)) return true;
    return LSR.confirm({ title: 'Replace your saved ' + kind + '?', body: 'The one you uploaded before is deleted', yes: 'Replace', tone: 'primary' });
  }

  // ------------------------------------------------------------ the choices --
  function renderChoices(st) {
    const fb = (st && st.fallback) || {};
    const active = activeCard(st);
    if (active !== lastActive) { lastActive = active; if (active) selected = active; }
    if (!selected) selected = 'black'; // Black Screen is the default
    for (const b of $('fbChoices').querySelectorAll('.choice')) {
      const src = b.dataset.src;
      const pill = b.querySelector('.pill');
      b.setAttribute('aria-checked', String(src === selected));
      b.classList.toggle('active', src === active);
      // Until something is ready, Black Screen is the one that will be used.
      const isDefault = !active && src === 'black';
      const isActive = src === active;
      pill.hidden = !isActive && !isDefault;
      pill.textContent = isActive ? 'Active' : 'Default';
      pill.setAttribute('data-tip', isActive
        ? 'Clip of ' + (fb.durationMs / 1000).toFixed(1) + ' s, ' + LSR.fmtBytes(fb.bytes) + ', it loops while OBS is away'
        : 'Made for you as soon as OBS has connected one time');
    }
    for (const [id, src] of [['pImage', 'image'], ['pVideo', 'video']]) $(id).hidden = selected !== src;
    // What can be deleted: the picture or video you uploaded (kept while something else is in
    // use), or the recording in use (the stream then goes back to the black screen).
    const src = fb.loaded ? fb.source : '';
    const busy = (st && st.recording && st.recording.state && st.recording.state !== 'idle') || uploading === 'video';
    $('imageDelete').hidden = !fb.savedImage;
    $('videoDelete').hidden = !fb.savedVideo || !!busy;
    $('videoDownload').hidden = !fb.savedVideo || !!busy;
    $('videoDownload').disabled = downloading || S.busy || S.unreachable;
    $('videoDownload').setAttribute('data-tip', A.isAdmin() ? 'Downloads the video you uploaded, as it was' : 'Downloads the video you uploaded, as it was. Once every 10 minutes');
    $('recDelete').hidden = (src !== 'recorded' && src !== 'file') || !!busy;
    $('recDelete').textContent = src === 'file' ? 'Delete Clip' : 'Delete Recording';
    // Make Active: choosing a card only looks at it; this switches the fallback to it. A picture or
    // a video can be set up and prepared first, and used when it is ready.
    const kept = selected === 'black' || (selected === 'image' && fb.savedImage) || (selected === 'video' && fb.savedVideo);
    $('fbUseLine').hidden = !(kept && selected !== active && !busy);
    $('fbUse').disabled = S.busy || S.unreachable || !generationReady(st);
    // Preview the clip that is in use (not while a new one is being made or recorded).
    $('fbPreviewLine').hidden = !(A.chan().preview && fb.loaded && active === selected && !busy && !S.unreachable);
  }

  // The relay can prepare black and image clips once it knows the encoder
  // settings, which it learns the first time OBS connects.
  const REASONS = {
    needs_obs: 'Start OBS streaming once so the relay learns your encoder settings',
    no_ffmpeg: 'Install FFmpeg with x265 on the relay host',
    disabled: 'The relay needs a data directory in its configuration',
    unsupported_stream: 'The relay cannot reproduce this encoder configuration',
  };

  const generationReady = (st) => {
    const g = (st && st.generation) || {};
    return g.available !== false && g.state !== 'working';
  };

  function renderGeneration(st) {
    const g = (st && st.generation) || {};
    const fb = (st && st.fallback) || {};
    const note = $('fbNote');
    let text = '', cls = 'note muted';
    if (uploading === 'video') { text = 'Uploading your video'; cls = 'note'; }
    else if (g.error && g.reason !== 'unsupported_stream') { text = LSR.cap('The last attempt failed: ' + g.error); cls = 'note bad'; }
    else if (g.state === 'working') { text = g.cached ? 'Switching' : g.kind === 'video' ? 'Preparing your video, this can take a while' : 'Preparing'; cls = 'note'; }
    else if (selected === 'video' && fb.readyVideo && activeCard(st) !== 'video') { text = 'Ready'; cls = 'note'; }
    else if (selected === 'image' && fb.readyImage && activeCard(st) !== 'image') { text = 'Ready'; cls = 'note'; }
    else if (g.available === false && (selected === 'black' || selected === 'image' || selected === 'video')) text = g.reason === 'unsupported_stream' && g.error ? g.error : REASONS[g.reason] || 'Not available right now';
    note.className = cls;
    note.textContent = text;
    $('imagePick').disabled = !generationReady(st) || S.busy;
    $('videoPick').disabled = !generationReady(st) || S.busy;
  }

  // "3 seconds remaining": the bar below moves a little every second.
  function remaining(rec) {
    const left = Math.max(0, Math.ceil(rec.wantSeconds - (rec.elapsedMs || 0) / 1000));
    return left + (left === 1 ? ' second remaining' : ' seconds remaining');
  }

  function renderRecord(st) {
    const rec = (st && st.recording) || {};
    const lim = limits();
    const busy = rec.state && rec.state !== 'idle';
    const usable = st && st.inputConnected && !st.inputStalled && !st.inputBehind && !st.inputProblem;
    // Any length from the least to the most the relay takes, a second at a time.
    const range = $('recRange');
    range.min = String(lim.min);
    range.max = String(lim.max);
    seconds = Math.min(lim.max, Math.max(lim.min, seconds));
    range.value = String(seconds);
    setText('recValue', seconds + ' s');
    fillRange(range);
    // While recording the choices give way to the progress.
    $('videoLine').hidden = !!busy;
    $('recBusy').hidden = !busy || rec.state === 'saving';
    $('recBarWrap').hidden = !busy;
    $('recBar').style.width = busy && rec.wantSeconds ? Math.min(100, ((rec.elapsedMs || 0) / (rec.wantSeconds * 1000)) * 100) + '%' : '0';
    $('recOpen').disabled = S.busy || !usable || !lim.enabled;
    $('recOpen').setAttribute('data-tip', !lim.enabled ? 'Recording is not set up on this relay'
      : !usable ? 'Start OBS streaming first' : 'Records what OBS sends so it matches your encoder exactly. Show your fallback scene in OBS first');
    $('recStart').disabled = S.busy || !usable || !lim.enabled;
    const msg = $('recMsg');
    msg.className = 'note';
    if (rec.error) { msg.className = 'note bad'; msg.textContent = LSR.cap(rec.error.charAt(0).toUpperCase() + rec.error.slice(1)); }
    else if (busy) msg.textContent = rec.state === 'recording' ? remaining(rec) : { waiting: 'Starting', saving: 'Saving' }[rec.state] || '';
    else if (rec.savedAt) msg.textContent = 'Saved at ' + LSR.fmtClock(rec.savedAt);
    else msg.textContent = '';
  }

  // ------------------------------------------------- the two slider settings --
  // Both are saved settings of the channel (shared with the other tabs).
  // The purple part of the track follows the value.
  const fillRange = (range) => range.style.setProperty('--fill', ((range.value - range.min) / (range.max - range.min)) * 100 + '%');
  const lossText = (v) => v + '%';

  // Minimum Fallback Time: how long the stream stays on the fallback once it has switched, for a
  // connection that keeps dropping and coming back. Default (0) is the usual rules: it switches
  // back about 10 seconds after OBS is stable. Otherwise 5 to 60 minutes in 5 minute steps; it
  // works while the stream is live.
  const HOLDS = [0, 300, 600, 900, 1200, 1500, 1800, 2100, 2400, 2700, 3000, 3300, 3600];
  const holdText = (sec) => (sec === 0 ? 'Default: about 10 s' : sec / 60 + ' min');
  const holdIndex = (sec) => HOLDS.reduce((best, v, i) => (Math.abs(v - sec) < Math.abs(HOLDS[best] - sec) ? i : best), 0);

  function renderLimit() {
    const loaded = S.settings && S.settingsFor === S.channel;
    for (const [id, valueId, key, text] of [['olRange', 'olValue', 'outageLimitMinutes', (v) => v + ' min'], ['flRange', 'flValue', 'frameLossPercent', lossText]]) {
      const range = $(id);
      range.disabled = S.busy || S.unreachable || !loaded;
      if (loaded && document.activeElement !== range) { range.value = String(S.settings[key]); setText(valueId, text(S.settings[key])); fillRange(range); }
    }
    const mf = $('mfRange');
    mf.disabled = S.busy || S.unreachable || !loaded;
    if (loaded && document.activeElement !== mf) {
      const i = holdIndex(S.settings.minFallbackSeconds || 0);
      mf.value = String(i);
      setText('mfValue', holdText(HOLDS[i]));
      fillRange(mf);
    }
  }

  $('olRange').oninput = () => { setText('olValue', $('olRange').value + ' min'); fillRange($('olRange')); };
  $('olRange').onchange = () => {
    const minutes = Number($('olRange').value); // read now: A.act redraws the page first and resets the slider
    return A.act(async () => {
      const d = await A.saveSettings({ outageLimitMinutes: minutes });
      if (d) LSR.toast('Max fallback time set to ' + d.outageLimitMinutes + ' min');
    });
  };
  $('mfRange').oninput = () => { setText('mfValue', holdText(HOLDS[Number($('mfRange').value)])); fillRange($('mfRange')); };
  $('mfRange').onchange = () => {
    const seconds = HOLDS[Number($('mfRange').value)]; // read now: A.act redraws the page first and resets the slider
    return A.act(async () => {
      const d = await A.saveSettings({ minFallbackSeconds: seconds });
      if (d) LSR.toast(seconds ? 'Stays on the fallback at least ' + holdText(seconds) : 'Switches back about 10 seconds after OBS is stable');
    });
  };
  $('flRange').oninput = () => { setText('flValue', lossText($('flRange').value)); fillRange($('flRange')); };
  $('flRange').onchange = () => {
    const percent = Number($('flRange').value); // read now, as above
    return A.act(async () => {
      const d = await A.saveSettings({ frameLossPercent: percent });
      if (d) LSR.toast('Switches to the fallback at ' + d.frameLossPercent + '% dropped frames');
    });
  };

  function render(st) {
    if (S.settingsFor !== S.channel) A.loadSettings().then(renderLimit);
    renderChoices(st);
    renderGeneration(st);
    renderRecord(st);
    renderLimit();
  }
  A.tab('fallback', { render, show: () => A.refreshInfo() });

  // ----------------------------------------------------------------- actions --
  // Picking Black Screen makes it the fallback right away. Image and Record need
  // something more from you first (a picture, a recording), then they take over.
  // Switches the fallback to the chosen one. A prepared picture, video or black screen is kept, so
  // this takes no preparing; the relay says "Switching" for a moment.
  $('fbUse').onclick = async () => {
    const kind = selected;
    if (!generationReady(S.status)) return;
    if (!(await replaceOk())) return;
    await A.act(async () => {
      const r = await api('POST', A.chPath(kind === 'black' ? '/fallback/black' : '/fallback/' + kind + '?use=saved'), {});
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  };

  for (const b of $('fbChoices').querySelectorAll('.choice')) {
    b.onclick = () => {
      selected = b.dataset.src;
      renderChoices(S.status);
      renderGeneration(S.status);
    };
  }
  $('recRange').oninput = () => {
    seconds = Number($('recRange').value);
    setText('recValue', seconds + ' s');
    fillRange($('recRange'));
  };
  // Record Video asks how long in a window, then starts at once.
  $('recOpen').onclick = async () => {
    if (!(await replaceOk())) return;
    renderRecord(S.status);
    $('recDialog').showModal();
  };
  $('fbPreview').onclick = () => LSR.previewFallback();
  $('recCloseBtn').onclick = () => $('recDialog').close();
  $('recStart').onclick = async () => {
    $('recDialog').close();
    await A.act(async () => {
      const r = await api('POST', A.chPath('/fallback/recording'), { seconds });
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  };
  $('recCancel').onclick = () => A.act(async () => {
    const r = await api('DELETE', A.chPath('/fallback/recording'));
    if (!r.ok) LSR.toast(LSR.errorText(r), true);
  });

  // Download Video: the uploaded video, as it was uploaded. The request carries the sign-in in its
  // header (there is no link to share), once every 10 minutes unless an administrator.
  $('videoDownload').onclick = async () => {
    if (downloading) return;
    downloading = true;
    renderChoices(S.status);
    try {
      const resp = await fetch(A.chPath('/fallback/video'), { headers: { Authorization: 'Bearer ' + LSR.current }, cache: 'no-store' });
      if (!resp.ok) {
        let data = null;
        try { data = await resp.json(); } catch { /* no body */ }
        LSR.toast(resp.status === 429 && data && data.detail ? LSR.cap(data.detail) : resp.status === 404 ? 'There is no uploaded video' : LSR.errorText({ code: data && data.code, data }), true);
        return;
      }
      const blob = await resp.blob();
      const m = /filename="([^"]+)"/.exec(resp.headers.get('Content-Disposition') || '');
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = m ? m[1] : 'fallback-video';
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 60000);
    } catch {
      LSR.toast('The download did not finish', true);
    } finally {
      downloading = false;
      renderChoices(S.status);
    }
  };

  // Delete: the saved picture or video goes for good (and the black screen takes over if it was
  // the one in use); a recording in use goes and the black screen takes over again.
  async function deleteFallback(kind, title, body) {
    const ok = await LSR.confirm({ title, body, yes: 'Delete', tone: 'danger' });
    if (!ok) return;
    await A.act(async () => {
      const fb = (S.status && S.status.fallback) || {};
      const r = await api('DELETE', A.chPath('/fallback' + (kind ? '?kind=' + kind : '')));
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
      else if (!kind || fb.source === kind) selected = 'black';
    });
  }
  const inUse = (kind) => { const fb = (S.status && S.status.fallback) || {}; return fb.loaded && fb.source === kind; };
  $('imageDelete').onclick = () => deleteFallback('image', 'Delete your saved image?',
    inUse('image') ? 'The fallback goes back to the black screen' : 'It will no longer be saved');
  $('videoDelete').onclick = () => deleteFallback('video', 'Delete your saved video?',
    inUse('video') ? 'The fallback goes back to the black screen' : 'It will no longer be saved');
  $('recDelete').onclick = () => deleteFallback('', ($('recDelete').textContent || '').includes('Clip') ? 'Delete the clip?' : 'Delete the recording?',
    'The fallback goes back to the black screen');

  $('imagePick').onclick = () => $('imageFile').click();
  $('imageFile').onchange = async () => {
    const f = $('imageFile').files[0];
    $('imageFile').value = '';
    if (!f) return;
    if (f.size > 20 << 20) { LSR.toast(LSR.errorText({ code: 'image_too_large' }), true); return; }
    if (!(await replaceSavedOk('image'))) return;
    await A.act(async () => {
      const r = await LSR.upload('POST', A.chPath('/fallback/image'), f, f.type || 'application/octet-stream');
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  };

  // A video is sent as it is; the relay checks it (container, codec, picture size,
  // length) and prepares it, which takes minutes, followed in the note below the choices.
  $('videoPick').onclick = () => $('videoFile').click();
  $('videoFile').onchange = async () => {
    const f = $('videoFile').files[0];
    $('videoFile').value = '';
    if (!f) return;
    if (f.size > VIDEO_MAX) { LSR.toast('That video is larger than 100 MB', true); return; }
    if (!(await replaceSavedOk('video'))) return;
    uploading = 'video';
    renderGeneration(S.status);
    try {
      await A.act(async () => {
        const r = await LSR.upload('POST', A.chPath('/fallback/video'), f, f.type || 'application/octet-stream');
        uploading = '';
        if (!r.ok) LSR.toast(LSR.errorText(r), true);
      });
    } finally { uploading = ''; renderGeneration(S.status); }
  };
})();
