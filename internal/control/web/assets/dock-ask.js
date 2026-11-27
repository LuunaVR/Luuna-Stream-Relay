'use strict';
// OBS dock: a big prompt while a connection from a new address is waiting, answered right here
// (Approve or Deny) so nobody has to open the dashboard. dock.js hands it every status.
(function () {
  const { $, api } = LSR;
  let asked = '';   // the request on show
  let busy = false;
  let channelPath = () => '';

  function hide() {
    asked = '';
    $('dAsk').hidden = true;
  }

  function show(entry) {
    if (asked !== entry.id) {
      asked = entry.id;
      const addr = $('dAskAddr');
      addr.value = entry.address;
      LSR.secret(addr); // blurred until clicked
      addr.classList.remove('reveal');
    }
    $('dAskWhen').textContent = 'Asked ' + LSR.fmtAgo(entry.lastSeen);
    $('dAsk').hidden = false;
  }

  async function answer(approve) {
    if (busy || !asked) return;
    busy = true;
    const id = asked;
    const r = approve ? await api('POST', channelPath() + '/addresses/' + id + '/approve', {}) : await api('DELETE', channelPath() + '/addresses/' + id);
    busy = false;
    if (!r.ok && r.status !== 404) LSR.toast(LSR.errorText(r), true);
    hide();
  }

  // Called with each status. Reads the requests only while one is waiting.
  async function update(status, path) {
    channelPath = () => path;
    if (!status || !status.pendingAddresses) { hide(); return; }
    const r = await api('GET', path + '/addresses');
    if (!r.ok || !r.data.pending.length) { hide(); return; }
    show(r.data.pending[0]);
  }

  $('dAskYes').onclick = () => answer(true);
  $('dAskNo').onclick = () => answer(false);
  LSR.dockAsk = { update };
})();
