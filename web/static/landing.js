(function () {
  'use strict';

  // Print the example session line by line. Each output line waits as long as the real
  // operation took in the benchmark (create 0.31 s, exec 36 ms, fork 1.27 s, stop 0.67 s).
  var tty = document.getElementById('tty');
  var reduce = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  if (tty && !reduce) {
    var lines = tty.innerHTML.split('\n');
    tty.innerHTML = lines.map(function (l) { return '<span class="line">' + l + '</span>'; }).join('\n');
    var spans = tty.querySelectorAll('.line');
    var waits = [500, 310, 700, 36, 700, 1270, 700, 670, 500]; // before each line
    var t = 0;
    for (var i = 0; i < spans.length; i++) {
      t += waits[i] || 400;
      (function (el, at) { setTimeout(function () { el.classList.add('on'); }, at); })(spans[i], t);
    }
  }

  // Sign-in: who may join, and a dashboard link when already signed in.
  function getJSON(path) {
    return fetch(path, { credentials: 'same-origin', headers: { Accept: 'application/json' } }).then(function (r) {
      if (!r.ok) throw new Error(String(r.status));
      return r.json();
    });
  }
  var access = document.querySelector('.js-access');
  var signin = document.querySelector('.js-signin');
  var account = document.querySelector('.js-account');

  getJSON('/api/v1/me').then(function (me) {
    var who = me && me.user && (me.user.email || me.user.login);
    if (access) access.textContent = 'You are signed in' + (who ? ' as ' + who : '') + '.';
    if (signin) { signin.textContent = '[ Open the dashboard ]'; signin.href = '/sandboxes'; }
    if (account) { account.textContent = 'dashboard'; account.href = '/sandboxes'; }
  }).catch(function () {
    getJSON('/api/v1/auth/methods').then(function (m) {
      var doms = (m && m.allowedEmailDomains) || [];
      if (m && m.google && signin) signin.href = '/api/v1/auth/google?next=%2Fsandboxes';
      if (!m || !m.google) { if (signin) signin.textContent = '[ Sign in ]'; }
      if (access && doms.length) {
        access.textContent = 'Ship is in private beta, open to @' + doms.join(', @') +
          ' accounts for now. Sign in with your Google account on that domain.';
      } else if (access && m && m.openSignup) {
        access.textContent = 'Sign in with your Google account to create sandboxes.';
      }
    }).catch(function () { /* keep the static text */ });
  });
})();
