// Light/dark toggle shared by the landing page and the dashboard. The choice is kept in
// localStorage; without one the page follows the system setting.
(function () {
  'use strict';
  var KEY = 'ship_theme';
  var root = document.documentElement;
  function current() {
    var t = root.getAttribute('data-theme');
    if (t) return t;
    return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
  }
  function paint(b) {
    var dark = current() === 'dark';
    b.textContent = dark ? '☀' : '☾';
    b.title = dark ? 'Light theme' : 'Dark theme';
    b.setAttribute('aria-label', b.title);
  }
  var buttons = document.querySelectorAll('.theme-toggle');
  Array.prototype.forEach.call(buttons, function (b) {
    paint(b);
    b.addEventListener('click', function () {
      var next = current() === 'dark' ? 'light' : 'dark';
      root.setAttribute('data-theme', next);
      try { localStorage.setItem(KEY, next); } catch (e) { /* private mode */ }
      Array.prototype.forEach.call(buttons, paint);
    });
  });
})();
