'use strict';
// Connections tab: the Twitch account, and Getting Started: the steps to set up OBS, with the
// things each step needs (the address or server and key, the connection requests, the dock link)
// right inside the step.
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
    $('twConnect').hidden = !(twitch && !connected);
    $('twDisc').hidden = !(twitch && connected);
  }

  // A copyable field that stays blurred until it is clicked, with an optional Reset beside it.
  function copyField(value, label, onReset) {
    const input = h('input', { class: 'field', type: 'text', readonly: true, value, 'aria-label': label });
    LSR.secret(input);
    const kids = [input, h('button', { class: 'btn small', type: 'button', text: 'Copy', onclick: () => LSR.copyText(input, label) })];
    if (onReset) kids.push(h('button', { class: 'btn small ghost', type: 'button', text: 'Reset', onclick: onReset, tip: 'Makes a new one. The old one stops working' }));
    return h('div', { class: 'copyrow' + (onReset ? ' three' : '') }, ...kids);
  }

  const missing = (what) => h('p', { class: 'note muted', text: 'Click Reset to see your ' + what });

  // What each step shows. They are filled in as the data arrives and are not rebuilt when
  // nothing changed, so a field the streamer just revealed stays revealed.
  const addrBox = h('div', {});   // the address OBS is given (Enhanced Broadcasting)
  const serverBox = h('div', {}); // the server (plain RTMP)
  const keyBox = h('div', {});    // the stream key (plain RTMP)
  const dockBox = h('div', {});   // the dock link
  const reqBox = h('div', { class: 'rows' }); // connection requests and approved addresses

  // ------------------------------------------------------------ relay key --
  const keyPath = () => A.chPath('/relay-key');
  let relayKey = null;
  let keyFor = '';
  let keyError = '';

  async function loadKey() {
    const channel = S.channel;
    keyFor = channel;
    const r = await api('GET', keyPath());
    if (channel !== S.channel) return;
    relayKey = r.ok ? r.data : null;
    keyError = r.ok ? '' : LSR.errorText(r);
    renderBoxes();
  }

  async function resetKey() {
    const ok = await LSR.confirm({ title: 'Reset the key?', body: 'The old one stops working. OBS needs the new one', yes: 'Reset', tone: 'danger' });
    if (!ok) return;
    const r = await api('POST', keyPath(), {});
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    relayKey = r.data;
    renderBoxes();
  }

  // ------------------------------------------------------------ dock link --
  const dockPath = () => A.chPath('/dock');
  let dock = null;
  let dockFor = '';
  let dockError = '';

  async function loadDock() {
    const channel = S.channel;
    dockFor = channel;
    const r = await api('GET', dockPath());
    if (channel !== S.channel) return;
    dock = r.ok ? r.data : null;
    dockError = r.ok ? '' : LSR.errorText(r);
    renderBoxes();
  }

  async function resetDock() {
    const ok = await LSR.confirm({ title: 'Reset the dock link?', body: 'The old one stops working. Paste the new one into OBS', yes: 'Reset', tone: 'danger' });
    if (!ok) return;
    const r = await api('POST', dockPath(), {});
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    dock = r.data;
    renderBoxes();
  }

  let boxSig = '';
  function renderBoxes() {
    const ch = A.chan();
    const sig = JSON.stringify([ch.id, ch.enhancedBroadcasting, ch.ingestUrl, relayKey && relayKey.key, !!relayKey, keyError, dock && dock.token, !!dock, dockError]);
    if (sig === boxSig) return;
    boxSig = sig;
    const err = (text) => h('p', { class: 'note bad', text });
    const withKey = (build) => (keyError ? err(keyError) : relayKey && relayKey.key ? build(relayKey.key) : relayKey ? missing('key') : h('span', {}));
    addrBox.replaceChildren(withKey((k) => copyField((ch.ingestUrl || '').replace(/\/+$/, '') + '/' + k, 'Address for OBS', resetKey)));
    serverBox.replaceChildren(copyField(ch.ingestUrl || '', 'Server'));
    keyBox.replaceChildren(withKey((k) => copyField(k, 'Relay key', resetKey)));
    dockBox.replaceChildren(dockError ? err(dockError) : dock && dock.token ? copyField(location.href.replace(/[^/#?]*$/, '') + 'dock.html#t=' + dock.token, 'Dock link', resetDock) : dock ? missing('link') : h('span', {}));
  }

  // ------------------------------------------------------------ addresses --
  // A connection with the key from an address nobody approved is refused and shows up here as a
  // request. One list: requests first, then the approved ones. Addresses stay blurred until clicked.
  let addrs = null;
  let addrsFor = '';
  let addrsAt = 0;
  let addrsSig = '';
  const addrPath = () => A.chPath('/addresses');

  function addrRow(a, pending) {
    const input = LSR.secret(h('input', { class: 'field ipfield', type: 'text', readonly: true, value: a.address, 'aria-label': 'Address' }));
    const info = h('div', { class: 'addrinfo', text: pending ? 'Asked ' + LSR.fmtAgo(a.lastSeen) : 'Approved, used ' + LSR.fmtAgo(a.lastSeen) });
    if (a.you) info.append(' ', h('i', { class: 'soon', text: 'You', tip: 'The address this page is using' }));
    const buttons = pending
      ? [h('button', { class: 'btn small primary', type: 'button', text: 'Approve', onclick: () => approveAddress(a) }),
        h('button', { class: 'btn small ghost', type: 'button', text: 'Deny', onclick: () => removeAddress(a) })]
      : [h('button', { class: 'btn small ghost', type: 'button', text: 'Remove', onclick: () => removeAddress(a) })];
    return h('div', { class: 'addrrow' }, input, info, h('div', { class: 'btnrow' }, ...buttons));
  }

  function renderAddresses() {
    const list = addrs && addrs.required ? [...addrs.pending.map((a) => [a, true]), ...addrs.approved.map((a) => [a, false])] : [];
    reqBox.hidden = !list.length;
    const sig = JSON.stringify(list.map(([a, p]) => [a.id, a.address, a.you, p, LSR.fmtAgo(a.lastSeen)]));
    if (sig === addrsSig) return;
    addrsSig = sig;
    reqBox.replaceChildren(...list.map(([a, p]) => addrRow(a, p)));
  }

  async function loadAddresses() {
    const channel = S.channel;
    addrsFor = channel;
    addrsAt = Date.now();
    const r = await api('GET', addrPath());
    if (channel !== S.channel) return;
    addrs = r.ok ? r.data : null;
    renderAddresses();
  }

  async function approveAddress(a) {
    const r = await api('POST', addrPath() + '/' + a.id + '/approve', {});
    if (!r.ok) LSR.toast(LSR.errorText(r), true);
    loadAddresses();
  }

  async function removeAddress(a) {
    const r = await api('DELETE', addrPath() + '/' + a.id);
    if (!r.ok) LSR.toast(LSR.errorText(r), true);
    loadAddresses();
  }

  // ------------------------------------------------------- getting started --
  // The steps depend on how this relay talks to OBS, so they are built again only when that changes.
  let stepsKey = '';
  function renderSteps() {
    const ch = A.chan();
    const key = [ch.id, ch.enhancedBroadcasting].join('|');
    if (key === stepsKey) return;
    stepsKey = key;
    const startStep = h('li', {}, 'Click Start Streaming in OBS. The first time, OBS says it failed to connect. Approve its address here, then click Start Streaming again.', reqBox);
    const dockStep = h('li', {},
      h('span', {}, 'Want the relay\'s controls inside OBS? In OBS go to Docks, then Custom Browser Docks. Add a dock with any name and paste this link as its URL. ', h('i', { class: 'soon', text: 'Optional' })),
      dockBox);
    const steps = ch.enhancedBroadcasting
      ? [
        h('li', {}, 'In OBS, go to Settings, then Stream. Set Service to Twitch and click Connect Account.'),
        h('li', {}, 'Set Server to "Specify Custom Server..." and paste this address into the box that appears.', addrBox),
        h('li', {}, 'In the same window, enable Enhanced Broadcasting.'),
        h('li', {}, 'Go to Settings, then Output. Set Output Mode to Advanced, open the Streaming tab and enable Twitch VOD Track.'),
        startStep,
        dockStep,
      ]
      : [
        h('li', {}, 'In OBS, go to Settings, then Stream. Set Service to Custom.'),
        h('li', {}, 'Paste this Server.', serverBox),
        h('li', {}, 'Paste this Stream Key.', keyBox),
        startStep,
        dockStep,
      ];
    $('obsSteps').replaceChildren(...steps);
    boxSig = '';
    renderBoxes();
  }

  function render() {
    renderTwitch();
    renderSteps();
    if (dockFor !== S.channel) loadDock();
    if (keyFor !== S.channel) loadKey();
    // A request shows up while OBS is being tried, so the list is read again every few seconds.
    if (addrsFor !== S.channel || Date.now() - addrsAt > 5000) loadAddresses();
    renderBoxes();
  }

  A.tab('connections', { render, show: () => { A.refreshInfo().then(render); loadDock(); loadKey(); loadAddresses(); } });

  // --------------------------------------------------------------- twitch --
  $('twConnect').onclick = async () => {
    const r = await api('POST', '/api/v1/me/twitch/connect');
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    location.assign(r.data.url); // Twitch asks, then sends you back here
  };
  $('twDisc').onclick = async () => {
    const ok = await LSR.confirm({ title: 'Disconnect Twitch?', body: 'The relay can\'t start your stream until you reconnect', yes: 'Disconnect', tone: 'danger' });
    if (!ok) return;
    const r = await api('DELETE', '/api/v1/me/twitch');
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); return; }
    LSR.toast('Twitch disconnected');
    await A.refreshInfo();
    render();
  };
})();
