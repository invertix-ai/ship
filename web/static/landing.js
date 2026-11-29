(function () {
  'use strict';

  // The prompt points at this server.
  var pre = document.getElementById('prompt');
  pre.textContent = pre.textContent.split('SHIP_URL').join(location.origin);

  var copy = document.getElementById('copy');
  copy.addEventListener('click', function () {
    var done = function () { copy.textContent = 'Copied'; setTimeout(function () { copy.textContent = 'Copy prompt'; }, 1500); };
    if (navigator.clipboard) {
      navigator.clipboard.writeText(pre.textContent).then(done, function () { selectPrompt(); });
    } else {
      selectPrompt();
    }
  });
  function selectPrompt() {
    var r = document.createRange();
    r.selectNodeContents(pre);
    var s = window.getSelection();
    s.removeAllRanges();
    s.addRange(r);
    copy.textContent = 'Press Ctrl+C';
  }

  function getJSON(path) {
    return fetch(path, { credentials: 'same-origin', headers: { Accept: 'application/json' } }).then(function (r) {
      if (!r.ok) throw new Error(String(r.status));
      return r.json();
    });
  }
  var signup = document.querySelector('.js-signup');
  var note = document.querySelector('.js-note');
  var account = document.querySelector('.js-account');

  getJSON('/api/v1/me').then(function (me) {
    var who = me && me.user && (me.user.email || me.user.login);
    signup.textContent = 'Open the dashboard';
    signup.href = '/sandboxes';
    note.textContent = who ? 'Signed in as ' + who + '.' : '';
    account.textContent = 'Dashboard';
    account.href = '/sandboxes';
  }).catch(function () {
    getJSON('/api/v1/auth/methods').then(function (m) {
      var doms = (m && m.allowedEmailDomains) || [];
      note.textContent = doms.length ? 'For @' + doms.join(', @') + ' accounts.' : '';
      if (!m || !m.google) { signup.href = '/signin'; signup.textContent = 'Sign in'; }
    }).catch(function () { /* keep the defaults */ });
  });
})();
