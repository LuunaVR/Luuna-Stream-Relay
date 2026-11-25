'use strict';
// Fallback tab: what plays when OBS is gone. Black Screen, Image, Video or a
// Record of OBS: the one you pick is the one in use. Below it, how long the
// stream may stay on the fallback.
(function () {
  const { $, api, setText } = LSR;
  const A = LSR.app;
  const S = A.S;

  // The card each kind of clip belongs to. A clip loaded from the configuration
  // file counts as Video.
  const CARD_OF = { black: 'black', image: 'image', recorded: 'record', file: 'video' };
  let seconds = 15;
  let selected = '';   // the card shown as chosen
  let lastActive = ''; // to follow a change of the clip in use

  const limits = () => {
    const c = A.chan();
    return { enabled: c.recordingEnabled !== false, min: c.recordingMinSeconds || 15, max: c.recordingMaxSeconds || 120 };
  };

  const activeCard = (st) => {
    const fb = (st && st.fallback) || {};
    return fb.loaded ? CARD_OF[fb.source] || 'video' : '';
  };

  // Replacing a recording or a picture loses it, so that asks first.
  const needsConfirm = (st) => {
    const fb = (st && st.fallback) || {};
    return !!fb.loaded && (fb.source === 'recorded' || fb.source === 'image' || fb.source === 'file');
  };

  async function replaceOk() {
    if (!needsConfirm(S.status)) return true;
    return LSR.confirm({ title: 'Replace the fallback?', body: 'This replaces your current fallback', yes: 'Replace', tone: 'primary' });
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
      pill.hidden = src !== active && !isDefault;
      pill.textContent = isDefault ? 'Default' : 'Active';
      pill.setAttribute('data-tip', src === active
        ? 'Clip of ' + (fb.durationMs / 1000).toFixed(1) + ' s, ' + LSR.fmtBytes(fb.bytes) + ', it loops while OBS is away'
        : isDefault ? 'Made for you as soon as OBS has connected one time' : '');
    }
    for (const [id, src] of [['pImage', 'image'], ['pVideo', 'video'], ['pRecord', 'record']]) $(id).hidden = selected !== src;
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
    const note = $('fbNote');
    let text = '', cls = 'note muted';
    if (g.error && g.reason !== 'unsupported_stream') { text = 'The last attempt failed: ' + g.error; cls = 'note bad'; }
    else if (g.state === 'working') { text = 'Preparing'; cls = 'note'; }
    else if (g.available === false && (selected === 'black' || selected === 'image')) text = g.reason === 'unsupported_stream' && g.error ? g.error : REASONS[g.reason] || 'Not available right now';
    note.className = cls;
    note.textContent = text;
    $('imagePick').disabled = !generationReady(st) || S.busy;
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
    for (const b of $('recQuick').querySelectorAll('button')) {
      const sec = Number(b.dataset.sec);
      b.hidden = sec < lim.min || sec > lim.max;
      b.setAttribute('aria-checked', String(sec === seconds));
    }
    $('recQuick').hidden = !!busy;
    $('recUnit').hidden = !!busy;
    $('recStart').hidden = !!busy;
    $('recCancel').hidden = !busy || rec.state === 'saving';
    $('recBarWrap').hidden = !busy;
    $('recBar').style.width = busy && rec.wantSeconds ? Math.min(100, ((rec.elapsedMs || 0) / (rec.wantSeconds * 1000)) * 100) + '%' : '0';
    $('recStart').disabled = S.busy || !usable || !lim.enabled;
    const msg = $('recMsg');
    msg.className = 'note';
    if (rec.error) { msg.className = 'note bad'; msg.textContent = rec.error.charAt(0).toUpperCase() + rec.error.slice(1); }
    else if (!lim.enabled) msg.textContent = 'Recording is not set up on this relay';
    else if (busy) msg.textContent = rec.state === 'recording' ? remaining(rec) : { waiting: 'Starting', saving: 'Saving' }[rec.state] || '';
    else if (!usable) msg.textContent = 'Start OBS streaming first';
    else if (rec.savedAt) msg.textContent = 'Saved at ' + LSR.fmtClock(rec.savedAt);
    else msg.textContent = '';
  }

  // ------------------------------------------------- the two slider settings --
  // Both are saved settings of the channel (shared with the other tabs).
  // The purple part of the track follows the value.
  const fillRange = (range) => range.style.setProperty('--fill', ((range.value - range.min) / (range.max - range.min)) * 100 + '%');
  const lossText = (v) => v + '%';

  function renderLimit() {
    const loaded = S.settings && S.settingsFor === S.channel;
    for (const [id, valueId, key, text] of [['olRange', 'olValue', 'outageLimitMinutes', (v) => v + ' min'], ['flRange', 'flValue', 'frameLossPercent', lossText]]) {
      const range = $(id);
      range.disabled = S.busy || S.unreachable || !loaded;
      if (loaded && document.activeElement !== range) { range.value = String(S.settings[key]); setText(valueId, text(S.settings[key])); fillRange(range); }
    }
  }

  $('olRange').oninput = () => { setText('olValue', $('olRange').value + ' min'); fillRange($('olRange')); };
  $('olRange').onchange = () => A.act(async () => {
    const d = await A.saveSettings({ outageLimitMinutes: Number($('olRange').value) });
    if (d) LSR.toast('Max fallback time set to ' + d.outageLimitMinutes + ' min');
  });
  $('flRange').oninput = () => { setText('flValue', lossText($('flRange').value)); fillRange($('flRange')); };
  $('flRange').onchange = () => A.act(async () => {
    const d = await A.saveSettings({ frameLossPercent: Number($('flRange').value) });
    if (d) LSR.toast('Switches to the fallback at ' + d.frameLossPercent + '% dropped frames');
  });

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
  async function useBlack() {
    const fb = (S.status && S.status.fallback) || {};
    if (fb.loaded && fb.source === 'black') return;
    if (!generationReady(S.status)) return; // the note under the choices says why
    if (!(await replaceOk())) { selected = lastActive || 'black'; renderChoices(S.status); return; }
    await A.act(async () => {
      const r = await api('POST', A.chPath('/fallback/black'), {});
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  }

  for (const b of $('fbChoices').querySelectorAll('.choice')) {
    b.onclick = async () => {
      selected = b.dataset.src;
      renderChoices(S.status);
      renderGeneration(S.status);
      if (selected === 'black') await useBlack();
    };
  }
  for (const b of $('recQuick').querySelectorAll('button')) {
    b.onclick = () => { seconds = Number(b.dataset.sec); renderRecord(S.status); };
  }
  $('recStart').onclick = async () => {
    if (!(await replaceOk())) return;
    await A.act(async () => {
      const r = await api('POST', A.chPath('/fallback/recording'), { seconds });
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
    });
  };
  $('recCancel').onclick = () => A.act(async () => {
    const r = await api('DELETE', A.chPath('/fallback/recording'));
    if (!r.ok) LSR.toast(LSR.errorText(r), true);
  });

  $('imagePick').onclick = () => $('imageFile').click();
  $('imageFile').onchange = async () => {
    const f = $('imageFile').files[0];
    $('imageFile').value = '';
    if (!f) return;
    if (f.size > 20 << 20) { LSR.toast(LSR.errorText({ code: 'image_too_large' }), true); return; }
    if (!(await replaceOk())) return;
    await A.act(async () => {
      const r = await LSR.upload('POST', A.chPath('/fallback/image'), f, f.type || 'application/octet-stream');
      if (!r.ok) LSR.toast(LSR.errorText(r), true);
      else LSR.toast('Preparing your picture');
    });
  };
})();
