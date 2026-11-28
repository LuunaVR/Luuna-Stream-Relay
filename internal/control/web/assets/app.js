'use strict';
// Dashboard core: sign-in, header, tabs, polling. Each tab registers itself
// with LSR.app.tab(name, { render, show }) in its own file.
(function () {
  const { $, h, api, icon, setText } = LSR;

  const MODES = {
    public: { label: 'Live', cls: 'bad', dest: 'Twitch', tip: 'Live: Viewers see this stream and followers may be notified' },
    'private-test': { label: 'Test Broadcast', cls: 'warn', dest: 'Twitch (Test)', tip: 'A private Twitch test that nobody can watch, followers are not notified' },
    local: { label: 'Local Test', cls: '', dest: 'Test Receiver', tip: 'Local test, nothing is sent to Twitch' },
  };

  const A = (LSR.app = {
    S: {
      userView: sessionStorage.getItem('lsr-user-view') === '1', channels: [], channel: '', status: null, system: null, prevSystem: null, me: null, about: null,
      busy: false, unreachable: false, tick: 0, tab: 'dashboard',
    },
    tabs: {},
  });
  const S = A.S;

  A.chan = () => S.channels.find((c) => c.id === S.channel) || {};
  A.mode = () => {
    const st = S.status;
    return (st && st.output !== 'idle' && st.mode) || A.chan().mode || 'local';
  };
  A.modeInfo = () => MODES[A.mode()] || MODES.local;
  A.chPath = (suffix) => '/api/v1/channels/' + encodeURIComponent(S.channel) + suffix;
  // The operator is an admin; they can look at the page as a streamer sees it.
  A.isOperator = () => !!(S.me && (S.me.scopes || []).includes('admin'));
  A.isAdmin = () => A.isOperator() && !S.userView;
  A.isTwitch = () => !!(S.me && S.me.kind === 'twitch');

  A.tab = (name, impl) => { A.tabs[name] = impl; };

  // Settings belong to the channel and are shared by the tabs. A save sends all of
  // them, because the API replaces everything at once.
  let settingsLoading = false;
  A.loadSettings = async function loadSettings() {
    if (settingsLoading) return false;
    settingsLoading = true;
    const channel = S.channel;
    const r = await api('GET', A.chPath('/settings'));
    settingsLoading = false;
    if (r.ok && channel === S.channel) { S.settings = r.data; S.settingsFor = channel; }
    return r.ok;
  };
  // Returns the saved settings, or null (after telling the person why).
  A.saveSettings = async function saveSettings(patch) {
    const r = await api('PUT', A.chPath('/settings'), { ...S.settings, ...patch });
    if (!r.ok) { LSR.toast(LSR.errorText(r), true); S.settingsFor = ''; return null; }
    S.settings = r.data;
    S.settingsFor = S.channel;
    return r.data;
  };

  // Runs an action with the busy flag set, then refreshes.
  A.act = async function act(fn) {
    if (S.busy) return;
    S.busy = true;
    A.render();
    try { await fn(); } finally { S.busy = false; await A.poll(); }
  };

  // ------------------------------------------------------------------ tabs --
  const TAB_NAMES = ['dashboard', 'fallback', 'connections', 'advanced', 'admin'];
  A.showTab = function showTab(name) {
    if (!TAB_NAMES.includes(name) || (name === 'admin' && !A.isAdmin())) name = 'dashboard';
    S.tab = name;
    for (const t of TAB_NAMES) {
      $('tab-' + t).setAttribute('aria-selected', String(t === name));
      $('panel-' + t).hidden = t !== name;
    }
    history.replaceState(null, '', name === 'dashboard' ? location.pathname : '#' + name);
    const impl = A.tabs[name];
    if (impl && impl.show) impl.show();
    A.render();
  };
  for (const t of TAB_NAMES) $('tab-' + t).onclick = () => A.showTab(t);
  $('app').addEventListener('keydown', (e) => {
    if (!e.target.classList || !e.target.classList.contains('tab') || (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft')) return;
    const visible = TAB_NAMES.filter((t) => !$('tab-' + t).hidden);
    const i = visible.indexOf(e.target.dataset.tab);
    const next = visible[(i + (e.key === 'ArrowRight' ? 1 : visible.length - 1)) % visible.length];
    $('tab-' + next).focus();
    A.showTab(next);
  });

  // ---------------------------------------------------------------- header --
  for (const [id, name] of [['iconOut', 'out'], ['iconView', 'user'], ['iconObs', 'camera'], ['iconRelay', 'server'], ['iconOut2', 'signal']]) {
    $(id).replaceWith(icon(name));
  }

  function renderHeader() {
    const mi = A.modeInfo();
    const chip = $('modeChip');
    chip.className = 'chip' + (mi.cls ? ' ' + mi.cls : '');
    chip.textContent = mi.label;
    chip.setAttribute('data-tip', mi.tip);
    // Only the exceptions are named: a Test Broadcast or a local test. A normal broadcast says nothing.
    chip.hidden = A.mode() === 'public';
    // Shown only when there is a problem: no news is good news.
    $('relayChip').hidden = !S.unreachable;
    if (S.unreachable) { $('relayDot').className = 'dot bad'; setText('relayText', 'Offline'); }
  }

  function renderAccount() {
    const me = S.me || {};
    const twitch = me.kind === 'twitch';
    const name = twitch ? (me.displayName || me.login) : 'Operator';
    setText('userName', name);
    LSR.setAvatar($('userAvatar'), twitch ? me.avatarUrl : '', name);
    setText('menuWho', twitch ? 'Signed in with Twitch' : 'Signed in with the operator token');
    $('tab-admin').hidden = !A.isAdmin();
    // The number of people waiting to be let in shows on the tab.
    $('tab-admin').textContent = 'Admin' + (me.pendingAccess ? ' (' + me.pendingAccess + ')' : '');
    $('menuView').hidden = !A.isOperator();
    setText('menuViewText', S.userView ? 'Admin View' : 'User View');
    $('viewChip').hidden = !(A.isOperator() && S.userView);
    $('channelSelect').hidden = S.channels.length < 2 || (A.isOperator() && S.userView);
  }
  A.renderAccount = renderAccount;
  function toggleMenu(open) {
    $('userMenu').hidden = !open;
    $('userBtn').setAttribute('aria-expanded', String(open));
  }
  $('userBtn').onclick = (e) => { e.stopPropagation(); toggleMenu($('userMenu').hidden); };
  document.addEventListener('click', (e) => { if (!$('userMenu').hidden && !e.target.closest('.menu-wrap')) toggleMenu(false); });
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape') toggleMenu(false); });
  $('menuView').onclick = () => {
    toggleMenu(false);
    S.userView = !S.userView;
    sessionStorage.setItem('lsr-user-view', S.userView ? '1' : '0');
    renderAccount();
    A.showTab(S.tab === 'admin' && S.userView ? 'dashboard' : S.tab);
    LSR.toast(S.userView ? 'User View: This is what a streamer sees' : 'Admin View');
  };
  $('menuOut').onclick = async () => {
    toggleMenu(false);
    if (A.isTwitch()) await api('DELETE', '/api/v1/sessions/current');
    A.showLogin('');
  };

  // ---------------------------------------------------------------- footer --
  function renderFooter() {
    const ab = S.about;
    if (!ab) return;
    setText('footVersion', 'Version ' + ab.version);
    if (ab.repositoryUrl) $('footRepo').setAttribute('href', ab.repositoryUrl);
  }
  $('footCredits').onclick = () => $('creditsDialog').showModal();
  $('creditsClose').onclick = () => $('creditsDialog').close();
  $('creditsDialog').addEventListener('click', (e) => {
    const r = $('creditsDialog').getBoundingClientRect();
    if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) $('creditsDialog').close();
  });

  // ----------------------------------------------------------------- login --
  const LOGIN_ERRORS = {
    denied: 'Twitch sign-in was cancelled',
    not_allowed: 'This Twitch account is not allowed here',
    expired: 'The sign-in expired, try again',
    scope: 'Twitch did not confirm who you are, try again',
    failed: 'Sign-in failed, try again',
  };
  // Connecting Twitch (from the Connections tab) has its own reasons.
  const CONNECT_ERRORS = {
    denied: 'Connecting Twitch was cancelled',
    wrong_account: 'That is a different Twitch account than the one you are signed in with',
    not_allowed: 'This Twitch account is not allowed here',
    expired: 'That took too long, try again',
    scope: 'Twitch did not grant the stream key permission, try again',
    failed: 'Connecting Twitch failed, try again',
  };

  A.showLogin = function showLogin(message) {
    if (A.leaveAccess) A.leaveAccess();
    $('app').hidden = true;
    $('login').hidden = false;
    const err = $('loginError');
    err.hidden = !message;
    err.textContent = message || '';
    LSR.current = '';
    S.me = null;
    LSR.token.clear();
    LSR.clearAvatars();
    api('GET', '/api/v1/auth/providers').then((r) => {
      $('twitchSignIn').hidden = !(r.ok && r.data.twitch);
      $('tokenBlock').hidden = !(r.ok && r.data.tokenLogin);
    });
  };

  // The Twitch round trip ends with #login=<one-time code> (or #login_error=...).
  // An operator can also open /#token=<operator token> when Twitch is unavailable.
  A.handleRedirect = async function handleRedirect() {
    const frag = new URLSearchParams(location.hash.slice(1));
    const code = frag.get('login'), error = frag.get('login_error'), operator = frag.get('token');
    const connected = frag.get('connected'), connectError = frag.get('connect_error');
    if (connected || connectError) {
      // Back from "connect Twitch": the person is already signed in, so carry on
      // with the saved sign-in and tell them how it went on the Connections tab.
      history.replaceState(null, '', location.pathname);
      A.pending = { tab: 'connections', notice: connected ? 'Twitch connected' : CONNECT_ERRORS[connectError] || CONNECT_ERRORS.failed, bad: !connected };
      return {};
    }
    if (!code && !error && !operator) return {};
    history.replaceState(null, '', location.pathname);
    if (operator) return { token: operator, remember: false };
    if (error) return { error: LOGIN_ERRORS[error] || LOGIN_ERRORS.failed };
    const r = await api('POST', '/api/v1/sessions', { code });
    return r.ok ? { token: r.data.token, remember: true } : { error: LOGIN_ERRORS.expired };
  };

  A.start = async function start(token, remember) {
    const wanted = location.hash.slice(1);
    LSR.current = token;
    const me = await api('GET', '/api/v1/me');
    if (!me.ok) { A.showLogin(me.code === 'unauthorized' ? 'Sign-in not accepted' : LSR.errorText(me)); return false; }
    S.me = me.data;
    if (remember !== undefined) LSR.token.set(token, remember);
    // Signed in, but not allowed to use the relay (yet): ask for access, or wait for it.
    const acc = S.me.access;
    if (acc && !(acc.status === 'approved' && !acc.needsTerms)) {
      S.lastAccessStatus = acc.status;
      A.showAccess(acc);
      return true;
    }
    const list = await api('GET', '/api/v1/channels');
    if (!list.ok) { A.showLogin(LSR.errorText(list)); return false; }
    S.channels = list.data.items;
    if (!S.channels.length) { A.showLogin('No channels for this sign-in'); return false; }
    if (!S.channels.some((c) => c.id === S.channel)) S.channel = S.channels[0].id;
    if (remember !== undefined) LSR.token.set(token, remember);
    api('GET', '/api/v1/about').then((r) => { if (r.ok) { S.about = r.data; renderFooter(); } });
    const sel = $('channelSelect');
    sel.replaceChildren(...S.channels.map((c) => h('option', { value: c.id, text: c.id })));
    sel.value = S.channel;
    sel.hidden = S.channels.length < 2;
    $('login').hidden = true;
    $('app').hidden = false;
    renderAccount();
    const pending = A.pending;
    A.pending = null;
    A.showTab(pending ? pending.tab : TAB_NAMES.includes(wanted) ? wanted : 'dashboard');
    if (pending) LSR.toast(pending.notice, pending.bad);
    await A.poll();
    return true;
  };

  $('twitchSignIn').onclick = () => location.assign('/auth/twitch/login');
  $('signIn').onclick = async () => {
    const token = $('tokenInput').value.trim();
    if (!token) return;
    if (await A.start(token, false)) $('tokenInput').value = '';
  };
  $('tokenInput').onkeydown = (e) => { if (e.key === 'Enter') $('signIn').click(); };
  $('channelSelect').onchange = (e) => {
    S.channel = e.target.value; S.status = null; if (A.onChannelChange) A.onChannelChange(); A.poll();
  };

  // ----------------------------------------------------------------- render --
  A.render = function render() {
    renderHeader();
    const impl = A.tabs[S.tab];
    if (impl && impl.render) impl.render(S.status);
  };

  // ------------------------------------------------------------------ poll --
  A.refreshInfo = async function refreshInfo() {
    const info = await api('GET', A.chPath(''));
    if (info.ok) S.channels = S.channels.map((c) => (c.id === info.data.id ? info.data : c));
    const me = await api('GET', '/api/v1/me');
    if (me.ok) { S.me = me.data; renderAccount(); }
  };

  A.poll = async function poll() {
    S.tick++;
    const r = await api('GET', A.chPath('/status'));
    if (r.code === 'unauthorized') { A.showLogin('Signed out'); return; }
    if (r.ok) {
      S.unreachable = false;
      S.status = r.data;
      if (A.onStatus) A.onStatus(r.data);
      if (S.tick % 5 === 1) {
        if (A.isAdmin()) {
          const sys = await api('GET', '/api/v1/system');
          if (sys.ok) { S.prevSystem = S.system; S.system = sys.data; }
        }
        const info = await api('GET', A.chPath(''));
        if (info.ok) S.channels = S.channels.map((c) => (c.id === info.data.id ? info.data : c));
        if (A.isOperator()) { // who is waiting for access
          const me = await api('GET', '/api/v1/me');
          if (me.ok) { S.me = me.data; renderAccount(); }
        }
      }
    } else {
      S.unreachable = true;
    }
    A.render();
  };

  window.addEventListener('resize', () => { const t = A.tabs[S.tab]; if (t && t.resize) t.resize(); });
})();
