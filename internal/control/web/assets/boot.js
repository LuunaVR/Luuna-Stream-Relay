'use strict';
// Starts the dashboard.
(function () {
  const { $ } = LSR;
  const A = LSR.app;
  (async () => {
    // Polling only does something while signed in.
    LSR.every(() => (LSR.current && !$('app').hidden ? A.poll() : null), 1000);
    const back = await A.handleRedirect();
    if (back.token) await A.start(back.token, back.remember);
    else if (back.error) A.showLogin(back.error);
    else {
      const saved = LSR.token.get();
      if (saved) await A.start(saved); else A.showLogin('');
    }
  })();
})();
