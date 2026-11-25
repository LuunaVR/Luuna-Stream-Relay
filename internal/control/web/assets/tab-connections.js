'use strict';
// Connections tab: the Twitch account and Getting Started: the steps to set up
// OBS, and an optional step that adds the OBS Dock.
(function () {
  const { $, h, api, setText } = LSR;
  const A = LSR.app;
  const S = A.S;

  function renderTwitch() {
    const me = S.me || {};
    const twitch = A.isTwitch();
    const connected = twitch && me.twitchConnected !== false;
    const badge = $('twBadge');
    if (twitch) { badge.textContent = connected ? 'Connected' : 'Not Connected'; badge.className = 'badge ' + (connected ? 'ok' : 'bad'); }
    else { badge.textContent = 'Operator'; badge.className = 'badge'; }
    const name = twitch ? (me.displayName || me.login) : 'Operator';
    setText('twName', name);
    setText('twLogin', twitch ? '' : 'Signed in with the operator token');
    LSR.setAvatar($('twAvatar'), twitch ? me.avatarUrl : '', name);
    // Signing in only says who you are; connecting is the separate step that lets
    // the relay read your stream key.
    $('twConnect').hidden = !(twitch && !connected);
    $('twDisc').hidden = !(twitch && connected);
  }

  // A copyable field that stays blurred until it is clicked.
  function copyField(value, label) {
    const input = h('input', { class: 'field', type: 'text', readonly: true, value, 'aria-label': label });
    LSR.secret(input);
    return h('div', { class: 'copyrow' }, input,
      h('button', { class: 'btn small', type: 'button', text: 'Copy', onclick: () => LSR.copyText(input, label) }));
  }

  // -------------------------------------------------------------- relay key --
  // The key OBS connects with (typed where OBS asks for the stream key). It is
  // made by default and shown again whenever asked; resetting makes a new one.
  const keyPath = () => A.chPath('/relay-key');
  let relayKey = null;
  let keyFor = '';

  const keyBox = h('div', {});
  const keyReset = h('button', { class: 'btn small ghost', type: 'button', hidden: true, text: 'Reset Key', onclick: resetKey, tip: 'Makes a new key, the old one stops working. OBS needs the new key the next time it connects' });

  function renderKey() {
    if (!relayKey) { keyBox.replaceChildren(); keyReset.hidden = true; return; }
    keyReset.hidden = false;
    if (relayKey.key) keyBox.replaceChildren(copyField(relayKey.key, 'Relay key'));
    else keyBox.replaceChildren(h('p', { class: 'note muted', text: 'This key cannot be shown any more, reset it to make a new one' }));
  }

  async function loadKey() {
    const channel = S.channel;
    keyFor = channel;
    const r = await api('GET', keyPath());
    if (channel !== S.channel) return;
    if (!r.ok) { relayKey = null; keyBox.replaceChildren(h('p', { class: 'note bad', text: LSR.errorText(r) })); keyReset.hidden = true; return; }
    relayKey = r.data;
    renderKey();
  }

  async function resetKey() {
    const ok = await LSR.confirm({ title: 'Reset the key?', body: 'The old key stops working, OBS needs the new one the next time it connects', yes: 'Reset', tone: 'danger' });
    if (!ok) return;
    const r = await api('POST', keyPath(), {});
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    relayKey = r.data;
    renderKey();
    LSR.toast('New key ready');
  }

  // -------------------------------------------------------------- dock link --
  // The optional last step. One link per streamer; it is shown again whenever
  // asked, and resetting makes a new one (the old one stops working).
  const dockPath = () => A.chPath('/dock');
  let dock = null;
  let dockFor = '';

  const dockBox = h('div', {});
  const dockReset = h('button', { class: 'btn small ghost', type: 'button', hidden: true, text: 'Reset Link', onclick: resetDock, tip: 'Makes a new link, the old one stops working. Use it if the link was ever shown by accident' });
  const dockStep = h('li', {},
    h('span', {}, 'Add the OBS Dock to control your stream from inside OBS ', h('i', { class: 'soon', text: 'Optional' })),
    dockBox,
    h('p', { class: 'note muted', text: 'In OBS, choose Docks, then Custom Browser Docks, give it any name and paste the link as the URL' }),
    h('div', { class: 'btnrow' }, dockReset));

  function renderDock() {
    if (!dock) { dockBox.replaceChildren(); dockReset.hidden = true; return; }
    dockReset.hidden = false;
    if (dock.token) dockBox.replaceChildren(copyField(location.origin + '/dock#t=' + dock.token, 'Dock link'));
    else dockBox.replaceChildren(h('p', { class: 'note muted', text: 'This link cannot be shown any more, reset it to make a new one' }));
  }

  async function loadDock() {
    const channel = S.channel;
    dockFor = channel;
    const r = await api('GET', dockPath());
    if (channel !== S.channel) return;
    if (!r.ok) { dock = null; dockBox.replaceChildren(h('p', { class: 'note bad', text: LSR.errorText(r) })); dockReset.hidden = true; return; }
    dock = r.data;
    renderDock();
  }

  async function resetDock() {
    const ok = await LSR.confirm({ title: 'Reset the link?', body: 'The old link stops working, paste the new one into OBS', yes: 'Reset', tone: 'danger' });
    if (!ok) return;
    const r = await api('POST', dockPath(), {});
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    dock = r.data;
    renderDock();
    LSR.toast('New link ready');
  }

  // ------------------------------------------------------- getting started --
  // The steps depend on how this relay talks to OBS, so they are built again
  // only when that changes (not on every refresh, which would hide a field the
  // streamer just revealed).
  const relayKeyTip = 'This key is yours alone, made by this relay. Your Twitch stream key stays on the relay and is never shown';
  let stepsKey = '';
  function renderSteps() {
    const ch = A.chan();
    const key = [ch.id, ch.ingestUrl, ch.enhancedBroadcasting].join('|');
    if (key === stepsKey) return;
    stepsKey = key;
    const steps = ch.enhancedBroadcasting
      ? [
        h('li', {}, 'Close OBS and start it with this option', copyField('--config-url ' + location.origin + '/api/v3/GetClientConfiguration', 'Launch option')),
        h('li', { tip: relayKeyTip }, 'In Settings, Stream, choose Twitch and paste this key in the Stream Key box', keyBox, h('div', { class: 'btnrow' }, keyReset)),
        h('li', {}, 'Press Start Streaming in OBS, then Start Stream here'),
      ]
      : [
        h('li', {}, 'In Settings, Stream, choose Custom'),
        h('li', {}, 'Set the server to', copyField(ch.ingestUrl || '', 'Server')),
        h('li', { tip: relayKeyTip }, 'Paste this key in the Stream Key box', keyBox, h('div', { class: 'btnrow' }, keyReset)),
        h('li', {}, 'Press Start Streaming in OBS, then Start Stream here'),
      ];
    $('obsSteps').replaceChildren(...steps, dockStep);
  }

  function render() {
    renderTwitch();
    renderSteps();
    if (dockFor !== S.channel) loadDock();
    if (keyFor !== S.channel) loadKey();
  }

  A.tab('connections', { render, show: () => { A.refreshInfo().then(render); loadDock(); loadKey(); } });

  // --------------------------------------------------------------- twitch --
  $('twConnect').onclick = async () => {
    const r = await api('POST', '/api/v1/me/twitch/connect');
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    location.assign(r.data.url); // Twitch asks, then sends you back here
  };
  $('twDisc').onclick = async () => {
    const ok = await LSR.confirm({ title: 'Disconnect Twitch?', body: 'The relay cannot start your stream until you connect again, you stay signed in', yes: 'Disconnect', tone: 'danger' });
    if (!ok) return;
    const r = await api('DELETE', '/api/v1/me/twitch');
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    LSR.toast('Twitch disconnected');
    await A.refreshInfo();
    render();
  };
})();
