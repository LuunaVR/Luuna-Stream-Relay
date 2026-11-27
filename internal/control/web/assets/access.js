'use strict';
// The page for someone who is signed in but not (yet) allowed to use the relay: they
// read the terms and ask for access, then wait to be approved. The page checks by itself
// and carries on as soon as they are.
(function () {
  const { $, api, setText } = LSR;
  const A = LSR.app;
  const S = A.S;
  let timer = 0;

  const when = (iso) => new Date(iso).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });

  function leave() { clearInterval(timer); timer = 0; $('accessView').hidden = true; }
  A.leaveAccess = leave;

  // What to say for each way of standing.
  function describe(a) {
    if (a.status === 'approved') return { title: 'The Terms Changed', sub: 'Please read and accept them to carry on', terms: true, button: 'Accept And Continue', terms_post: true };
    if (a.status === 'pending') return { title: 'Request Sent', sub: 'You can carry on as soon as you are approved', note: 'Waiting for approval. This page checks by itself', who: true, poll: true };
    if (a.status === 'denied' || a.status === 'revoked') {
      const wait = a.canAskAt ? 'You can ask again after ' + when(a.canAskAt) : '';
      return {
        title: a.status === 'denied' ? 'Request Declined' : 'Access Removed',
        sub: a.status === 'denied' ? 'Your request was not approved' : 'Your access to this relay was removed',
        note: wait, who: true, terms: !a.canAskAt, button: 'Request Access Again',
      };
    }
    return { title: 'Access Needed', sub: 'This relay is private. Read the terms, then ask for access', terms: true, button: 'Request Access', who: true };
  }

  A.showAccess = function showAccess(a) {
    clearInterval(timer);
    $('login').hidden = true;
    $('app').hidden = true;
    $('accessView').hidden = false;
    const d = describe(a);
    setText('acTitle', d.title);
    setText('acSub', d.sub);
    const name = (S.me && (S.me.displayName || S.me.login)) || '';
    $('acWho').hidden = !d.who || !name;
    setText('acName', name);
    if (S.me) LSR.setAvatar($('acAvatar'), S.me.avatarUrl, name);
    $('acTerms').hidden = !d.terms;
    $('acAgreeRow').hidden = !d.terms;
    $('acAsk').hidden = !d.terms || !d.button;
    if (d.terms) LSR.renderTerms($('acTerms'));
    if (d.button) setText('acAsk', d.button);
    $('acAgree').checked = false;
    $('acAsk').disabled = true;
    const stale = a.termsVersion && a.termsVersion !== LSR.TOS.version;
    const note = $('acNote');
    note.className = 'note' + (stale ? ' bad' : '');
    note.textContent = stale ? 'The terms were updated, reload this page' : d.note || '';
    if (stale) $('acAsk').hidden = true;
    S.accessPost = d.terms_post ? 'terms' : 'request';
    if (d.poll) timer = setInterval(check, 8000);
  };

  // Is the person allowed in yet? If so, carry on as normal.
  async function check() {
    const r = await api('GET', '/api/v1/me');
    if (r.code === 'unauthorized') { A.showLogin('Signed out'); return; }
    if (!r.ok) return;
    S.me = r.data;
    const a = r.data.access;
    if (!a || (a.status === 'approved' && !a.needsTerms)) { leave(); A.start(LSR.current); return; }
    if (a.status !== (S.lastAccessStatus || '')) { S.lastAccessStatus = a.status; A.showAccess(a); }
  }
  A.checkAccess = check;

  $('acAgree').onchange = () => { $('acAsk').disabled = !$('acAgree').checked; };
  $('acAsk').onclick = async () => {
    $('acAsk').disabled = true;
    const path = S.accessPost === 'terms' ? '/api/v1/access/terms' : '/api/v1/access/request';
    const r = await api('POST', path, { accept: true, termsVersion: LSR.TOS.version });
    if (!r.ok) {
      $('acNote').className = 'note bad';
      $('acNote').textContent = LSR.errorText(r);
      $('acAsk').disabled = !$('acAgree').checked;
      return;
    }
    S.lastAccessStatus = r.data.status;
    if (S.accessPost === 'terms') { leave(); A.start(LSR.current); return; }
    S.me.access = r.data;
    A.showAccess(r.data);
  };
  $('acOut').onclick = async () => {
    await api('DELETE', '/api/v1/sessions/current');
    A.showLogin('');
  };

  // The terms can be read from the sign-in page and from the footer. The Privacy Policy
  // link opens the same page at the part about what is collected.
  function showTerms(section) {
    const body = $('termsBody');
    LSR.renderTerms(body);
    $('termsDialog').showModal();
    body.scrollTop = 0;
    const h = section && body.find && body.find((e) => e.tag === 'h4' && e.textContent === section)[0];
    if (h && h.scrollIntoView) h.scrollIntoView({ block: 'start' });
  }
  $('loginTerms').onclick = () => showTerms();
  $('footTerms').onclick = () => showTerms();
  $('footPrivacy').onclick = () => showTerms('What We Collect And Why');
  $('termsClose').onclick = () => $('termsDialog').close();
})();
