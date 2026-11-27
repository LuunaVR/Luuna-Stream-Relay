'use strict';
// Admin tab (admins only): how busy the relay server is, how much each streamer
// has used it, every channel and user with a Stop Stream button, and the logs.
(function () {
  const { $, h, api, setText } = LSR;
  const A = LSR.app;
  const S = A.S;
  const MODE = { public: 'Live', 'private-test': 'Test Broadcast', local: 'Local Test' };
  let timer = 0;
  let range = '7d';
  let tick = 0;

  const bps = (n) => { const b = LSR.fmtBps(n); return b.v + ' ' + b.u; };
  const GB = 1e9;
  // 1.5 h, 42 min, 3 h 05 min
  const span = (sec) => {
    sec = Math.max(0, Math.round(sec));
    if (sec < 60) return sec + ' s';
    const m = Math.floor(sec / 60);
    if (m < 60) return m + ' min';
    return Math.floor(m / 60) + ' h ' + String(m % 60).padStart(2, '0') + ' min';
  };
  const hours = (sec) => (sec / 3600).toFixed(sec >= 36000 ? 0 : 1);
  const when = (iso) => (iso ? new Date(iso).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '-');
  // A size that reads well from KB to TB.
  const size = (bytes) => {
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let v = bytes, i = 0;
    while (v >= 1000 && i < units.length - 1) { v /= 1000; i++; }
    return { v: v >= 100 || i === 0 ? String(Math.round(v)) : v.toFixed(1), u: units[i] };
  };
  const sizeText = (bytes) => { const s = size(bytes); return s.v + ' ' + s.u; };

  // A streamer's name with their profile picture, like the Users table.
  function who(userId, hasPicture, name) {
    const avatar = h('span', { class: 'avatar' });
    LSR.setAvatar(avatar, hasPicture && userId ? '/api/v1/users/' + userId + '/avatar' : '', name || '?');
    return h('span', { class: 'swho' }, avatar, h('span', { text: name }));
  }

  // ------------------------------------------------------- current sessions --
  // The streams running now (the channels that are not idle), refreshed every few seconds.
  async function loadChannels() {
    const r = await api('GET', '/api/v1/admin/channels');
    if (!r.ok) { $('admChannels').replaceChildren(h('tr', {}, h('td', { colspan: '7', class: 'muted', text: LSR.errorText(r) }))); return; }
    const running = r.data.items.filter((c) => c.output !== 'idle' && c.output !== 'unavailable');
    $('admChannels').replaceChildren(...(running.length ? running.map((c) => {
      const name = c.ownerName || c.ownerUserId || c.id;
      return h('tr', {},
        h('td', {}, who(c.ownerUserId, c.ownerHasPicture, name)),
        h('td', { text: MODE[c.mode] || c.mode }),
        h('td', {}, h('span', { class: 'badge ' + (c.source === 'fallback' ? 'info' : 'ok'), text: c.source === 'fallback' ? 'Fallback' : c.output === 'live' ? 'Live' : c.output.charAt(0).toUpperCase() + c.output.slice(1) })),
        h('td', { class: 'num', text: c.liveSince ? span((Date.now() - Date.parse(c.liveSince)) / 1000) : '-' }),
        h('td', { class: 'num', text: c.inputConnected ? bps(c.inputBitrateBps) : '-' }),
        h('td', { class: 'num', text: bps(c.outputBitrateBps) }),
        h('td', {}, h('button', { class: 'btn small danger', type: 'button', text: 'Stop Stream', tip: 'Ends their stream now, for example when they cannot reach the dashboard themselves', onclick: async () => {
          const ok = await LSR.confirm({ title: 'Stop ' + name + '?', body: 'Ends their stream right now', yes: 'Stop Stream', tone: 'danger' });
          if (!ok) return;
          const d = await api('DELETE', '/api/v1/channels/' + encodeURIComponent(c.id) + '/output');
          LSR.toast(d.ok ? 'Stopped ' + name : LSR.errorText(d), !d.ok);
          loadChannels();
          loadMetrics();
        } })));
    }) : [h('tr', {}, h('td', { colspan: '7', class: 'muted', text: 'Nothing is streaming right now' }))]));
  }

  // ---------------------------------------------------------- access requests --
  const STATUS = { pending: 'Waiting', approved: 'Approved', denied: 'Declined', revoked: 'Removed' };

  async function decide(row, what, title, body, yes, tone) {
    if (title) {
      const ok = await LSR.confirm({ title, body, yes, tone });
      if (!ok) return;
    }
    const d = await api('POST', '/api/v1/admin/access/' + row.userId + '/' + what);
    LSR.toast(d.ok ? { approve: 'Approved', deny: 'Declined', revoke: 'Access removed' }[what] : LSR.errorText(d), !d.ok);
    loadAccess();
    loadUsers();
    loadChannels();
  }

  async function loadAccess() {
    const r = await api('GET', '/api/v1/admin/access');
    const card = $('admAccCard');
    if (!r.ok || !r.data.enabled) { card.hidden = true; return; }
    card.hidden = false;
    S.me.pendingAccess = r.data.waiting;
    if (A.renderAccount) A.renderAccount();
    const items = r.data.items;
    $('admAccess').replaceChildren(...(items.length ? items.map((p) => {
      const name = p.displayName || p.login || 'User ' + p.userId;
      const who2 = who(p.userId, p.hasPicture, name);
      const actions = [];
      if (p.status === 'pending') {
        actions.push(h('button', { class: 'btn small primary', type: 'button', text: 'Approve', tip: 'Makes their channel, and they can carry on', onclick: () => decide(p, 'approve') }));
        actions.push(h('button', { class: 'btn small ghost', type: 'button', text: 'Decline', tip: 'They can ask again after a day', onclick: () => decide(p, 'deny', 'Decline ' + name + '?', 'They are told, and can ask again after a day', 'Decline', 'danger') }));
      } else if (p.status === 'approved') {
        actions.push(h('button', { class: 'btn small ghost', type: 'button', text: 'Remove Access', tip: 'Stops their stream, signs them out and switches their channel off', onclick: () => decide(p, 'revoke', 'Remove access for ' + name + '?', 'Their stream stops and they are signed out. Approving them again brings their channel back', 'Remove Access', 'danger') }));
      } else {
        actions.push(h('button', { class: 'btn small ghost', type: 'button', text: 'Approve', tip: 'Gives them access again', onclick: () => decide(p, 'approve') }));
      }
      const current = p.termsVersion === r.data.termsVersion;
      return h('tr', {},
        h('td', {}, who2, p.login && p.login !== name.toLowerCase() ? h('span', { class: 'muted', text: '  ' + p.login }) : null),
        h('td', {}, h('span', { class: 'badge ' + (p.status === 'approved' ? 'ok' : p.status === 'pending' ? 'info' : ''), text: STATUS[p.status] || p.status })),
        h('td', { text: p.requestedAt ? when(p.requestedAt) : '-' }),
        h('td', { text: p.termsVersion ? p.termsVersion + (current ? '' : ' (older)') : '-', tip: p.termsAcceptedAt ? 'Accepted ' + when(p.termsAcceptedAt) : '' }),
        h('td', {}, h('div', { class: 'btnrow' }, ...actions)));
    }) : [h('tr', {}, h('td', { colspan: '5', class: 'muted', text: 'Nobody has asked for access' }))]));
  }

  // ----------------------------------------------------------------- users --
  async function loadUsers() {
    const r = await api('GET', '/api/v1/admin/users');
    if (!r.ok) { $('admUsers').replaceChildren(h('tr', {}, h('td', { colspan: '7', class: 'muted', text: LSR.errorText(r) }))); return; }
    $('admUsers').replaceChildren(...r.data.items.map((u) => {
      const avatar = h('span', { class: 'avatar' });
      LSR.setAvatar(avatar, u.hasPicture ? '/api/v1/users/' + u.userId + '/avatar' : '', u.displayName || u.login || '?');
      return h('tr', {},
        h('td', { class: 'name' }, avatar, h('span', { text: u.displayName || u.login || 'User ' + u.userId })),
        h('td', { text: u.admin ? 'Admin' : 'Streamer' }),
        h('td', {}, h('span', { class: 'badge ' + (u.twitchConnected ? 'ok' : ''), text: u.twitchConnected ? 'Connected' : 'Not Connected' })),
        h('td', { text: u.channels.join(', ') || '-' }),
        h('td', { class: 'num', text: String(u.sessions) }),
        h('td', { class: 'num', text: String(u.dockLinks) }),
        h('td', {}, h('div', { class: 'btnrow' },
          h('button', { class: 'btn small ghost', type: 'button', text: 'Sign Out', tip: 'Ends all their browser sign-ins, their Twitch connection stays', disabled: !u.sessions, onclick: async () => {
            const d = await api('DELETE', '/api/v1/admin/users/' + u.userId + '/sessions');
            LSR.toast(d.ok ? 'Signed out' : LSR.errorText(d), !d.ok);
            loadUsers();
          } }),
          h('button', { class: 'btn small ghost', type: 'button', text: 'Disconnect', tip: 'Removes their Twitch connection, they can connect again. Their sign-ins and dock link stay', disabled: !u.twitchConnected, onclick: async () => {
            const ok = await LSR.confirm({ title: 'Disconnect ' + (u.displayName || u.login) + '?', body: 'They cannot start a stream until they connect Twitch again', yes: 'Disconnect', tone: 'danger' });
            if (!ok) return;
            const d = await api('DELETE', '/api/v1/admin/users/' + u.userId + '/twitch');
            LSR.toast(d.ok ? 'Disconnected' : LSR.errorText(d), !d.ok);
            loadUsers();
          } }))));
    }));
  }

  // ----------------------------------------------------------------- usage --
  function renderMetrics(m) {
    const t = m.totals;
    setText('aNow', String(m.running.length));
    setText('aHours', hours(t.liveSeconds));
    setText('aSessions', String(t.sessions));
    const out = size(t.outBytes), inn = size(t.inBytes);
    setText('aOut', out.v); setText('aOutU', out.u);
    setText('aIn', inn.v); setText('aInU', inn.u);
    setText('aFallback', hours(t.fallbackSeconds));

    $('admStreamers').replaceChildren(...(m.streamers.length ? m.streamers.map((s) => h('tr', {},
      h('td', {}, who(s.ownerUserId, s.ownerHasPicture, s.ownerName || s.ownerUserId || s.channel), ' ', h('span', { class: 'dot ' + (s.streaming ? 'ok' : 'off'), tip: s.streaming ? 'Streaming now' : 'Not streaming' })),
      h('td', { class: 'num', text: s.liveSeconds ? hours(s.liveSeconds) + ' h' : '-' }),
      h('td', { class: 'num', text: String(s.sessions) }),
      h('td', { class: 'num', text: s.longestSeconds ? span(s.longestSeconds) : '-' }),
      h('td', { class: 'num', text: s.outBytes ? sizeText(s.outBytes) : '-' }),
      h('td', { class: 'num', text: s.avgOutKbps ? (s.avgOutKbps / 1000).toFixed(1) + ' Mbps' : '-', tip: s.avgInKbps ? 'Average from OBS ' + (s.avgInKbps / 1000).toFixed(1) + ' Mbps' : '' }),
      h('td', { class: 'num', text: s.fallbackSeconds ? span(s.fallbackSeconds) : '-' }),
      h('td', { text: s.streaming ? 'Now' : when(s.lastEnded) }))) : [h('tr', {}, h('td', { colspan: '8', class: 'muted', text: 'No channels' }))]));

    // One bar per day, as tall as the day's stream hours.
    const days = m.daily;
    const top = Math.max(1, ...days.map((d) => d.liveSeconds));
    $('dayBars').replaceChildren(...days.map((d) => {
      const fill = h('i', { class: 'barfill' + (d.liveSeconds ? '' : ' none') });
      fill.style.height = d.liveSeconds ? Math.max(3, (d.liveSeconds / top) * 100) + '%' : '2px';
      return h('div', { class: 'barcol', tip: d.date + ': ' + (d.liveSeconds ? hours(d.liveSeconds) + ' h, ' + d.sessions + (d.sessions === 1 ? ' session' : ' sessions') + ', ' + sizeText(d.outBytes) + ' out' : 'no streams') }, fill);
    }));
    setText('dayNote', days.length ? 'Stream hours per day (UTC), the tallest bar is ' + hours(top) + ' h' : '');
  }

  async function loadMetrics() {
    const r = await api('GET', '/api/v1/admin/metrics?range=' + range);
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    renderMetrics(r.data);
    // The channel filter of the logs lists every channel.
    const sel = $('logChannel');
    const have = new Set(Array.from(sel.querySelectorAll('option')).map((o) => o.value));
    for (const s of r.data.streamers) {
      if (!have.has(s.channel)) sel.append(h('option', { value: s.channel, text: s.channel }));
    }
  }

  async function loadSessions() {
    const r = await api('GET', '/api/v1/admin/sessions?limit=25');
    if (!r.ok) return;
    $('admSessions').replaceChildren(...(r.data.items.length ? r.data.items.map((s) => h('tr', {},
      h('td', { text: when(s.ended) }),
      h('td', {}, who(s.ownerUserId, s.ownerHasPicture, s.ownerName || s.channel)),
      h('td', { text: MODE[s.mode] || s.mode }),
      h('td', { class: 'num', text: s.liveSeconds ? span(s.liveSeconds) : 'Never live' }),
      h('td', { class: 'num', text: s.outBytes ? sizeText(s.outBytes) : '-' }),
      h('td', { class: 'num', text: s.fallbackSeconds ? span(s.fallbackSeconds) : '-' }),
      h('td', { text: (s.reason || '').charAt(0).toUpperCase() + (s.reason || '').slice(1) }))) : [h('tr', {}, h('td', { colspan: '7', class: 'muted', text: 'No finished streams yet' }))]));
  }

  // ------------------------------------------------------------------ logs --
  async function loadLogs() {
    const q = new URLSearchParams({ level: $('logLevel').value, limit: '150' });
    if ($('logChannel').value) q.set('channel', $('logChannel').value);
    if ($('logSearch').value.trim()) q.set('q', $('logSearch').value.trim());
    const r = await api('GET', '/api/v1/admin/logs?' + q.toString());
    if (!r.ok) { $('logList').replaceChildren(h('li', { class: 'muted', text: LSR.errorText(r) })); return; }
    $('logList').replaceChildren(...(r.data.items.length ? r.data.items.map((e) => h('li', {},
      h('time', { text: LSR.fmtClock(e.time) }),
      h('span', { class: 'lv ' + e.level, text: e.level === 'WARN' ? 'Warn' : e.level.charAt(0) + e.level.slice(1).toLowerCase() }),
      h('span', {}, LSR.cap(e.message), e.attrs ? h('span', { class: 'at', text: Object.entries(e.attrs).map(([k, v]) => k + '=' + v).join('  ') }) : null))) : [h('li', { class: 'muted', text: 'Nothing matches' })]));
  }

  // ------------------------------------------------------------------ tab --
  for (const b of $('admRange').querySelectorAll('button')) {
    b.onclick = () => {
      range = b.dataset.range;
      for (const o of $('admRange').querySelectorAll('button')) o.setAttribute('aria-checked', String(o === b));
      loadMetrics();
    };
  }
  $('logLevel').onchange = loadLogs;
  $('logChannel').onchange = loadLogs;
  let searchTimer = 0;
  $('logSearch').oninput = () => { clearTimeout(searchTimer); searchTimer = setTimeout(loadLogs, 300); };

  // How busy the relay server is: admins only (the API refuses everyone else).
  function renderRelay() {
    const s = S.system;
    const rows = [];
    const row = (k, v, tip) => rows.push(h('div', { class: 'row', tip }, h('span', { class: 'k', text: k }), h('span', { class: 'val num', text: v })));
    if (S.about) row('Version', S.about.version);
    if (s) {
      const p = S.prevSystem;
      if (p && s.cpuSeconds != null && p.cpuSeconds != null && s.uptimeSeconds > p.uptimeSeconds) {
        row('CPU', (((s.cpuSeconds - p.cpuSeconds) / (s.uptimeSeconds - p.uptimeSeconds)) * 100).toFixed(1) + '% of one core', 'Busy time of the relay process');
      }
      row('Memory', LSR.fmtBytes(s.heapAllocBytes), 'Live Go heap of the relay process');
      row('Uptime', LSR.fmtDuration(s.uptimeSeconds * 1000));
    }
    $('sysRows').replaceChildren(...rows);
  }

  function refreshAll() { loadAccess(); loadChannels(); loadUsers(); loadMetrics(); loadSessions(); loadLogs(); }
  function onTimer() {
    if (S.tab !== 'admin') { clearInterval(timer); return; }
    if (document.hidden) return;
    tick++;
    loadChannels();                   // every 3 s: who is live
    loadAccess();                     // and who is waiting to be let in
    if (tick % 2 === 0) loadLogs();   // every 6 s
    if (tick % 4 === 0) { loadMetrics(); loadSessions(); } // every 12 s
  }
  A.tab('admin', {
    render: renderRelay,
    show: () => { refreshAll(); clearInterval(timer); tick = 0; timer = setInterval(onTimer, 3000); },
  });
})();
