// Ship dashboard: a dependency-free single page app that talks to /api/v1.
// All user-controlled content is rendered with textContent (via h()), never innerHTML.
(function () {
  'use strict';

  var API = '/api/v1';
  var KEY_STORAGE = 'ship_api_key';
  var app = document.getElementById('app');
  var topbar = document.getElementById('topbar');
  var me = null; // current user, from GET /me
  var unmount = null; // cleanup of the current view
  var mountSeq = 0; // increments on every navigation, lets async work detect it is stale

  // ---------- DOM helpers ----------

  // h(tag, attrs, ...children). attrs: class, text, on<event> handlers, dataset via data-*,
  // boolean props (disabled, checked, hidden...), everything else via setAttribute.
  function h(tag, attrs) {
    var el = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        var v = attrs[k];
        if (v === undefined || v === null || v === false) return;
        if (k === 'class') el.className = v;
        else if (k === 'text') el.textContent = v;
        else if (k.slice(0, 2) === 'on' && typeof v === 'function') el.addEventListener(k.slice(2), v);
        else if (k === 'value') el.value = v;
        else if (v === true) { el.setAttribute(k, ''); if (k in el) el[k] = true; }
        else el.setAttribute(k, String(v));
      });
    }
    for (var i = 2; i < arguments.length; i++) append(el, arguments[i]);
    return el;
  }

  function append(el, child) {
    if (child === undefined || child === null || child === false) return;
    if (Array.isArray(child)) { child.forEach(function (c) { append(el, c); }); return; }
    if (typeof child === 'string' || typeof child === 'number') child = document.createTextNode(String(child));
    el.appendChild(child);
  }

  function clear(el) { while (el.firstChild) el.removeChild(el.firstChild); }

  function replace(el) {
    clear(el);
    for (var i = 1; i < arguments.length; i++) append(el, arguments[i]);
  }

  // Internal link handled by the router.
  function link(href, text, cls) { return h('a', { href: href, 'data-link': true, class: cls }, text); }

  // External link, only for http(s) URLs so a hostile value cannot become javascript:.
  function safeURL(u) { return typeof u === 'string' && /^https?:\/\//i.test(u) ? u : null; }
  function extLink(u, text) {
    var s = safeURL(u);
    if (!s) return h('span', { class: 'mono' }, u || '');
    return h('a', { href: s, target: '_blank', rel: 'noopener noreferrer', class: 'mono' }, text || s);
  }

  function mono(text) { return h('span', { class: 'mono' }, text == null ? '' : String(text)); }

  function toast(message, isError) {
    var box = document.getElementById('toast');
    var m = h('div', { class: 'msg' + (isError ? ' err' : '') }, message);
    box.appendChild(m);
    setTimeout(function () { m.remove(); }, isError ? 7000 : 3500);
  }

  function errMsg(e) {
    if (e && e.body && e.body.message) {
      var m = e.body.message, c = e.body.code;
      // The server often prefixes the message with its code already ("code: text").
      return c && m.indexOf(c + ':') !== 0 ? m + ' (' + c + ')' : m;
    }
    return (e && e.message) || String(e);
  }

  function fmtTime(v) {
    if (!v) return '';
    var d = new Date(typeof v === 'number' ? v : String(v));
    if (isNaN(d)) return String(v);
    return d.toLocaleString();
  }

  function ago(v) {
    if (!v) return h('span', { class: 'muted' }, 'never');
    var d = new Date(typeof v === 'number' ? v : String(v));
    if (isNaN(d)) return h('span', null, String(v));
    var s = Math.round((Date.now() - d.getTime()) / 1000);
    var future = s < 0;
    s = Math.abs(s);
    var txt;
    if (s < 60) txt = s + 's';
    else if (s < 3600) txt = Math.floor(s / 60) + 'm';
    else if (s < 86400) txt = Math.floor(s / 3600) + 'h';
    else txt = Math.floor(s / 86400) + 'd';
    return h('span', { title: d.toLocaleString() }, future ? 'in ' + txt : txt + ' ago');
  }

  function dollars(cost) {
    var n = cost && typeof cost.dollars === 'number' ? cost.dollars : 0;
    return '$' + (n < 1 ? n.toFixed(4) : n.toFixed(2));
  }

  var STATE_CLASS = {
    ready: 'ok', idle: 'ok', running: 'info',
    provisioning: 'warn', provisioned: 'warn', cloning: 'warn', archiving: 'warn',
    archived: '', error: 'err'
  };
  function stateBadge(state) { return h('span', { class: 'badge ' + (STATE_CLASS[state] || '') }, state || 'unknown'); }
  function isLive(state) { return state === 'ready' || state === 'idle' || state === 'running'; }

  // ---------- API ----------

  function apiKey() { try { return localStorage.getItem(KEY_STORAGE) || ''; } catch (e) { return ''; } }
  function setAPIKey(k) { try { if (k) localStorage.setItem(KEY_STORAGE, k); else localStorage.removeItem(KEY_STORAGE); } catch (e) { /* ignore */ } }

  function ApiError(status, body) {
    this.status = status;
    this.body = body || {};
    this.message = (body && body.message) || ('HTTP ' + status);
  }
  ApiError.prototype = Object.create(Error.prototype);

  function authHeaders(extra) {
    var hd = extra || {};
    var k = apiKey();
    if (k) hd['Authorization'] = 'Bearer ' + k;
    return hd;
  }

  // api(method, path, body?, opts?) resolves with the parsed JSON body or rejects with ApiError.
  // opts.noRedirect: do not jump to sign in on 401. opts.headers: extra headers.
  function api(method, path, body, opts) {
    opts = opts || {};
    var headers = authHeaders(Object.assign({ 'Accept': 'application/json' }, opts.headers || {}));
    var init = { method: method, headers: headers, credentials: 'same-origin', signal: opts.signal };
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(body);
    }
    return fetch(API + path, init).then(function (res) {
      return res.text().then(function (text) {
        var data = null;
        if (text) { try { data = JSON.parse(text); } catch (e) { data = { message: text.slice(0, 200) }; } }
        if (!res.ok || (data && data.ok === false)) {
          var err = new ApiError(res.status, data);
          if (res.status === 401 && !opts.noRedirect) handleUnauthorized();
          throw err;
        }
        return data || {};
      });
    });
  }

  function qs(params) {
    var parts = [];
    Object.keys(params).forEach(function (k) {
      if (params[k] !== undefined && params[k] !== null && params[k] !== '') parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(params[k]));
    });
    return parts.length ? '?' + parts.join('&') : '';
  }

  function enc(id) { return encodeURIComponent(id); }

  function handleUnauthorized() {
    if (apiKey()) setAPIKey('');
    me = null;
    var here = location.pathname + location.search;
    if (location.pathname !== '/signin') go('/signin' + qs({ next: here }), true);
  }

  function loadMe() {
    return api('GET', '/me', undefined, { noRedirect: true }).then(function (r) {
      me = r.user || null;
      return me;
    });
  }

  // ---------- Router ----------

  var routes = [
    { re: /^\/signin$/, view: viewSignIn, public: true },
    { re: /^\/claim$/, view: viewClaim },
    { re: /^\/(?:sandboxes|playground)?$/, view: viewPlay, nav: 'playground' },
    { re: /^\/sandboxes-list$/, view: viewSandboxes, nav: 'playground' },
    { re: /^\/logs$/, view: viewLogs, nav: 'logs' },
    { re: /^\/logs\/([^/]+)$/, view: viewLog, nav: 'logs' },
    { re: /^\/sandboxes\/([^/]+)$/, view: viewSandbox, nav: 'sandboxes' },
    { re: /^\/environments$/, view: viewEnvironments, nav: 'environments' },
    { re: /^\/environments\/([^/]+)$/, view: viewEnvironment, nav: 'environments' },
    { re: /^\/api-keys$/, view: viewAPIKeys, nav: 'api-keys' },
    { re: /^\/webhooks$/, view: viewWebhooks, nav: 'webhooks' },
    { re: /^\/ci$/, view: viewCI, nav: 'ci' },
    { re: /^\/oauth$/, view: viewOAuth, nav: 'oauth' },
    { re: /^\/ai$/, view: viewAI, nav: 'ai' },
  ];

  function go(path, replaceState) {
    if (replaceState) history.replaceState(null, '', path);
    else history.pushState(null, '', path);
    render();
  }

  function render() {
    if (unmount) { try { unmount(); } catch (e) { /* ignore */ } unmount = null; }
    var seq = ++mountSeq;
    var path = location.pathname.replace(/\/+$/, '') || '/';
    var route = null, m = null;
    for (var i = 0; i < routes.length; i++) {
      m = path.match(routes[i].re);
      if (m) { route = routes[i]; break; }
    }
    clear(app);
    if (!route) {
      showChrome(!!me, null);
      append(app, h('div', { class: 'panel' }, h('h1', null, 'Not found'), link('/sandboxes', 'Go to sandboxes')));
      return;
    }
    var params = m.slice(1).map(decodeURIComponent);
    var ctx = { alive: function () { return seq === mountSeq; }, params: params, query: new URLSearchParams(location.search) };
    var start = route.public || me ? Promise.resolve(me) : loadMe();
    start.then(function () {
      if (!ctx.alive()) return;
      if (!route.public && !me) throw new ApiError(401, null);
      showChrome(!route.public, route.nav);
      var cleanup = route.view(app, ctx);
      if (typeof cleanup === 'function') {
        if (ctx.alive()) unmount = cleanup; else cleanup();
      }
    }).catch(function (e) {
      if (!ctx.alive()) return;
      if (e && e.status === 401) { handleUnauthorized(); return; }
      showChrome(false, null);
      append(app, h('div', { class: 'panel auth' }, h('h2', null, 'Cannot reach the Ship API'), h('p', { class: 'err-text' }, errMsg(e)),
        h('button', { onclick: function () { render(); } }, 'Retry')));
    });
  }

  function showChrome(show, nav) {
    topbar.hidden = !show;
    document.getElementById('whoami').textContent = me ? (me.email || me.login || me.displayName || me.id || '') : '';
    var links = topbar.querySelectorAll('[data-nav]');
    for (var i = 0; i < links.length; i++) links[i].classList.toggle('active', links[i].getAttribute('data-nav') === nav);
  }

  document.addEventListener('click', function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var a = e.target.closest && e.target.closest('a[data-link]');
    if (!a) return;
    e.preventDefault();
    go(a.getAttribute('href'));
  });
  window.addEventListener('popstate', render);

  document.getElementById('signout').addEventListener('click', function () {
    api('POST', '/auth/logout', {}, { noRedirect: true }).catch(function () { /* already signed out */ }).then(function () {
      setAPIKey('');
      me = null;
      go('/signin', true);
    });
  });

  // Small helper to run an action from a button: disables it while pending and toasts errors.
  function action(btn, fn) {
    btn.disabled = true;
    return Promise.resolve().then(fn).catch(function (e) { toast(errMsg(e), true); }).then(function () { btn.disabled = false; });
  }

  function secretBox(title, secret, note) {
    var copy = h('button', { class: 'small', type: 'button', onclick: function () {
      if (navigator.clipboard) navigator.clipboard.writeText(secret).then(function () { toast('Copied'); });
    } }, 'Copy');
    return h('div', { class: 'secret' }, h('div', { class: 'row between' }, h('strong', null, title), copy),
      h('code', null, secret), h('div', { class: 'muted' }, note || 'Store it now. It will not be shown again.'));
  }

  function field(labelText, input) { return h('div', { class: 'field' }, h('label', null, labelText), input); }

  // ---------- Sign in ----------

  function viewSignIn(root, ctx) {
    var next = ctx.query.get('next') || '/playground';
    if (next.charAt(0) !== '/' || next.charAt(1) === '/') next = '/playground'; // only same-origin paths
    var claimNote = /^\/claim/.test(next) ? h('p', { class: 'muted' }, 'Sign in to approve the agent sign-in request.') : null;
    var err = h('p', { class: 'err-text' });

    function done() { go(next, true); }

    var login = h('input', { name: 'login', autocomplete: 'username', required: true });
    var password = h('input', { name: 'password', type: 'password', autocomplete: 'current-password', required: true });
    var pwForm = h('form', { onsubmit: function (e) {
      e.preventDefault();
      err.textContent = '';
      var btn = pwForm.querySelector('button');
      btn.disabled = true;
      setAPIKey(''); // a stale key would override the new session cookie
      api('POST', '/auth/login', { login: login.value.trim(), password: password.value }, { noRedirect: true })
        .then(loadMe).then(done)
        .catch(function (e) { err.textContent = errMsg(e); })
        .then(function () { btn.disabled = false; });
    } }, field('Login', login), field('Password', password), h('button', { class: 'primary', type: 'submit' }, 'Sign in'));

    var key = h('input', { name: 'apikey', type: 'password', placeholder: 'ship_...', autocomplete: 'off', class: 'mono', required: true });
    var keyForm = h('form', { onsubmit: function (e) {
      e.preventDefault();
      err.textContent = '';
      setAPIKey(key.value.trim());
      loadMe().then(done).catch(function (e) { setAPIKey(''); err.textContent = errMsg(e); });
    } }, field('API key', key), h('button', { type: 'submit' }, 'Use API key'));

    if (ctx.query.get('error')) err.textContent = ctx.query.get('error');
    var google = h('div', { hidden: true });
    api('GET', '/auth/methods', undefined, { noRedirect: true }).then(function (m) {
      if (!m || !m.google) return;
      var restricted = !!m.restricted;
      replace(google, h('a', { class: 'btn primary google', href: '/api/v1/auth/google' + qs({ next: next }) }, 'Sign in with Google'),
        restricted ? h('p', { class: 'muted' }, 'Private beta.') : null,
        h('div', { class: 'or' }, 'or'));
      google.hidden = false;
    }).catch(function () { /* password sign-in still works */ });

    replace(root, h('div', { class: 'auth' }, h('a', { class: 'brand', href: '/' }, 'ship'),
      h('div', { class: 'panel' }, claimNote, google, pwForm, h('div', { class: 'or' }, 'or'), keyForm, err)));
    login.focus();
  }

  // ---------- Agent auth claim ----------

  function viewClaim(root, ctx) {
    var code = ctx.query.get('code') || '';
    var status = h('p');
    var btn = h('button', { class: 'primary', type: 'button', disabled: !code, onclick: function () {
      action(btn, function () {
        return api('POST', '/agent-auth/claim', { claimCode: code }).then(function () {
          replace(status, h('span', { class: 'badge ok' }, 'approved'), ' The agent is now signed in as ', mono(me && me.login), '. You can close this tab.');
          btn.hidden = true;
        });
      });
    } }, 'Approve sign in');
    replace(root, h('div', { class: 'auth' }, h('div', { class: 'panel' },
      h('h1', null, 'Agent sign-in request'),
      h('p', { class: 'muted' }, 'An agent asked to act as your account. Approve only if the code matches the one it shows.'),
      h('div', { class: 'field' }, h('label', null, 'Code'), h('div', { class: 'mono', style: 'font-size:22px;letter-spacing:.1em' }, code || '(missing code)')),
      btn, status)));
  }

  // ---------- Sandboxes list ----------

  var TYPES = ['small', 'default', 'large', 'xlarge'];

  function sandboxActions(sb, refresh) {
    var stop = h('button', { class: 'small', disabled: !isLive(sb.state), onclick: function () {
      action(stop, function () { return api('POST', '/sandboxes/' + enc(sb.id) + '/stop', {}).then(function () { toast('Stopping ' + sb.id); refresh(); }); });
    } }, 'Stop');
    var resume = h('button', { class: 'small', disabled: isLive(sb.state), onclick: function () {
      action(resume, function () { return api('POST', '/sandboxes/' + enc(sb.id) + '/resume', {}).then(function () { toast('Resuming ' + sb.id); refresh(); }); });
    } }, 'Resume');
    var fork = h('button', { class: 'small', onclick: function () {
      action(fork, function () {
        return api('POST', '/sandboxes/' + enc(sb.id) + '/fork', {}).then(function (r) {
          var nid = (r.sandbox && r.sandbox.id) || (r.sandboxes && r.sandboxes[0] && r.sandboxes[0].id) || '';
          toast('Forked ' + sb.id + (nid ? ' to ' + nid : ''));
          refresh();
        });
      });
    } }, 'Fork');
    var del = h('button', { class: 'small danger', onclick: function () {
      if (!confirm('Delete sandbox ' + (sb.name ? sb.name + ' ' : '') + '(' + sb.id + ')? Its data is removed permanently.')) return;
      action(del, function () {
        return api('DELETE', '/sandboxes/' + enc(sb.id), undefined, { headers: { 'X-Ship-Confirm-Delete': sb.id } })
          .then(function () { toast('Deleting ' + sb.id); refresh(true); });
      });
    } }, 'Delete');
    return [stop, resume, fork, del];
  }

  function viewSandboxes(root, ctx) {
    var cursors = [null]; // cursor of every loaded page, refreshed together
    var hasMore = false, nextCursor = null;
    var tbody = h('tbody');
    var more = h('button', { hidden: true, onclick: function () { if (nextCursor) { cursors.push(nextCursor); refresh(); } } }, 'Load more');
    var status = h('span', { class: 'muted' });
    var timer = null, inflight = false, again = false;

    function refresh() {
      if (inflight) { again = true; return; }
      inflight = true;
      again = false;
      var all = [];
      var chain = Promise.resolve();
      cursors.forEach(function (c) {
        chain = chain.then(function () {
          return api('GET', '/sandboxes' + qs({ cursor: c, limit: 50 })).then(function (r) {
            all = all.concat(r.sandboxes || []);
            var pi = r.pageInfo || {};
            hasMore = !!pi.hasMore; nextCursor = pi.nextCursor || null;
          });
        });
      });
      chain.then(function () {
        if (!ctx.alive()) return;
        renderRows(all);
        status.textContent = all.length + ' sandbox' + (all.length === 1 ? '' : 'es');
        more.hidden = !(hasMore && nextCursor);
      }).catch(function (e) {
        if (ctx.alive() && e.status !== 401) status.textContent = 'Refresh failed: ' + errMsg(e);
      }).then(function () { inflight = false; if (again && ctx.alive()) refresh(); });
    }

    function renderRows(list) {
      clear(tbody);
      if (!list.length) {
        tbody.appendChild(h('tr', null, h('td', { colspan: 7, class: 'empty' }, 'No sandboxes yet. Create one above.')));
        return;
      }
      list.forEach(function (sb) {
        tbody.appendChild(h('tr', null,
          h('td', null, link('/sandboxes/' + enc(sb.id), sb.name || '(unnamed)')),
          h('td', null, mono(sb.id)),
          h('td', null, stateBadge(sb.state), sb.health === 'degraded' ? h('span', { class: 'badge warn', title: sb.healthReason || '' }, 'degraded') : null),
          h('td', { class: 'mono' }, sb.type || ''),
          h('td', null, ago(sb.createdAt)),
          h('td', { class: 'mono' }, dollars(sb.cost)),
          h('td', { class: 'actions' }, sandboxActions(sb, refresh))));
      });
    }

    var name = h('input', { placeholder: 'optional' });
    var type = h('select', null, TYPES.map(function (t) { return h('option', { value: t, selected: t === 'default' }, t); }));
    var env = h('select', null, h('option', { value: '' }, '(account default)'));
    api('GET', '/environments').then(function (r) {
      (r.environments || []).forEach(function (e) { env.appendChild(h('option', { value: e.id }, e.name + (e.isDefault ? ' (default)' : ''))); });
    }).catch(function () { /* environment list is optional for creating */ });

    var createBtn = h('button', { class: 'primary', type: 'submit' }, 'New sandbox');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { type: type.value };
      if (name.value.trim()) body.name = name.value.trim();
      if (env.value) body.environment = env.value;
      action(createBtn, function () {
        return api('POST', '/sandboxes', body).then(function (r) {
          toast('Created ' + ((r.sandbox && r.sandbox.id) || 'sandbox'));
          name.value = '';
          refresh();
        });
      });
    } }, field('Name', name), field('Type', type), field('Environment', env), createBtn);

    replace(root,
      h('div', { class: 'row between' }, h('h1', null, 'Sandboxes'), status),
      h('div', { class: 'panel' }, form),
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Name', 'ID', 'State', 'Type', 'Created', 'Cost', ''].map(function (t) { return h('th', null, t); }))),
        tbody), h('div', { class: 'row', style: 'margin-top:10px' }, more)));

    refresh();
    timer = setInterval(function () { if (!document.hidden) refresh(); }, 5000);
    return function () { clearInterval(timer); };
  }

  // ---------- Sandbox detail ----------

  function viewSandbox(root, ctx) {
    var id = ctx.params[0];
    var base = '/sandboxes/' + enc(id);
    var cleanups = [];
    var sandbox = null;

    var title = h('h1', null, id);
    var actionsBox = h('div', { class: 'row' });
    var info = h('dl', { class: 'kv' });
    var portsBody = h('tbody');
    var historyBody = h('tbody');

    function loadInfo() {
      return api('GET', base).then(function (r) {
        if (!ctx.alive()) return;
        sandbox = r.sandbox || {};
        replace(title, sandbox.name || sandbox.id, ' ', stateBadge(sandbox.state));
        replace(actionsBox, sandboxActions(sandbox, function (deleted) {
          if (deleted) go('/sandboxes'); else loadInfo();
        }));
        var rows = [
          ['ID', mono(sandbox.id)],
          ['State', [stateBadge(sandbox.state), sandbox.error ? h('span', { class: 'err-text' }, ' ' + sandbox.error) : null]],
          ['Health', sandbox.health ? (sandbox.health + (sandbox.healthReason ? ': ' + sandbox.healthReason : '')) : ''],
          ['Type', mono((sandbox.type || '') + '  ' + (sandbox.vcpu || '?') + ' vCPU, ' + (sandbox.memoryGB || '?') + ' GB RAM, ' + (sandbox.diskGB || '?') + ' GB disk')],
          ['Provider', sandbox.machineProvider ? mono(sandbox.machineProvider) : null],
          ['Created', fmtTime(sandbox.createdAt)],
          ['Auto stop', sandbox.archiveAfter ? ago(sandbox.archiveAfter) : h('span', { class: 'muted' }, 'off')],
          ['IP', sandbox.ip ? mono(sandbox.ip) : null],
          ['SSH', sandbox.sshEndpoint ? mono(sandbox.sshEndpoint) : null],
          ['URL', sandbox.url ? extLink(sandbox.url) : ''],
          ['Environment', sandbox.environmentId ? mono(sandbox.environmentId) : null],
          ['Forked from', sandbox.forkedFrom ? link('/sandboxes/' + enc(sandbox.forkedFrom), sandbox.forkedFrom, 'mono') : ''],
          ['Network', sandbox.network ? mono((sandbox.network.mode || '') + ' / inbound ' + (sandbox.network.inbound || '')) : ''],
          ['Cost', mono(dollars(sandbox.cost) + (sandbox.cost && sandbox.cost.seconds ? '  (' + Math.round(sandbox.cost.seconds / 60) + ' min)' : ''))]
        ];
        clear(info);
        rows.forEach(function (r) {
          if (r[1] === '' || r[1] === null) return;
          info.appendChild(h('dt', null, r[0]));
          info.appendChild(h('dd', null, r[1]));
        });
      }).catch(function (e) {
        if (ctx.alive() && e.status === 404) replace(title, 'Sandbox not found: ', mono(id));
        else if (ctx.alive() && e.status !== 401) toast(errMsg(e), true);
      });
    }

    function loadPorts() {
      return api('GET', base + '/host').then(function (r) {
        if (!ctx.alive()) return;
        clear(portsBody);
        var ports = r.ports || [];
        if (!ports.length) { portsBody.appendChild(h('tr', null, h('td', { colspan: 4, class: 'empty' }, 'No ports exposed.'))); return; }
        ports.forEach(function (p) {
          portsBody.appendChild(h('tr', null,
            h('td', { class: 'mono' }, String(p.port)),
            h('td', null, h('span', { class: 'badge ' + (p.access === 'public' ? 'warn' : '') }, p.access || (p.isProtected ? 'private' : 'public'))),
            h('td', null, p.rawEndpoint ? mono(p.rawEndpoint) : extLink(p.url, p.baseUrl || p.url)),
            h('td', { class: 'mono muted' }, (p.protocol || 'http') + (p.title ? ' ' + p.title : ''))));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(portsBody, h('tr', null, h('td', { colspan: 4, class: 'empty' }, errMsg(e)))); });
    }

    function loadHistory() {
      return api('GET', base + '/command-history' + qs({ limit: 20 })).then(function (r) {
        if (!ctx.alive()) return;
        clear(historyBody);
        var cmds = r.commands || [];
        if (!cmds.length) { historyBody.appendChild(h('tr', null, h('td', { colspan: 4, class: 'empty' }, 'No commands yet.'))); return; }
        cmds.forEach(function (c) {
          var exit = c.exitCode == null ? '' : String(c.exitCode);
          historyBody.appendChild(h('tr', null,
            h('td', { class: 'mono' }, c.command || ''),
            h('td', null, h('span', { class: 'badge ' + (c.status === 'exited' && c.exitCode === 0 ? 'ok' : c.status === 'running' ? 'info' : c.status === 'exited' ? 'err' : 'warn') }, c.status || '')),
            h('td', { class: 'mono' }, exit),
            h('td', null, ago(c.startedAt))));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(historyBody, h('tr', null, h('td', { colspan: 4, class: 'empty' }, errMsg(e)))); });
    }

    // Expose port form.
    var portInput = h('input', { type: 'number', min: 1, max: 65535, placeholder: '3000', required: true, style: 'width:110px' });
    var publicBox = h('input', { type: 'checkbox' });
    var exposeBtn = h('button', { type: 'submit' }, 'Expose');
    var exposeForm = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var port = parseInt(portInput.value, 10);
      if (!(port > 0 && port < 65536)) { toast('Port must be 1 to 65535', true); return; }
      action(exposeBtn, function () {
        return api('POST', base + '/host', { port: port, public: publicBox.checked }).then(function () { portInput.value = ''; loadPorts(); });
      });
    } }, field('Port', portInput), h('label', { class: 'check' }, publicBox, 'Public (no token)'), exposeBtn);

    // Run command box.
    var cmdInput = h('input', { class: 'mono', placeholder: 'ls -la', style: 'flex:1;min-width:200px', required: true });
    var runBtn = h('button', { class: 'primary', type: 'submit' }, 'Run');
    var cmdOut = h('div');
    var cmdForm = h('form', { class: 'row', onsubmit: function (e) {
      e.preventDefault();
      var command = cmdInput.value;
      if (!command.trim()) return;
      replace(cmdOut, h('p', { class: 'muted' }, 'Running...'));
      action(runBtn, function () {
        return api('POST', base + '/commands', { command: command }).then(function (r) {
          if (!ctx.alive()) return;
          var exit = r.exitCode == null ? (r.signal ? 'signal ' + r.signal : 'none') : String(r.exitCode);
          replace(cmdOut,
            h('div', { class: 'row muted' }, 'exit ', h('span', { class: 'badge ' + (r.exitCode === 0 ? 'ok' : 'err') }, exit),
              r.timedOut ? h('span', { class: 'badge warn' }, 'timed out') : null,
              r.oomKilled ? h('span', { class: 'badge err' }, 'oom killed') : null),
            r.stdout ? h('pre', { class: 'out' }, r.stdout + (r.stdoutTruncated ? '\n[truncated]' : '')) : null,
            r.stderr ? h('pre', { class: 'out stderr' }, r.stderr + (r.stderrTruncated ? '\n[truncated]' : '')) : null);
          loadHistory();
        }).catch(function (e) { replace(cmdOut, h('p', { class: 'err-text' }, errMsg(e))); });
      });
    } }, cmdInput, runBtn);

    // Terminal.
    var termWrap = h('div', { class: 'term-wrap', hidden: true });
    var termBtn = h('button', { type: 'button' }, 'Open terminal');
    var termSession = null;
    termBtn.addEventListener('click', function () {
      if (termSession) { termSession.close(); termSession = null; termWrap.hidden = true; termBtn.textContent = 'Open terminal'; return; }
      termWrap.hidden = false;
      termBtn.textContent = 'Close terminal';
      termSession = openTerminal(termWrap, id, function () { termBtn.textContent = 'Reconnect'; termSession = null; });
    });
    cleanups.push(function () { if (termSession) termSession.close(); });

    // Desktop.
    var desktopBox = h('div');
    var desktopBtn = h('button', { type: 'button', onclick: function () {
      action(desktopBtn, function () {
        return api('POST', base + '/desktop', {}).then(function (r) {
          if (!ctx.alive()) return;
          var u = safeURL(r.desktopUrl);
          if (!u) { replace(desktopBox, h('p', { class: 'muted' }, r.message || (r.provisioning ? 'The desktop is starting, try again in a few seconds.' : 'No desktop URL returned.'))); return; }
          // desktopUrl is the low-latency stream (Selkies) when the image has it; novncUrl the fallback.
          var vnc = r.stream === 'selkies' ? safeURL(r.novncUrl) : null;
          replace(desktopBox,
            h('div', { class: 'row', style: 'margin:8px 0' }, extLink(u, 'Open in new tab'),
              vnc ? extLink(vnc, 'noVNC fallback') : null,
              r.provisioning ? h('span', { class: 'muted' }, 'still starting, reload the frame if it is blank') : null),
            h('iframe', { class: 'desktop-frame', src: u, allow: 'clipboard-read; clipboard-write; fullscreen; autoplay; keyboard-map; pointer-lock',
              allowfullscreen: 'true', referrerpolicy: 'no-referrer' }));
        });
      });
    } }, 'Open desktop');

    // Events.
    var eventsBox = h('div', { class: 'events' });
    var eventsStatus = h('span', { class: 'muted' }, 'connecting');
    var agent = agentPanel(id, ctx);
    cleanups.push(agent.cleanup);
    cleanups.push(followEvents(base + '/events' + qs({ follow: 1 }), ctx, eventsBox, eventsStatus, agent.onEvent));

    replace(root,
      h('div', { class: 'row muted', style: 'margin-bottom:8px' }, link('/sandboxes', 'Sandboxes'), '/', mono(id)),
      h('div', { class: 'row between' }, title, actionsBox),
      h('div', { class: 'grid2' },
        h('div', { class: 'panel' }, h('h2', null, 'Info'), info),
        h('div', null,
          h('div', { class: 'panel' }, h('h2', null, 'Hosted ports'), h('table', null,
            h('thead', null, h('tr', null, ['Port', 'Access', 'URL', 'Protocol'].map(function (t) { return h('th', null, t); }))), portsBody),
            h('div', { style: 'margin-top:12px' }, exposeForm)),
          h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Events'), eventsStatus), eventsBox))),
      agent.el,
      h('div', { class: 'panel' }, h('h2', null, 'Run a command'), cmdForm, cmdOut),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Terminal'), termBtn), termWrap),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Desktop'), desktopBtn), desktopBox),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Command history'),
        h('button', { class: 'small', onclick: loadHistory }, 'Refresh')),
        h('table', null, h('thead', null, h('tr', null, ['Command', 'Status', 'Exit', 'Started'].map(function (t) { return h('th', null, t); }))), historyBody)));

    loadInfo(); loadPorts(); loadHistory();
    var timer = setInterval(function () { if (!document.hidden) loadInfo(); }, 5000);
    cleanups.push(function () { clearInterval(timer); });
    return function () { cleanups.forEach(function (f) { try { f(); } catch (e) { /* ignore */ } }); };
  }

  // followEvents streams NDJSON events into box until the returned cleanup is called.
  // It reconnects with backoff when the stream ends or fails. onEvent, when given, also
  // receives every new (deduplicated, non heartbeat) event.
  function followEvents(path, ctx, box, statusEl, onEvent) {
    var controller = null, stopped = false, retry = null, delay = 1000;
    var MAX = 300;
    var lastSeq = 0;

    function addEvent(ev) {
      if (ev.type === 'heartbeat') { statusEl.textContent = statusEl.getAttribute('data-short') ? 'live' : 'live, heartbeat ' + new Date().toLocaleTimeString(); return; }
      if (typeof ev.seq === 'number') { if (ev.seq <= lastSeq) return; lastSeq = ev.seq; }
      if (onEvent) { try { onEvent(ev); } catch (e) { /* a listener bug must not stop the stream */ } }
      var stick = box.scrollTop + box.clientHeight >= box.scrollHeight - 8;
      var data = ev.data && Object.keys(ev.data).length ? JSON.stringify(ev.data) : '';
      box.appendChild(h('div', { class: 'ev' },
        h('span', { class: 't' }, ev.timestamp ? new Date(ev.timestamp).toLocaleTimeString() : ''),
        h('span', { class: 'ty' }, ev.type || 'event'), data));
      while (box.childNodes.length > MAX) box.removeChild(box.firstChild);
      if (stick) box.scrollTop = box.scrollHeight;
    }

    function connect() {
      if (stopped || !ctx.alive()) return;
      controller = new AbortController();
      statusEl.textContent = 'connecting';
      fetch(API + path, { headers: authHeaders({ 'Accept': 'application/x-ndjson' }), credentials: 'same-origin', signal: controller.signal })
        .then(function (res) {
          if (res.status === 401) { handleUnauthorized(); stopped = true; return; }
          if (!res.ok || !res.body) throw new Error('HTTP ' + res.status);
          statusEl.textContent = 'live';
          delay = 1000;
          var reader = res.body.getReader();
          var decoder = new TextDecoder();
          var buf = '';
          function pump() {
            return reader.read().then(function (chunk) {
              if (chunk.done) return;
              buf += decoder.decode(chunk.value, { stream: true });
              var lines = buf.split('\n');
              buf = lines.pop();
              lines.forEach(function (line) {
                line = line.trim();
                if (!line) return;
                try { addEvent(JSON.parse(line)); } catch (e) { /* skip malformed line */ }
              });
              return pump();
            });
          }
          return pump();
        })
        .then(function () { schedule(); }, function (e) {
          if (stopped || (e && e.name === 'AbortError')) return;
          statusEl.textContent = 'disconnected: ' + (e.message || e);
          schedule();
        });
    }

    function schedule() {
      if (stopped || !ctx.alive()) return;
      statusEl.textContent = 'reconnecting';
      retry = setTimeout(connect, delay);
      delay = Math.min(delay * 2, 15000);
    }

    connect();
    return function () { stopped = true; clearTimeout(retry); if (controller) controller.abort(); };
  }

  // ---------- Terminal ----------

  function ptyURL(id, cols, rows) {
    var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    var q = { cols: cols, rows: rows };
    var k = apiKey();
    if (k) q.access_token = k; // browsers cannot set headers on websockets
    return proto + '//' + location.host + API + '/sandboxes/' + enc(id) + '/pty' + qs(q);
  }

  // openTerminal attaches a terminal to el. Uses xterm.js when vendored, else a line terminal.
  // Returns {close}. onEnd is called when the socket closes.
  function openTerminal(el, id, onEnd) {
    clear(el);
    var encoder = new TextEncoder();
    var closed = false;
    var ws;
    function send(data) { if (ws && ws.readyState === 1) ws.send(encoder.encode(data)); }
    function sendResize(cols, rows) { if (ws && ws.readyState === 1) ws.send(JSON.stringify({ type: 'resize', cols: cols, rows: rows })); }

    if (typeof window.Terminal === 'function') {
      var term = new window.Terminal({
        cursorBlink: true, fontSize: 13, convertEol: false, scrollback: 5000,
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
        theme: { background: '#000000', foreground: '#e4e4e7' }
      });
      var fit = window.FitAddon && window.FitAddon.FitAddon ? new window.FitAddon.FitAddon() : null;
      if (fit) term.loadAddon(fit);
      term.open(el);
      if (fit) { try { fit.fit(); } catch (e) { /* not visible yet */ } }
      ws = new WebSocket(ptyURL(id, term.cols, term.rows));
      ws.binaryType = 'arraybuffer';
      ws.onopen = function () { sendResize(term.cols, term.rows); term.focus(); };
      ws.onmessage = function (m) {
        if (m.data instanceof ArrayBuffer) term.write(new Uint8Array(m.data));
        else if (!controlMessage(m.data, function (t) { term.write('\r\n\x1b[2m' + t + '\x1b[0m\r\n'); })) term.write(m.data);
      };
      ws.onclose = function (e) {
        if (!closed) term.write('\r\n\x1b[2m[disconnected' + (e.reason ? ': ' + e.reason : '') + ']\x1b[0m\r\n');
        onEnd();
      };
      var dataSub = term.onData(send);
      var binSub = term.onBinary ? term.onBinary(function (d) {
        var b = new Uint8Array(d.length);
        for (var i = 0; i < d.length; i++) b[i] = d.charCodeAt(i) & 255;
        if (ws.readyState === 1) ws.send(b);
      }) : null;
      var resizeSub = term.onResize(function (sz) { sendResize(sz.cols, sz.rows); });
      var ro = null;
      function refit() { if (fit) { try { fit.fit(); } catch (e) { /* ignore */ } } }
      if (window.ResizeObserver) { ro = new ResizeObserver(refit); ro.observe(el); }
      window.addEventListener('resize', refit);
      return { close: function () {
        closed = true;
        window.removeEventListener('resize', refit);
        if (ro) ro.disconnect();
        dataSub.dispose(); resizeSub.dispose(); if (binSub) binSub.dispose();
        try { ws.close(); } catch (e) { /* ignore */ }
        term.dispose();
        clear(el);
      } };
    }

    return openLineTerminal(el, id, onEnd);
  }

  // controlMessage handles a JSON text frame from the server (for example {"type":"exit"}).
  // Returns true when the frame was a control message.
  function controlMessage(text, show) {
    if (typeof text !== 'string' || text.charAt(0) !== '{') return false;
    try {
      var msg = JSON.parse(text);
      if (!msg || typeof msg.type !== 'string') return false;
      if (msg.type === 'exit') show('[process exited' + (msg.exitCode != null ? ' with code ' + msg.exitCode : '') + ']');
      else if (msg.type === 'error') show('[error: ' + (msg.message || msg.error || 'unknown') + ']');
      return true;
    } catch (e) { return false; }
  }

  // ANSI escape sequences (CSI, OSC, and two-byte ESC sequences) removed for the line terminal.
  var ANSI_RE = /\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[P^_][^\x1b]*\x1b\\|\x1b[@-Z\\-_]/g;
  function stripANSI(s) { return s.replace(ANSI_RE, '').replace(/\r\n/g, '\n').replace(/\r/g, '').replace(/[\x00-\x08\x0b-\x1f\x7f]/g, ''); }

  function openLineTerminal(el, id, onEnd) {
    var encoder = new TextEncoder();
    var decoder = new TextDecoder();
    var out = h('pre');
    var input = h('input', { placeholder: 'type a command and press Enter (Ctrl-C sends interrupt)', autocomplete: 'off', spellcheck: 'false' });
    var wrap = h('div', { class: 'lineterm' }, out, input);
    el.appendChild(wrap);
    var MAXLEN = 200000;
    function write(text) {
      var stick = out.scrollTop + out.clientHeight >= out.scrollHeight - 8;
      var t = out.textContent + stripANSI(text);
      if (t.length > MAXLEN) t = t.slice(t.length - MAXLEN);
      out.textContent = t;
      if (stick) out.scrollTop = out.scrollHeight;
    }
    var cols = 120, rows = 30;
    var closed = false;
    var ws = new WebSocket(ptyURL(id, cols, rows));
    ws.binaryType = 'arraybuffer';
    ws.onopen = function () { ws.send(JSON.stringify({ type: 'resize', cols: cols, rows: rows })); input.focus(); };
    ws.onmessage = function (m) {
      if (m.data instanceof ArrayBuffer) write(decoder.decode(new Uint8Array(m.data), { stream: true }));
      else if (!controlMessage(m.data, function (t) { write('\n' + t + '\n'); })) write(m.data);
    };
    ws.onclose = function (e) { if (!closed) write('\n[disconnected' + (e.reason ? ': ' + e.reason : '') + ']\n'); onEnd(); };
    input.addEventListener('keydown', function (e) {
      if (ws.readyState !== 1) return;
      if (e.key === 'Enter') { e.preventDefault(); ws.send(encoder.encode(input.value + '\r')); input.value = ''; }
      else if (e.ctrlKey && (e.key === 'c' || e.key === 'd') && !input.value) {
        e.preventDefault(); ws.send(encoder.encode(e.key === 'c' ? '\x03' : '\x04'));
      } else if (e.key === 'Tab') { e.preventDefault(); ws.send(encoder.encode(input.value + '\t')); input.value = ''; }
    });
    return { close: function () { closed = true; try { ws.close(); } catch (e) { /* ignore */ } clear(el); } };
  }

  // ---------- Environments ----------

  function viewEnvironments(root, ctx) {
    var tbody = h('tbody');
    function load() {
      return api('GET', '/environments').then(function (r) {
        if (!ctx.alive()) return;
        clear(tbody);
        var list = r.environments || [];
        if (!list.length) { tbody.appendChild(h('tr', null, h('td', { colspan: 5, class: 'empty' }, 'No environments yet.'))); return; }
        list.forEach(function (env) {
          var del = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Delete environment ' + env.name + '?')) return;
            action(del, function () { return api('DELETE', '/environments/' + enc(env.id)).then(function () { toast('Deleted ' + env.name); load(); }); });
          } }, 'Delete');
          tbody.appendChild(h('tr', null,
            h('td', null, link('/environments/' + enc(env.id), env.name || '(unnamed)'), env.isDefault ? [' ', h('span', { class: 'badge ok' }, 'default')] : null),
            h('td', null, mono(env.id)),
            h('td', { class: 'mono' }, env.latestVersionNumber ? 'v' + env.latestVersionNumber : ''),
            h('td', null, ago(env.updatedAt || env.createdAt)),
            h('td', { class: 'actions' }, h('button', { class: 'small', onclick: function () { go('/environments/' + enc(env.id)); } }, 'Edit'), del)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(tbody, h('tr', null, h('td', { colspan: 5, class: 'empty' }, errMsg(e)))); });
    }
    var name = h('input', { placeholder: 'my-env', required: true });
    var btn = h('button', { class: 'primary', type: 'submit' }, 'Create');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      action(btn, function () {
        return api('POST', '/environments', { name: name.value.trim() }).then(function (r) {
          name.value = '';
          var env = r.environment;
          if (env && env.id) go('/environments/' + enc(env.id)); else load();
        });
      });
    } }, field('Name', name), btn);
    replace(root, h('h1', null, 'Environments'),
      h('div', { class: 'panel' }, form),
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Name', 'ID', 'Version', 'Updated', ''].map(function (t) { return h('th', null, t); }))), tbody)));
    load();
  }

  function viewEnvironment(root, ctx) {
    var id = ctx.params[0];
    var name = h('input', { required: true });
    var isDefault = h('input', { type: 'checkbox' });
    var envContents = h('textarea', { placeholder: 'KEY=value\nOTHER="quoted value"', spellcheck: 'false', rows: 10 });
    var setupScript = h('textarea', { placeholder: '#!/bin/bash\napt-get install -y ...', spellcheck: 'false', rows: 10 });
    var meta = h('div', { class: 'muted' });
    var saveBtn = h('button', { class: 'primary', type: 'submit' }, 'Save');

    function fill(env) {
      name.value = env.name || '';
      isDefault.checked = !!env.isDefault;
      envContents.value = env.envContents || '';
      setupScript.value = env.setupScript || '';
      replace(meta, mono(env.id), env.latestVersionNumber ? '  version ' + env.latestVersionNumber : '', env.updatedAt ? ', updated ' + fmtTime(env.updatedAt) : '');
    }

    // GET /environments/{id}, falling back to the list when the single-item route is missing.
    api('GET', '/environments/' + enc(id)).then(function (r) { return r.environment; }).catch(function (e) {
      if (e.status === 401) throw e;
      return api('GET', '/environments').then(function (r) {
        var found = (r.environments || []).filter(function (x) { return x.id === id || x.name === id; })[0];
        if (!found) throw e;
        return found;
      });
    }).then(function (env) { if (ctx.alive() && env) fill(env); })
      .catch(function (e) { if (ctx.alive() && e.status !== 401) toast(errMsg(e), true); });

    var form = h('form', { onsubmit: function (e) {
      e.preventDefault();
      var body = { name: name.value.trim(), isDefault: isDefault.checked, envContents: envContents.value, setupScript: setupScript.value };
      action(saveBtn, function () {
        return api('PUT', '/environments/' + enc(id), body).then(function (r) {
          if (r.environment) fill(r.environment);
          toast('Saved' + (r.versionNumber ? ' as version ' + r.versionNumber : ''));
        });
      });
    } },
      field('Name', name),
      h('div', { class: 'field' }, h('label', { class: 'check' }, isDefault, 'Default environment for new sandboxes')),
      field('Environment variables (dotenv)', envContents),
      field('Setup script (runs when a sandbox starts)', setupScript),
      h('div', { class: 'row' }, saveBtn, link('/environments', 'Back')));

    replace(root,
      h('div', { class: 'row muted', style: 'margin-bottom:8px' }, link('/environments', 'Environments'), '/', mono(id)),
      h('h1', null, 'Edit environment'), h('div', { class: 'panel' }, meta, h('div', { style: 'height:12px' }), form));
  }

  // ---------- API keys ----------

  function viewAPIKeys(root, ctx) {
    var tbody = h('tbody');
    var secretSlot = h('div');
    function showSecret(title, secret) { replace(secretSlot, secret ? h('div', { class: 'panel' }, secretBox(title, secret)) : null); }

    function load() {
      return api('GET', '/api-keys').then(function (r) {
        if (!ctx.alive()) return;
        clear(tbody);
        var keys = r.apiKeys || [];
        if (!keys.length) { tbody.appendChild(h('tr', null, h('td', { colspan: 7, class: 'empty' }, 'No API keys.'))); return; }
        keys.forEach(function (k) {
          var rotate = h('button', { class: 'small', onclick: function () {
            if (!confirm('Rotate key ' + k.name + '? The old secret stops working.')) return;
            action(rotate, function () {
              return api('POST', '/api-keys/' + enc(k.id) + '/rotate', {}).then(function (r) { showSecret('New secret for ' + k.name, r.secret); load(); });
            });
          } }, 'Rotate');
          var revoke = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Revoke key ' + k.name + '? Anything using it stops working.')) return;
            action(revoke, function () { return api('DELETE', '/api-keys/' + enc(k.id)).then(function () { toast('Revoked ' + k.name); load(); }); });
          } }, 'Revoke');
          var scope = k.scope || {};
          var actions = scope.actions || [];
          tbody.appendChild(h('tr', null,
            h('td', null, k.name || '(unnamed)', k.sandboxId ? [' ', h('span', { class: 'badge', title: k.sandboxId }, 'sandbox')] : null),
            h('td', null, mono((k.keyPrefix || '') + '...' + (k.keyLastFour || ''))),
            h('td', { class: 'mono muted', title: actions.join(', ') }, actions.length ? (actions.indexOf('*') >= 0 ? 'all actions' : actions.length + ' actions') : ''),
            h('td', null, ago(k.createdAt)),
            h('td', null, ago(k.lastUsedAt)),
            h('td', null, k.expired ? h('span', { class: 'badge err' }, 'expired') : (k.expiresAt ? ago(k.expiresAt) : h('span', { class: 'muted' }, 'never'))),
            h('td', { class: 'actions' }, rotate, revoke)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(tbody, h('tr', null, h('td', { colspan: 7, class: 'empty' }, errMsg(e)))); });
    }

    var name = h('input', { placeholder: 'ci-runner', required: true });
    var preset = h('select', null, ['full', 'ci', 'readonly', 'agent'].map(function (p) { return h('option', { value: p }, p); }));
    var ttl = h('input', { placeholder: '90d', style: 'width:90px' });
    var btn = h('button', { class: 'primary', type: 'submit' }, 'Create key');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { name: name.value.trim(), preset: preset.value };
      if (ttl.value.trim()) body.ttl = ttl.value.trim();
      action(btn, function () {
        return api('POST', '/api-keys/scoped', body).then(function (r) {
          showSecret('API key ' + body.name, r.secret);
          name.value = ''; ttl.value = '';
          load();
        });
      });
    } }, field('Name', name), field('Preset', preset), field('TTL', ttl), btn);

    replace(root, h('h1', null, 'API keys'), h('div', { class: 'panel' }, form), secretSlot,
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Name', 'Key', 'Scope', 'Created', 'Last used', 'Expires', ''].map(function (t) { return h('th', null, t); }))), tbody)));
    load();
  }

  // ---------- Webhooks ----------

  function viewWebhooks(root, ctx) {
    var tbody = h('tbody');
    var secretSlot = h('div');
    function showSecret(title, secret) { replace(secretSlot, secret ? h('div', { class: 'panel' }, secretBox(title, secret, 'Use it to verify webhook signatures. It will not be shown again.')) : null); }

    function load() {
      return api('GET', '/webhooks').then(function (r) {
        if (!ctx.alive()) return;
        clear(tbody);
        var list = r.webhooks || [];
        if (!list.length) { tbody.appendChild(h('tr', null, h('td', { colspan: 5, class: 'empty' }, 'No webhooks.'))); return; }
        list.forEach(function (w) {
          var rotate = h('button', { class: 'small', onclick: function () {
            if (!confirm('Rotate the signing secret of ' + w.url + '?')) return;
            action(rotate, function () { return api('POST', '/webhooks/' + enc(w.id) + '/rotate', {}).then(function (r) { showSecret('New secret for ' + w.url, r.secret); }); });
          } }, 'Rotate secret');
          var del = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Delete webhook ' + w.url + '?')) return;
            action(del, function () { return api('DELETE', '/webhooks/' + enc(w.id)).then(function () { toast('Deleted webhook'); load(); }); });
          } }, 'Delete');
          var events = w.events || [];
          tbody.appendChild(h('tr', null,
            h('td', null, w.name ? h('div', null, w.name) : null, mono(w.url)),
            h('td', null, mono(w.id)),
            h('td', { class: 'mono muted' }, events.length ? events.join(', ') : 'all events'),
            h('td', null, ago(w.createdAt)),
            h('td', { class: 'actions' }, rotate, del)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(tbody, h('tr', null, h('td', { colspan: 5, class: 'empty' }, errMsg(e)))); });
    }

    var url = h('input', { type: 'url', placeholder: 'https://example.com/hooks/ship', required: true, style: 'min-width:320px' });
    var events = h('input', { placeholder: 'comma separated, empty for all', style: 'min-width:240px' });
    var btn = h('button', { class: 'primary', type: 'submit' }, 'Add webhook');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { url: url.value.trim() };
      var ev = events.value.split(/[\s,]+/).filter(Boolean);
      if (ev.length) body.events = ev;
      action(btn, function () {
        return api('POST', '/webhooks', body).then(function (r) {
          showSecret('Signing secret for ' + body.url, r.secret);
          url.value = ''; events.value = '';
          load();
        });
      });
    } }, field('URL', url), field('Events', events), btn);

    replace(root, h('h1', null, 'Webhooks'), h('div', { class: 'panel' }, form), secretSlot,
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Endpoint', 'ID', 'Events', 'Created', ''].map(function (t) { return h('th', null, t); }))), tbody)));
    load();
  }

  // ---------- Shared helpers for the newer pages ----------

  function thead(cols) { return h('thead', null, h('tr', null, cols.map(function (t) { return h('th', null, t); }))); }
  function emptyRow(tbody, cols, text) { replace(tbody, h('tr', null, h('td', { colspan: cols, class: 'empty' }, text))); }
  function badge(text, cls) { return h('span', { class: 'badge ' + (cls || '') }, text); }
  function num(n) { return typeof n === 'number' ? n.toLocaleString() : (n == null ? '' : String(n)); }
  function secs(n) {
    if (typeof n !== 'number') return '';
    if (n < 60) return Math.round(n) + 's';
    if (n < 3600) return Math.floor(n / 60) + 'm ' + Math.round(n % 60) + 's';
    return Math.floor(n / 3600) + 'h ' + Math.round((n % 3600) / 60) + 'm';
  }
  function usd(n) { return typeof n === 'number' ? '$' + (n < 1 ? n.toFixed(4) : n.toFixed(2)) : ''; }
  function tile(label, value) { return h('div', { class: 'tile' }, h('div', { class: 'muted' }, label), h('div', { class: 'tile-v' }, value)); }
  function lines(text) { return String(text || '').split(/\r?\n/).map(function (l) { return l.trim(); }).filter(Boolean); }

  // ---------- CI ----------

  var CI_STATE_CLASS = { queued: 'warn', running: 'info', success: 'ok', failure: 'err', failed: 'err', refused: 'err', cancelled: '', skipped: '' };
  function ciBadge(state) { return badge(state || 'unknown', CI_STATE_CLASS[state]); }
  function ciDone(state) { return state !== 'queued' && state !== 'running'; }

  function viewCI(root, ctx) {
    var q = ctx.query;
    var fAccount = h('input', { placeholder: 'any', value: q.get('account') || '', list: 'ci-accounts', style: 'width:150px' });
    var accountList = h('datalist', { id: 'ci-accounts' });
    var fRepo = h('input', { placeholder: 'owner/name', value: q.get('repo') || '', style: 'width:180px' });
    var fState = h('select', null, ['all', 'active', 'failed'].map(function (s) { return h('option', { value: s, selected: s === (q.get('state') || 'all') }, s); }));
    var status = h('span', { class: 'muted' });
    var setupBox = h('div');
    var statsBox = h('div');
    var instBox = h('div');
    var jobsBody = h('tbody');
    var detail = h('div');
    var selectedJob = null;
    var inflight = false;

    function filters() { return { account: fAccount.value.trim(), repo: fRepo.value.trim(), state: fState.value === 'all' ? '' : fState.value, limit: 100 }; }

    function refresh() {
      if (inflight) return;
      inflight = true;
      var f = filters();
      history.replaceState(null, '', '/ci' + qs({ account: f.account, repo: f.repo, state: f.state }));
      api('GET', '/ci' + qs(f)).then(function (r) {
        if (!ctx.alive()) return;
        renderSetup(r.setup || {});
        renderStats(r.stats || {}, r.counts || {});
        renderInstallations(r.installations || []);
        renderJobs(r.jobs || []);
        status.textContent = 'updated ' + new Date().toLocaleTimeString();
        if (selectedJob) loadDetail(selectedJob, true);
      }).catch(function (e) {
        if (ctx.alive() && e.status !== 401) status.textContent = 'Refresh failed: ' + errMsg(e);
      }).then(function () { inflight = false; });
    }

    function renderSetup(setup) {
      var steps = setup.steps || [];
      var problems = setup.problems || [];
      replace(setupBox,
        h('div', { class: 'row between' }, h('h2', null, 'Setup'), setup.complete ? badge('complete', 'ok') : badge('incomplete', 'warn')),
        h('ol', { class: 'steps' }, steps.map(function (st) {
          return h('li', { class: st.done ? 'done' : (setup.next === st.id ? 'next' : '') },
            st.done ? badge('done', 'ok') : badge(setup.next === st.id ? 'next' : 'todo', setup.next === st.id ? 'info' : ''), ' ', st.title || st.id,
            st.detail ? h('div', null, h('code', null, st.detail)) : null);
        })),
        problems.length ? h('div', null, h('h2', { style: 'margin-top:12px' }, 'Problems'),
          h('ul', { class: 'problems' }, problems.map(function (p) {
            return h('li', null, h('span', { class: 'err-text' }, p.message || ''), ' ', mono(p.repo || ''),
              p.count > 1 ? ' ' + badge('x' + p.count) : null, ' ', ago(p.at),
              p.jobId ? [' ', h('button', { class: 'small', onclick: function () { selectJob(p.jobId); } }, 'Open job')] : null);
          }))) : null);
    }

    function renderStats(st, counts) {
      var opts = fState.options;
      for (var i = 0; i < opts.length; i++) {
        var n = counts[opts[i].value];
        opts[i].textContent = opts[i].value + (typeof n === 'number' ? ' (' + n + ')' : '');
      }
      var days = st.perDay || [];
      var max = 1;
      days.forEach(function (d) { max = Math.max(max, (d.success || 0) + (d.failure || 0) + (d.other || 0)); });
      replace(statsBox,
        h('h2', null, 'Last 7 days'),
        h('div', { class: 'tiles' },
          tile('Jobs', num(st.jobs || 0)), tile('Running', num(st.running || 0)),
          tile('Success rate', typeof st.successRate === 'number' ? Math.round(st.successRate * 100) + '%' : 'n/a'),
          tile('Median wait', secs(st.medianWaitSeconds) || 'n/a'), tile('Median run', secs(st.medianRunSeconds) || 'n/a'),
          tile('Cost', usd(st.costDollars || 0))),
        days.length ? h('div', { class: 'bars' }, days.map(function (d) {
          var total = (d.success || 0) + (d.failure || 0) + (d.other || 0);
          function seg(n, cls) { var el = h('div', { class: 'seg ' + cls }); el.style.height = (n / max * 100) + '%'; return el; }
          return h('div', { class: 'bar', title: d.day + ': ' + (d.success || 0) + ' passed, ' + (d.failure || 0) + ' failed, ' + (d.other || 0) + ' other' },
            h('div', { class: 'stack' }, seg(d.other || 0, 'other'), seg(d.failure || 0, 'fail'), seg(d.success || 0, 'ok')),
            h('div', { class: 'muted' }, String(d.day || '').slice(5)), h('div', { class: 'mono' }, String(total)));
        })) : null);
    }

    function renderInstallations(list) {
      clear(accountList);
      list.forEach(function (i) { accountList.appendChild(h('option', { value: i.accountLogin })); });
      if (!list.length) { replace(instBox, h('h2', null, 'Installations'), h('p', { class: 'muted' }, 'Nothing connected yet. Install the GitHub App or connect a repository below.')); return; }
      replace(instBox, h('h2', null, 'Installations'), list.map(function (inst) {
        var users = inst.publicRepoUsers || [];
        var repos = inst.repositories || [];
        return h('div', { class: 'inst' },
          h('div', { class: 'row between' },
            h('div', { class: 'row' }, h('strong', null, inst.accountLogin || inst.id), badge(inst.accountType || 'account'),
              inst.allowPublicRepos ? badge('public repos: ' + (users.length ? users.join(', ') : 'everyone'), 'warn') : badge('private repos only')),
            inst.manageUrl ? extLink(inst.manageUrl, 'Manage on GitHub') : null),
          h('table', null, thead(['Repository', 'Visibility', 'Status', 'Jobs (7d)', 'Last']),
            h('tbody', null, repos.length ? repos.map(function (rp) {
              return h('tr', null,
                h('td', null, extLink(rp.htmlUrl, rp.fullName)),
                h('td', null, rp.private ? badge('private') : badge('public', 'warn')),
                h('td', null, badge(rp.status || '', rp.status === 'ready' ? 'ok' : 'warn')),
                h('td', { class: 'mono' }, num(rp.jobs7d || 0)),
                h('td', null, rp.lastState ? ciBadge(rp.lastState) : null, rp.lastAt ? [' ', ago(rp.lastAt)] : null,
                  rp.lastError ? h('div', { class: 'err-text' }, rp.lastError) : null));
            }) : h('tr', null, h('td', { colspan: 5, class: 'empty' }, 'No repositories.')))));
      }));
    }

    function renderJobs(jobs) {
      clear(jobsBody);
      if (!jobs.length) { emptyRow(jobsBody, 10, 'No jobs match. Add runs-on: ship to a workflow job.'); return; }
      jobs.forEach(function (j) {
        var tr = h('tr', { class: 'clickable' + (j.id === selectedJob ? ' selected' : ''), 'data-id': j.id, title: 'Show details and logs', onclick: function (e) {
          if (e.target.closest('a')) return;
          selectJob(j.id);
        } },
          h('td', { class: 'mono' }, j.repo || ''),
          h('td', null, j.workflowName ? h('div', { class: 'muted' }, j.workflowName) : null, j.jobName || ''),
          h('td', { class: 'mono' }, j.headBranch || ''),
          h('td', null, ciBadge(j.state)),
          h('td', { class: 'mono' }, j.machineClass || ''),
          h('td', { class: 'mono' }, secs(j.waitSeconds)),
          h('td', { class: 'mono' }, secs(j.runSeconds)),
          h('td', { class: 'mono' }, usd(j.costDollars)),
          h('td', null, ago(j.queuedAt)),
          h('td', null, j.htmlUrl ? extLink(j.htmlUrl, 'GitHub') : null));
        jobsBody.appendChild(tr);
      });
    }

    function selectJob(id) {
      selectedJob = id;
      detail.removeAttribute('data-done');
      markSelected();
      replace(detail, h('div', { class: 'panel' }, h('p', { class: 'muted' }, 'Loading job ' + id + '...')));
      loadDetail(id, false);
      detail.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    }

    function loadDetail(id, quiet) {
      var jobBase = '/ci/jobs/' + enc(id);
      return api('GET', jobBase).then(function (r) {
        if (!ctx.alive() || selectedJob !== id) return;
        var j = r.job || {};
        if (quiet && ciDone(j.state) && detail.getAttribute('data-done') === id) return; // finished, nothing new
        return api('GET', jobBase + '/logs').then(function (l) { return l.log || ''; }, function (e) { return { error: errMsg(e) }; }).then(function (log) {
          if (!ctx.alive() || selectedJob !== id) return;
          if (ciDone(j.state)) detail.setAttribute('data-done', id); else detail.removeAttribute('data-done');
          var rows = [
            ['Job', mono(j.id)], ['Repository', mono(j.repo)], ['Workflow', j.workflowName || ''], ['Job name', j.jobName || ''],
            ['State', [ciBadge(j.state), j.error ? h('span', { class: 'err-text' }, ' ' + j.error) : null]],
            ['Branch', j.headBranch ? mono(j.headBranch) : ''], ['Commit', j.headSha ? mono(j.headSha.slice(0, 12)) : ''],
            ['Label', j.label ? mono(j.label) : ''], ['Machine', mono(j.machineClass || '')],
            ['Sandbox', j.sandboxId ? [link('/sandboxes/' + enc(j.sandboxId), j.sandboxId, 'mono'), j.sandboxState ? ' (' + j.sandboxState + ')' : ''] : ''],
            ['Queued', fmtTime(j.queuedAt)], ['Started', fmtTime(j.runStartedAt)], ['Finished', fmtTime(j.finishedAt)],
            ['Wait / run', mono(secs(j.waitSeconds) + ' / ' + secs(j.runSeconds))], ['Cost', mono(usd(j.costDollars))],
            ['GitHub', j.htmlUrl ? extLink(j.htmlUrl) : '']
          ];
          var kv = h('dl', { class: 'kv' });
          rows.forEach(function (row) { if (row[1] === '' || row[1] == null) return; kv.appendChild(h('dt', null, row[0])); kv.appendChild(h('dd', null, row[1])); });
          var pre = typeof log === 'string'
            ? h('pre', { class: 'out log' }, log || '(no log output yet)')
            : h('p', { class: 'err-text' }, 'Logs: ' + log.error);
          replace(detail, h('div', { class: 'panel' },
            h('div', { class: 'row between' }, h('h2', null, 'Job ', mono(j.jobName || j.id)),
              h('button', { class: 'small', onclick: function () { selectedJob = null; clear(detail); markSelected(); } }, 'Close')),
            h('div', { class: 'grid2' }, kv, h('div', null, h('label', null, 'Log'), pre))));
          if (pre.tagName === 'PRE') pre.scrollTop = pre.scrollHeight;
          markSelected();
        });
      }).catch(function (e) {
        if (ctx.alive() && selectedJob === id && e.status !== 401) replace(detail, h('div', { class: 'panel' }, h('p', { class: 'err-text' }, errMsg(e))));
      });
    }

    function markSelected() {
      var rows = jobsBody.querySelectorAll('tr.clickable');
      for (var i = 0; i < rows.length; i++) rows[i].classList.toggle('selected', rows[i].getAttribute('data-id') === selectedJob);
    }

    // Connect: GitHub App install or a single repo with a fine grained PAT.
    var connectMsg = h('div');
    var installBtn = h('button', { class: 'primary', type: 'button', onclick: function () {
      clear(connectMsg);
      action(installBtn, function () {
        return api('POST', '/ci/connect', {}).then(function (r) {
          var u = safeURL(r.installUrl);
          if (u) { location.href = u; return; }
          replace(connectMsg, h('p', { class: 'muted' }, r.installation ? 'Connected ' + (r.installation.accountLogin || '') + '.' : 'The server returned no install URL.'));
          refresh();
        }).catch(function (e) { replace(connectMsg, h('p', { class: 'err-text' }, errMsg(e))); });
      });
    } }, 'Install GitHub App');
    var patToken = h('input', { type: 'password', placeholder: 'github_pat_...', autocomplete: 'off', required: true, class: 'mono', style: 'min-width:240px' });
    var patRepo = h('input', { placeholder: 'owner/name', required: true, pattern: '[^/\\s]+/[^/\\s]+', style: 'width:180px' });
    var patBtn = h('button', { type: 'submit' }, 'Connect repository');
    var patForm = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      clear(connectMsg);
      var body = { token: patToken.value.trim(), repo: patRepo.value.trim() };
      action(patBtn, function () {
        return api('POST', '/ci/connect', body).then(function () {
          patToken.value = ''; patRepo.value = '';
          toast('Connected ' + body.repo);
          refresh();
        }).catch(function (e) { patToken.value = ''; replace(connectMsg, h('p', { class: 'err-text' }, errMsg(e))); });
      });
    } }, field('Token (Administration and Webhooks write)', patToken), field('Repository', patRepo), patBtn);

    // Public repositories policy.
    var pubAccount = h('input', { required: true, list: 'ci-accounts', placeholder: 'GitHub account', style: 'width:160px' });
    var pubAllow = h('select', null, h('option', { value: '' }, '(show only)'), h('option', { value: 'true' }, 'allow'), h('option', { value: 'false' }, 'disallow'));
    var pubUsers = h('input', { placeholder: 'me, @teammate', style: 'min-width:200px' });
    var pubOrg = h('input', { placeholder: 'optional', style: 'width:120px' });
    var pubDry = h('input', { type: 'checkbox' });
    var pubBtn = h('button', { type: 'submit' }, 'Apply');
    var pubOut = h('div');
    var pubForm = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { account: pubAccount.value.trim() };
      if (pubAllow.value) body.allow = pubAllow.value === 'true';
      if (pubUsers.value.trim()) body.users = pubUsers.value.trim();
      if (pubOrg.value.trim()) body.org = pubOrg.value.trim();
      if (pubDry.checked) body.dryRun = true;
      clear(pubOut);
      action(pubBtn, function () {
        return api('POST', '/ci/public', body).then(function (r) {
          var users = r.publicRepoUsers || [];
          replace(pubOut, h('div', { class: 'row', style: 'margin-top:10px' },
            body.dryRun ? badge('dry run', 'info') : null,
            r.allowPublicRepos ? badge('public repos allowed', 'warn') : badge('public repos off'),
            users.length ? users.map(function (u) {
              var src = safeURL(u.avatarUrl);
              return h('span', { class: 'user-chip' }, src ? h('img', { src: src, alt: '', referrerpolicy: 'no-referrer' }) : null, u.login);
            }) : h('span', { class: 'muted' }, r.allowPublicRepos ? 'any user can trigger jobs' : 'no users')));
          if (!body.dryRun) refresh();
        }).catch(function (e) { replace(pubOut, h('p', { class: 'err-text' }, errMsg(e))); });
      });
    } }, field('Account', pubAccount), field('Public repos', pubAllow), field('Users', pubUsers), field('Org', pubOrg),
      h('label', { class: 'check' }, pubDry, 'Dry run'), pubBtn);

    var filterForm = h('form', { class: 'inline-form', onsubmit: function (e) { e.preventDefault(); refresh(); } },
      field('Account', fAccount), field('Repository', fRepo), field('State', fState), h('button', { type: 'submit' }, 'Filter'), accountList);
    fState.addEventListener('change', refresh);

    replace(root,
      h('div', { class: 'row between' }, h('h1', null, 'CI'), status),
      h('div', { class: 'grid2' }, h('div', { class: 'panel' }, setupBox), h('div', { class: 'panel' }, statsBox)),
      h('div', { class: 'panel' }, instBox),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Jobs'), filterForm),
        h('div', { class: 'scroll-x' }, h('table', null, thead(['Repository', 'Job', 'Branch', 'State', 'Class', 'Wait', 'Run', 'Cost', 'Queued', '']), jobsBody))),
      detail,
      h('div', { class: 'panel' }, h('h2', null, 'Connect'),
        h('div', { class: 'row' }, installBtn, h('span', { class: 'muted' }, 'or connect one repository with a fine grained token:')),
        h('div', { style: 'margin-top:10px' }, patForm), connectMsg),
      h('div', { class: 'panel' }, h('h2', null, 'Public repositories'),
        h('p', { class: 'muted' }, 'Jobs from public repositories only run when allowed, optionally only for the listed GitHub users.'),
        pubForm, pubOut));

    refresh();
    var timer = setInterval(function () { if (!document.hidden) refresh(); }, 10000);
    return function () { clearInterval(timer); };
  }

  // ---------- OAuth apps (Sign in with Ship) ----------

  function viewOAuth(root, ctx) {
    var appsBody = h('tbody');
    var connBody = h('tbody');
    var secretSlot = h('div');
    var editSlot = h('div');
    function showSecret(title, clientId, secret) {
      replace(secretSlot, h('div', { class: 'panel' }, h('div', { class: 'muted', style: 'margin-bottom:6px' }, 'Client ID ', mono(clientId)), secretBox(title, secret)));
    }

    function loadApps() {
      return api('GET', '/oauth-apps').then(function (r) {
        if (!ctx.alive()) return;
        var apps = r.apps || [];
        clear(appsBody);
        if (!apps.length) { emptyRow(appsBody, 5, 'No apps yet.'); return; }
        apps.forEach(function (a) {
          var edit = h('button', { class: 'small', onclick: function () { openEdit(a); } }, 'Edit');
          var rotate = h('button', { class: 'small', disabled: a.public, title: a.public ? 'Public apps have no secret' : '', onclick: function () {
            if (!confirm('Rotate the client secret of ' + a.name + '? The old secret stops working.')) return;
            action(rotate, function () { return api('POST', '/oauth-apps/' + enc(a.clientId) + '/secret', {}).then(function (r) { showSecret('New client secret for ' + a.name, a.clientId, r.clientSecret); }); });
          } }, 'Rotate secret');
          var del = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Delete app ' + a.name + '? Everyone signed in through it is signed out.')) return;
            action(del, function () { return api('DELETE', '/oauth-apps/' + enc(a.clientId)).then(function () { toast('Deleted ' + a.name); clear(editSlot); loadApps(); }); });
          } }, 'Delete');
          appsBody.appendChild(h('tr', null,
            h('td', null, a.name || '(unnamed)', ' ', a.public ? badge('public') : badge('confidential', 'info'), a.dynamic ? [' ', badge('dynamic')] : null),
            h('td', null, mono(a.clientId)),
            h('td', null, (a.redirectUris || []).map(function (u) { return h('div', { class: 'mono' }, u); })),
            h('td', null, ago(a.createdAt)),
            h('td', { class: 'actions' }, edit, rotate, del)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) emptyRow(appsBody, 5, errMsg(e)); });
    }

    function loadConnections() {
      return api('GET', '/oauth-connections').then(function (r) {
        if (!ctx.alive()) return;
        var list = r.connections || [];
        clear(connBody);
        if (!list.length) { emptyRow(connBody, 5, 'No apps are connected to your account.'); return; }
        list.forEach(function (c) {
          var btn = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Disconnect ' + (c.appName || c.clientId) + '? It loses access to your account.')) return;
            action(btn, function () { return api('DELETE', '/oauth-connections/' + enc(c.clientId)).then(function () { toast('Disconnected ' + (c.appName || c.clientId)); loadConnections(); }); });
          } }, 'Disconnect');
          connBody.appendChild(h('tr', null,
            h('td', null, c.appName || '(unnamed)', h('div', null, mono(c.clientId))),
            h('td', { class: 'mono muted' }, (c.scopes || []).join(' ')),
            h('td', null, ago(c.createdAt)),
            h('td', null, ago(c.lastUsedAt)),
            h('td', { class: 'actions' }, btn)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) emptyRow(connBody, 5, errMsg(e)); });
    }

    function openEdit(a) {
      var name = h('input', { value: a.name || '', required: true });
      var uris = h('textarea', { rows: 4, spellcheck: 'false', value: (a.redirectUris || []).join('\n') });
      var save = h('button', { class: 'primary', type: 'submit' }, 'Save');
      var form = h('form', { onsubmit: function (e) {
        e.preventDefault();
        var body = { name: name.value.trim() };
        var list = lines(uris.value);
        if (list.length) body.redirectUris = list;
        action(save, function () { return api('PUT', '/oauth-apps/' + enc(a.clientId), body).then(function () { toast('Saved ' + body.name); clear(editSlot); loadApps(); }); });
      } }, field('Name', name), field('Redirect URIs (one per line)', uris),
        h('div', { class: 'row' }, save, h('button', { type: 'button', onclick: function () { clear(editSlot); } }, 'Cancel')));
      replace(editSlot, h('div', { class: 'panel' }, h('h2', null, 'Edit ', mono(a.clientId)), form));
      name.focus();
    }

    var cName = h('input', { required: true, placeholder: 'My app' });
    var cUris = h('textarea', { rows: 3, spellcheck: 'false', placeholder: 'https://example.com/oauth/callback\nhttp://127.0.0.1/callback' });
    var cNoSecret = h('input', { type: 'checkbox' });
    var cBtn = h('button', { class: 'primary', type: 'submit' }, 'Create app');
    var createForm = h('form', { onsubmit: function (e) {
      e.preventDefault();
      var body = { name: cName.value.trim(), redirectUris: lines(cUris.value) };
      if (cNoSecret.checked) body.noSecret = true;
      action(cBtn, function () {
        return api('POST', '/oauth-apps', body).then(function (r) {
          var app = r.app || {};
          if (r.clientSecret) showSecret('Client secret for ' + (app.name || body.name), app.clientId, r.clientSecret);
          else replace(secretSlot, h('div', { class: 'panel' }, 'Created public app ', h('strong', null, app.name || body.name), ' with client ID ', mono(app.clientId), '.'));
          cName.value = ''; cUris.value = ''; cNoSecret.checked = false;
          loadApps();
        });
      });
    } }, field('Name', cName), field('Redirect URIs (one per line)', cUris),
      h('div', { class: 'field' }, h('label', { class: 'check' }, cNoSecret, 'Public client, no secret (native, CLI or single page apps using PKCE)')), cBtn);

    replace(root, h('h1', null, 'Apps'),
      h('p', { class: 'muted' }, 'OAuth apps let other services offer "Sign in with Ship".'),
      h('div', { class: 'panel' }, h('h2', null, 'New app'), createForm), secretSlot, editSlot,
      h('div', { class: 'panel' }, h('h2', null, 'Your apps'), h('div', { class: 'scroll-x' }, h('table', null, thead(['Name', 'Client ID', 'Redirect URIs', 'Created', '']), appsBody))),
      h('div', { class: 'panel' }, h('h2', null, 'Connected apps'), h('div', { class: 'scroll-x' }, h('table', null, thead(['App', 'Scopes', 'Connected', 'Last used', '']), connBody))));
    loadApps(); loadConnections();
  }

  // ---------- AI credentials ----------

  var KEY_KINDS = ['anthropic-api-key', 'openai-api-key', 'openrouter-api-key', 'deepseek-api-key', 'moonshot-api-key', 'mistral-api-key', 'xai-api-key', 'opencode-api-key'];
  var ACCOUNT_KINDS = ['claude-subscription', 'chatgpt-subscription', 'kimi-subscription', 'bedrock'];
  var ACCOUNT_HINT = {
    'claude-subscription': 'Paste the token printed by `claude setup-token`.',
    'chatgpt-subscription': 'Paste the contents of ~/.codex/auth.json.',
    'kimi-subscription': 'Paste the Kimi sign-in credentials.',
    bedrock: 'Paste AWS keys JSON, for example {"accessKeyId":"...","secretAccessKey":"...","region":"us-east-1"}.'
  };

  function viewAI(root, ctx) {
    var profilesBox = h('div');
    var proxyBox = h('div');
    var usageBox = h('div');
    var profiles = [];

    function loadProfiles() {
      return api('GET', '/credential-profiles').then(function (r) {
        if (!ctx.alive()) return;
        profiles = r.profiles || [];
        clear(copyFrom);
        copyFrom.appendChild(h('option', { value: '' }, '(empty)'));
        profiles.forEach(function (p) { copyFrom.appendChild(h('option', { value: p.id }, p.name)); });
        if (!profiles.length) { replace(profilesBox, h('div', { class: 'panel' }, h('p', { class: 'muted' }, 'No credential profiles.'))); return; }
        replace(profilesBox, profiles.map(profilePanel));
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(profilesBox, h('div', { class: 'panel' }, h('p', { class: 'err-text' }, errMsg(e)))); });
    }

    function profilePanel(p) {
      var pbase = '/credential-profiles/' + enc(p.id);
      function run(btn, method, path, body, msg) {
        return action(btn, function () { return api(method, pbase + path, body).then(function () { if (msg) toast(msg); loadProfiles(); }); });
      }
      var rename = h('button', { class: 'small', onclick: function () {
        var n = prompt('New name for profile ' + p.name, p.name);
        if (n == null || !n.trim() || n.trim() === p.name) return;
        run(rename, 'PUT', '', { name: n.trim() }, 'Renamed to ' + n.trim());
      } }, 'Rename');
      var makeDefault = h('button', { class: 'small', disabled: p.isDefault, onclick: function () { run(makeDefault, 'PUT', '', { isDefault: true }, p.name + ' is now the default'); } }, 'Make default');
      var del = h('button', { class: 'small danger', onclick: function () {
        if (!confirm('Delete credential profile ' + p.name + ' and every credential in it?')) return;
        action(del, function () { return api('DELETE', pbase).then(function () { toast('Deleted ' + p.name); loadProfiles(); }); });
      } }, 'Delete');

      // Accounts per kind.
      var accounts = p.accounts || {};
      var kinds = Object.keys(accounts).sort();
      var acctBody = h('tbody');
      kinds.forEach(function (kind) {
        (accounts[kind] || []).forEach(function (a) {
          var isKey = KEY_KINDS.indexOf(kind) >= 0;
          var activate = !isKey && !a.active ? h('button', { class: 'small', onclick: function () {
            run(activate, 'PUT', '/accounts/' + enc(kind) + '/' + enc(a.id) + '/active', {}, 'Switched ' + kind + ' to ' + a.label);
          } }, 'Use this') : null;
          var remove = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Remove ' + kind + ' ' + (a.label || a.id) + ' from ' + p.name + '?')) return;
            if (isKey) run(remove, 'DELETE', '/keys/' + enc(kind), undefined, 'Removed ' + kind);
            else run(remove, 'DELETE', '/accounts/' + enc(kind) + '/' + enc(a.id), undefined, 'Removed ' + kind + ' ' + a.label);
          } }, 'Remove');
          acctBody.appendChild(h('tr', null,
            h('td', { class: 'mono' }, kind),
            h('td', { class: 'mono' }, a.label || a.id),
            h('td', null, a.active ? badge('active', 'ok') : badge('inactive')),
            h('td', null, ago(a.addedAt)),
            h('td', { class: 'actions' }, activate, remove)));
        });
      });
      // Kinds reported connected without account entries still get a row so they can be removed.
      (p.connected || []).forEach(function (kind) {
        if (accounts[kind] && accounts[kind].length) return;
        var isKey = KEY_KINDS.indexOf(kind) >= 0;
        var remove = isKey ? h('button', { class: 'small danger', onclick: function () {
          if (confirm('Remove ' + kind + ' from ' + p.name + '?')) run(remove, 'DELETE', '/keys/' + enc(kind), undefined, 'Removed ' + kind);
        } }, 'Remove') : null;
        acctBody.appendChild(h('tr', null, h('td', { class: 'mono' }, kind), h('td', { class: 'muted' }, 'connected'), h('td', null, badge('active', 'ok')), h('td'), h('td', { class: 'actions' }, remove)));
      });
      if (!acctBody.firstChild) emptyRow(acctBody, 5, 'No credentials in this profile yet.');

      // Custom APIs.
      var customs = p.customApis || [];
      var customList = customs.length ? h('div', { class: 'row' }, customs.map(function (name) {
        var rm = h('button', { class: 'small danger', onclick: function () {
          if (confirm('Remove custom API ' + name + '?')) run(rm, 'DELETE', '/custom-apis/' + enc(name), undefined, 'Removed ' + name);
        } }, 'Remove');
        return h('span', { class: 'chip' }, mono(name), rm);
      })) : h('p', { class: 'muted' }, 'No custom APIs.');

      // Set API key.
      var keyKind = h('select', null, KEY_KINDS.map(function (k) { return h('option', { value: k }, k); }));
      var keyValue = h('input', { type: 'password', autocomplete: 'off', required: true, placeholder: 'sk-...', class: 'mono' });
      var keyBtn = h('button', { type: 'submit' }, 'Save key');
      var keyForm = h('form', { class: 'inline-form', onsubmit: function (e) {
        e.preventDefault();
        var kind = keyKind.value, value = keyValue.value.trim();
        keyValue.value = '';
        run(keyBtn, 'PUT', '/keys/' + enc(kind), { value: value }, 'Saved ' + kind);
      } }, field('API key', keyKind), field('Value', keyValue), keyBtn);

      // Add sign-in account.
      var acctKind = h('select', null, ACCOUNT_KINDS.map(function (k) { return h('option', { value: k }, k); }));
      var acctHint = h('div', { class: 'muted' }, ACCOUNT_HINT[ACCOUNT_KINDS[0]]);
      acctKind.addEventListener('change', function () { acctHint.textContent = ACCOUNT_HINT[acctKind.value] || ''; });
      var acctValue = h('textarea', { rows: 3, required: true, spellcheck: 'false', autocomplete: 'off', class: 'masked' });
      var acctBtn = h('button', { type: 'submit' }, 'Add account');
      var acctForm = h('form', { onsubmit: function (e) {
        e.preventDefault();
        var kind = acctKind.value, value = acctValue.value.trim();
        acctValue.value = '';
        run(acctBtn, 'POST', '/accounts/' + enc(kind), { value: value }, 'Added ' + kind + ' account');
      } }, h('div', { class: 'inline-form' }, field('Sign-in account', acctKind), acctBtn), h('div', { class: 'field', style: 'margin-top:8px' }, acctValue, acctHint));

      // Custom API.
      var cName = h('input', { required: true, placeholder: 'MY_LLM', pattern: '[A-Za-z0-9_]+', title: 'A-Z, 0-9 and _', class: 'mono', style: 'width:130px' });
      var cKey = h('input', { type: 'password', autocomplete: 'off', required: true, class: 'mono', style: 'width:180px' });
      var cBase = h('input', { type: 'url', placeholder: 'https://llm.example.com/v1', style: 'min-width:220px' });
      var cBtn = h('button', { type: 'submit' }, 'Save custom API');
      var customForm = h('form', { class: 'inline-form', onsubmit: function (e) {
        e.preventDefault();
        var name = cName.value.trim().toUpperCase();
        var body = { value: cKey.value.trim() };
        if (cBase.value.trim()) body.baseUrl = cBase.value.trim();
        cKey.value = '';
        run(cBtn, 'PUT', '/custom-apis/' + enc(name), body, 'Saved ' + name).then(function () { cName.value = ''; cBase.value = ''; });
      } }, field('Name', cName), field('Key', cKey), field('Base URL', cBase), cBtn);

      return h('div', { class: 'panel' },
        h('div', { class: 'row between' },
          h('div', { class: 'row' }, h('h2', { style: 'margin:0' }, p.name || p.id), p.isDefault ? badge('default', 'ok') : null, mono(p.id)),
          h('div', { class: 'row' }, rename, makeDefault, del)),
        h('div', { class: 'row', style: 'margin:10px 0' }, h('span', { class: 'muted' }, 'Connected:'),
          (p.connected || []).length ? p.connected.map(function (k) { return badge(k, 'ok'); }) : h('span', { class: 'muted' }, 'nothing')),
        h('div', { class: 'scroll-x' }, h('table', null, thead(['Kind', 'Account', 'Status', 'Added', '']), acctBody)),
        h('div', { class: 'grid2', style: 'margin-top:14px' },
          h('div', null, keyForm, h('div', { style: 'height:12px' }), customForm),
          h('div', null, acctForm)),
        h('h2', { style: 'margin-top:12px' }, 'Custom APIs'), customList);
    }

    var newName = h('input', { required: true, placeholder: 'work' });
    var copyFrom = h('select', null, h('option', { value: '' }, '(empty)'));
    var newBtn = h('button', { class: 'primary', type: 'submit' }, 'Create profile');
    var newForm = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { name: newName.value.trim() };
      if (copyFrom.value) body.copyFrom = copyFrom.value;
      action(newBtn, function () { return api('POST', '/credential-profiles', body).then(function () { toast('Created ' + body.name); newName.value = ''; loadProfiles(); }); });
    } }, field('Name', newName), field('Copy credentials from', copyFrom), newBtn);

    function loadProxy() {
      return api('GET', '/ai-proxy').then(renderProxy).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(proxyBox, h('p', { class: 'err-text' }, errMsg(e))); });
    }
    function renderProxy(r) {
      if (!ctx.alive()) return;
      var box = h('input', { type: 'checkbox', checked: !!r.enabled });
      box.addEventListener('change', function () {
        box.disabled = true;
        api('PUT', '/ai-proxy', { enabled: box.checked }).then(function (x) { toast('AI proxy ' + (x.enabled ? 'enabled' : 'disabled')); renderProxy(x); })
          .catch(function (e) { toast(errMsg(e), true); box.checked = !box.checked; box.disabled = false; });
      });
      replace(proxyBox,
        h('label', { class: 'check' }, box, 'Route sandbox AI traffic through the Ship proxy'),
        h('p', { class: 'muted' }, 'Sandboxes then get short lived proxy tokens instead of your real keys, and usage is recorded below.'),
        h('dl', { class: 'kv' }, h('dt', null, 'Proxy URL'), h('dd', null, mono(r.proxyUrl || '')),
          r.enabledAt ? [h('dt', null, 'Enabled'), h('dd', null, fmtTime(r.enabledAt))] : null));
    }

    function loadUsage() {
      var since = new Date(Date.now() - 30 * 86400000).toISOString().replace(/\.\d+Z$/, 'Z');
      return api('GET', '/ai-usage' + qs({ since: since })).then(function (r) {
        if (!ctx.alive()) return;
        var t = r.totals || {};
        var rows = (r.usage || []).slice().sort(function (a, b) { return a.day < b.day ? 1 : a.day > b.day ? -1 : 0; });
        var sbs = r.sandboxes || [];
        replace(usageBox,
          h('div', { class: 'tiles' }, tile('Requests', num(t.requests || 0)), tile('Errors', num(t.errors || 0)),
            tile('Input tokens', num(t.inputTokens || 0)), tile('Output tokens', num(t.outputTokens || 0)),
            tile('Cache read', num(t.cacheReadTokens || 0)), tile('Cache write', num(t.cacheWriteTokens || 0))),
          h('div', { class: 'scroll-x', style: 'margin-top:12px' }, h('table', null,
            thead(['Day', 'Credential', 'Model', 'Requests', 'Errors', 'Input', 'Output', 'Cache read', 'Cache write']),
            h('tbody', null, rows.length ? rows.map(function (u) {
              return h('tr', null, h('td', { class: 'mono' }, u.day), h('td', { class: 'mono' }, u.credential), h('td', { class: 'mono' }, u.model),
                [u.requests, u.errors, u.inputTokens, u.outputTokens, u.cacheReadTokens, u.cacheWriteTokens].map(function (n) { return h('td', { class: 'mono' }, num(n || 0)); }));
            }) : h('tr', null, h('td', { colspan: 9, class: 'empty' }, 'No proxied AI requests in the last 30 days.'))))),
          sbs.length ? h('div', { class: 'scroll-x', style: 'margin-top:12px' }, h('h2', null, 'By sandbox'), h('table', null,
            thead(['Sandbox', 'Access', 'Requests', 'Input', 'Output']),
            h('tbody', null, sbs.map(function (s) {
              var st = s.totals || {};
              return h('tr', null, h('td', null, link('/sandboxes/' + enc(s.sandboxId), s.sandboxId, 'mono')),
                h('td', null, s.blocked ? badge('blocked', 'err') : badge('allowed', 'ok'), s.proxied ? [' ', badge('proxied', 'info')] : null),
                h('td', { class: 'mono' }, num(st.requests || 0)), h('td', { class: 'mono' }, num(st.inputTokens || 0)), h('td', { class: 'mono' }, num(st.outputTokens || 0)));
            })))) : null);
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(usageBox, h('p', { class: 'err-text' }, errMsg(e))); });
    }

    replace(root, h('h1', null, 'AI credentials'),
      h('p', { class: 'muted' }, 'Keys and sign-in accounts used by the agents in your sandboxes. Secret values are never shown after you save them.'),
      h('div', { class: 'panel' }, h('h2', null, 'New profile'), newForm),
      profilesBox,
      h('div', { class: 'panel' }, h('h2', null, 'AI proxy'), proxyBox),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Usage, last 30 days'), h('button', { class: 'small', onclick: loadUsage }, 'Refresh')), usageBox));
    loadProfiles(); loadProxy(); loadUsage();
  }

  // ---------- Agent chat panel (sandbox page) ----------

  var AGENT_EVENTS = { 'prompt.queued': 1, 'turn.started': 1, message: 1, 'message.delta': 1, reasoning: 1, 'tool.call': 1, 'tool.result': 1,
    'steer.accepted': 1, 'turn.completed': 1, 'turn.failed': 1, 'turn.interrupted': 1 };

  function pretty(v) {
    if (v == null) return '';
    if (typeof v === 'string') return v;
    try { return JSON.stringify(v, null, 2); } catch (e) { return String(v); }
  }

  function fold(summary, body, cls) {
    return h('details', { class: 'fold ' + (cls || '') }, h('summary', null, summary), h('pre', null, body));
  }

  // agentPanel builds the chat UI for sandbox id. Returns {el, onEvent, cleanup}; onEvent is fed
  // from the page's events stream.
  function agentPanel(id, ctx) {
    var base = '/sandboxes/' + enc(id);
    var models = [], providers = [];
    var events = []; // agent events, oldest first
    var MAX_EVENTS = 2000;
    var selected = null; // conversation id, null shows every conversation
    var streams = {}; // task id -> assistant bubble being streamed
    var picked = false; // the current conversation was selected once on load

    var provider = h('select');
    var model = h('select');
    var effort = h('select');
    var hint = h('div', { class: 'hint', hidden: true });
    var newConv = h('input', { type: 'checkbox' });
    var promptBox = h('textarea', { rows: 3, placeholder: 'Ask the agent to do something in this sandbox', spellcheck: 'true' });
    var err = h('div', { class: 'err-text' });
    var sendBtn = h('button', { class: 'primary', type: 'submit' }, 'Send');
    var steerBtn = h('button', { type: 'button', title: 'Send this text to the running turn' }, 'Steer');
    var stopBtn = h('button', { type: 'button', class: 'danger' }, 'Interrupt');
    var convList = h('div', { class: 'conv-list' });
    var convTitle = h('span', { class: 'muted' });
    var transcript = h('div', { class: 'transcript' });

    function fillModels() {
      var pid = provider.value;
      var list = models.filter(function (m) { return m.provider === pid; });
      replace(model, h('option', { value: '' }, '(default)'), list.map(function (m) { return h('option', { value: m.id, selected: !!m.default }, (m.label || m.id) + (m.default ? ' (default)' : '')); }));
      fillEfforts();
      var p = providers.filter(function (x) { return x.id === pid; })[0];
      if (p && !p.configured) {
        replace(hint, (p.label || p.id) + ' has no credential yet. Add one of ', mono((p.credentials || []).join(', ')), ' on the ', link('/ai', 'AI credentials'), ' page.');
        hint.hidden = false;
      } else hint.hidden = true;
    }
    function fillEfforts() {
      var m = models.filter(function (x) { return x.provider === provider.value && (model.value ? x.id === model.value : x.default); })[0];
      replace(effort, h('option', { value: '' }, '(default)'), ((m && m.reasoningEfforts) || []).map(function (e) { return h('option', { value: e }, e); }));
    }
    provider.addEventListener('change', fillModels);
    model.addEventListener('change', fillEfforts);

    api('GET', '/provider-models').then(function (r) {
      if (!ctx.alive()) return;
      providers = r.providers || [];
      models = r.models || [];
      var first = providers.filter(function (p) { return p.configured; })[0] || providers[0];
      replace(provider, providers.map(function (p) {
        return h('option', { value: p.id, selected: first && p.id === first.id }, (p.label || p.id) + (p.configured ? '' : ' (not configured)'));
      }));
      fillModels();
    }).catch(function (e) {
      if (!ctx.alive() || e.status === 401) return;
      replace(hint, e.status === 501 ? 'Agents are not available on this server. ' : 'Cannot load models: ' + errMsg(e) + '. ',
        'Check the ', link('/ai', 'AI credentials'), ' page.');
      hint.hidden = false;
    });

    function loadConversations() {
      return api('GET', base + '/conversations').then(function (r) {
        if (!ctx.alive()) return;
        var list = r.conversations || [];
        if (selected === null && list.length && !picked) {
          var cur = list.filter(function (c) { return c.current; })[0] || list[0];
          picked = true;
          select(cur.id);
        }
        clear(convList);
        convList.appendChild(h('button', { type: 'button', class: 'conv' + (selected === null ? ' active' : ''), onclick: function () { select(null); } },
          h('div', null, 'All conversations')));
        list.forEach(function (c) {
          convList.appendChild(h('button', { type: 'button', class: 'conv' + (selected === c.id ? ' active' : ''), onclick: function () { select(c.id); } },
            h('div', { class: 'conv-preview' }, c.lastPromptPreview || c.id),
            h('div', { class: 'row muted' }, c.running ? badge('running', 'info') : null, c.current ? badge('current') : null,
              (c.lastHarness || '') + (c.lastModel ? ' ' + c.lastModel : ''), ', ', String(c.prompts || 0) + ' prompt' + (c.prompts === 1 ? '' : 's'), ', ', ago(c.lastPromptAt || c.createdAt))));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401 && e.status !== 404) replace(convList, h('p', { class: 'err-text' }, errMsg(e))); });
    }

    function select(conv) {
      selected = conv;
      newConv.checked = false;
      convTitle.textContent = conv ? conv : 'all conversations';
      var btns = convList.querySelectorAll('.conv');
      for (var i = 0; i < btns.length; i++) btns[i].classList.remove('active');
      rebuild();
      loadConversations();
    }

    function matches(ev) { return selected === null || ev.conversationId === selected; }

    function rebuild() {
      clear(transcript);
      streams = {};
      events.forEach(function (ev) { if (matches(ev)) draw(ev); });
      if (!transcript.firstChild) transcript.appendChild(h('div', { class: 'muted empty' }, 'No agent activity yet. Send a prompt below.'));
      transcript.scrollTop = transcript.scrollHeight;
    }

    function time(ev) { return ev.timestamp ? new Date(ev.timestamp).toLocaleTimeString() : ''; }
    function line(ev, cls, content) { return h('div', { class: 'tline ' + (cls || '') }, h('span', { class: 't' }, time(ev)), content); }

    // draw renders one event into the transcript.
    function draw(ev) {
      var d = ev.data || {};
      var task = ev.taskId || '';
      var empty = transcript.querySelector('.empty');
      if (empty) empty.remove();
      var el = null;
      switch (ev.type) {
        case 'prompt.queued':
          el = h('div', { class: 'bubble user' }, h('div', { class: 'who' }, 'you', d.provider ? ', ' + d.provider + (d.model ? ' ' + d.model : '') : '', ' ', h('span', { class: 't' }, time(ev))), d.prompt || '');
          break;
        case 'steer.accepted':
          el = h('div', { class: 'bubble user steer' }, h('div', { class: 'who' }, 'you (steer' + (d.mode ? ', ' + d.mode : '') + ') ', h('span', { class: 't' }, time(ev))), d.message || '');
          break;
        case 'turn.started':
          el = line(ev, 'muted', 'turn started' + (d.provider ? ' (' + d.provider + (d.model ? ' ' + d.model : '') + ')' : ''));
          break;
        case 'message.delta':
          var s = streams[task];
          if (s) { s.body.textContent += d.text || ''; stick(); return; }
          var body = h('div', { class: 'body' }, d.text || '');
          el = h('div', { class: 'bubble assistant streaming' }, h('div', { class: 'who' }, 'agent ', h('span', { class: 't' }, time(ev))), body);
          streams[task] = { el: el, body: body };
          break;
        case 'message':
          var st = streams[task];
          if (st) { st.body.textContent = d.text || st.body.textContent; st.el.classList.remove('streaming'); delete streams[task]; stick(); return; }
          el = h('div', { class: 'bubble assistant' }, h('div', { class: 'who' }, 'agent ', h('span', { class: 't' }, time(ev))), h('div', { class: 'body' }, d.text || ''));
          break;
        case 'reasoning':
          endStream(task);
          el = fold('reasoning', d.text || pretty(d), 'muted');
          break;
        case 'tool.call':
          endStream(task);
          el = fold(['tool ', h('strong', null, d.name || 'call')], pretty(d.input));
          break;
        case 'tool.result':
          endStream(task);
          el = fold(['result', d.name ? ' of ' + d.name : '', d.isError ? h('span', { class: 'err-text' }, ' (error)') : ''], pretty(d.output != null ? d.output : d), d.isError ? 'bad' : '');
          break;
        case 'turn.completed':
          endStream(task);
          var u = d.usage || {};
          var bits = ['turn completed'];
          if (d.usage) bits.push(num(u.inputTokens || 0) + ' in, ' + num(u.outputTokens || 0) + ' out' + (u.cacheReadTokens ? ', ' + num(u.cacheReadTokens) + ' cached' : '') + ' tokens');
          if (u.costUsd) bits.push(usd(u.costUsd));
          el = line(ev, 'ok', bits.join(', '));
          break;
        case 'turn.failed':
          endStream(task);
          el = line(ev, 'bad', 'turn failed: ' + (d.error || 'unknown error'));
          break;
        case 'turn.interrupted':
          endStream(task);
          el = line(ev, 'warn', 'turn interrupted');
          break;
        default: return;
      }
      transcript.appendChild(el);
      stick();
    }
    function endStream(task) { var s = streams[task]; if (s) { s.el.classList.remove('streaming'); delete streams[task]; } }
    function stick() {
      if (transcript.scrollTop + transcript.clientHeight >= transcript.scrollHeight - 80) transcript.scrollTop = transcript.scrollHeight;
    }

    var convTimer = null;
    function onEvent(ev) {
      if (!AGENT_EVENTS[ev.type]) return;
      events.push(ev);
      if (events.length > MAX_EVENTS) events.splice(0, events.length - MAX_EVENTS);
      if (matches(ev)) draw(ev);
      if (/^(prompt\.queued|turn\.)/.test(ev.type)) { clearTimeout(convTimer); convTimer = setTimeout(loadConversations, 400); }
    }

    var form = h('form', { onsubmit: function (e) {
      e.preventDefault();
      var text = promptBox.value;
      if (!text.trim()) return;
      err.textContent = '';
      var body = { provider: provider.value, prompt: text };
      if (!body.provider) delete body.provider;
      if (model.value) body.model = model.value;
      if (effort.value) body.reasoningEffort = effort.value;
      if (newConv.checked) body.new = true;
      else if (selected) body.conversationId = selected;
      action(sendBtn, function () {
        return api('POST', base + '/prompt', body).then(function (r) {
          promptBox.value = '';
          if (r.conversationId && r.conversationId !== selected) select(r.conversationId); else loadConversations();
        }).catch(function (e) { err.textContent = errMsg(e); });
      });
    } });
    promptBox.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); form.requestSubmit ? form.requestSubmit() : sendBtn.click(); }
    });
    steerBtn.addEventListener('click', function () {
      var text = promptBox.value;
      if (!text.trim()) { err.textContent = 'Type the steering message in the prompt box first.'; return; }
      err.textContent = '';
      var body = { message: text };
      if (selected) body.conversation = selected;
      action(steerBtn, function () {
        return api('POST', base + '/steer', body).then(function () { promptBox.value = ''; }).catch(function (e) { err.textContent = errMsg(e); });
      });
    });
    stopBtn.addEventListener('click', function () {
      err.textContent = '';
      action(stopBtn, function () {
        return api('POST', base + '/interrupt' + qs({ conversation: selected }), {}).then(function () { toast('Interrupted'); loadConversations(); })
          .catch(function (e) { err.textContent = errMsg(e); });
      });
    });

    append(form, [
      h('div', { class: 'inline-form' }, field('Provider', provider), field('Model', model), field('Reasoning', effort),
        h('label', { class: 'check', title: 'Start a fresh conversation instead of continuing the selected one' }, newConv, 'New conversation')),
      hint,
      h('div', { style: 'margin-top:10px' }, promptBox),
      err,
      h('div', { class: 'row', style: 'margin-top:8px' }, sendBtn, steerBtn, stopBtn, h('span', { class: 'muted' }, 'Ctrl or Cmd + Enter sends'))]);

    var el = h('div', { class: 'panel' },
      h('div', { class: 'row between' }, h('h2', null, 'Agent'), convTitle),
      h('div', { class: 'chat' },
        h('div', null, h('label', null, 'Conversations'), convList),
        h('div', { class: 'chat-main' }, transcript, form)));

    rebuild();
    loadConversations();
    return { el: el, onEvent: onEvent, cleanup: function () { clearTimeout(convTimer); } };
  }

  // ---------- Playground ----------
  //
  // Create a sandbox, use it right here (desktop stream or terminal), then hand it to an
  // agent: "Create API key" fills a key into a prompt to paste into any coding agent.

  var DOT = { ready: 'ok', idle: 'ok', running: 'ok', creating: 'warn', starting: 'warn', resuming: 'warn', stopping: 'warn', archived: '', error: 'err' };
  function dot(state) { return h('span', { class: 'dot ' + (DOT[state] || ''), title: state || '' }); }
  function copyText(btn, text) {
    if (!navigator.clipboard) return;
    navigator.clipboard.writeText(text).then(function () {
      var old = btn.textContent; btn.textContent = 'Copied';
      setTimeout(function () { btn.textContent = old; }, 1500);
    });
  }

  function agentPrompt(key) {
    var base = location.origin;
    return 'Use ship sandboxes: full Ubuntu VMs with root, Docker and SSH that you can create, stop, resume and fork.\n' +
      'API: ' + base + '/api/v1 (docs: ' + base + '/llms.txt)\n' +
      'Key: export SHIP_API_KEY=' + (key || '<paste your API key here>') + '\n' +
      'Create one:  curl -s -X POST "' + base + '/api/v1/sandboxes?wait=1" -H "Authorization: Bearer $SHIP_API_KEY"\n' +
      'Run a command:  curl -s ' + base + '/api/v1/sandboxes/<id>/commands -H "Authorization: Bearer $SHIP_API_KEY" \\\n' +
      '  -H "Content-Type: application/json" -d \'{"command":"uname -a"}\'\n' +
      'Or install the ship CLI (export SHIP_API_URL=' + base + ') and use `ship new`, `ship exec <id> -- <cmd>`, `ship fork <id>`.\n' +
      'Desktop: I watch the sandbox desktop live. Start GUI apps detached on it, for example\n' +
      '  DISPLAY=:1 setsid -f google-chrome --no-first-run https://example.com   (also xfce4-terminal)\n' +
      'Delete one when done:  curl -s -X DELETE ' + base + '/api/v1/sandboxes/<id> -H "Authorization: Bearer $SHIP_API_KEY" -H "X-Ship-Confirm-Delete: <id>"';
  }

  // activityPanel shows what happens in one sandbox, live: commands run through the API
  // (by an agent with a key, or by you) with their output while they run, and lifecycle events.
  function activityPanel(ctx) {
    var list = h('div', { class: 'act-list' });
    var statusEl = h('span', { class: 'muted', 'data-short': '1' });
    var empty = h('p', { class: 'muted act-empty' }, 'Commands your agent runs in this sandbox show up here, with their output, as they happen.');
    var el = h('aside', { class: 'activity' }, h('div', { class: 'act-head' }, h('strong', null, 'Activity'), statusEl), list);
    var sink = h('div');
    var stop = null, sid = null, pending = [], timer = null, busy = false;

    function stick() { list.scrollTop = list.scrollHeight; }
    function time(ts) { return ts ? new Date(ts).toLocaleTimeString() : ''; }
    function entry(d, ts) {
      if (empty.parentNode) empty.parentNode.removeChild(empty);
      var st = h('span', { class: 'act-st running' }, 'running');
      var out = h('pre', { class: 'act-out', hidden: true });
      var e = { cmd: d.command || '', id: d.commandId || '', off: { stdout: 0, stderr: 0 }, out: out, st: st, misses: 0, text: '' };
      e.el = h('div', { class: 'act' },
        h('div', { class: 'act-meta' }, h('span', null, d.by || ''), h('span', { class: 't' }, time(ts)), st),
        h('div', { class: 'act-cmd' }, '$ ' + e.cmd), out);
      list.appendChild(e.el);
      stick();
      return e;
    }
    function write(e, text, isErr) {
      if (!text) return;
      e.out.hidden = false;
      var atEnd = e.out.scrollTop + e.out.clientHeight >= e.out.scrollHeight - 8;
      e.out.appendChild(isErr ? h('span', { class: 'err-text' }, text) : document.createTextNode(text));
      if (atEnd) e.out.scrollTop = e.out.scrollHeight;
      stick();
    }
    function finish(e, d) {
      if (!e.off.stdout && !e.off.stderr) { write(e, d.stdoutTail || '', false); write(e, d.stderrTail || '', true); }
      var code = d.exitCode;
      var ok = code === 0 && !d.timedOut;
      e.st.className = 'act-st ' + (ok ? 'ok' : 'err');
      e.st.textContent = d.timedOut ? 'timed out' : code == null ? 'done' : 'exit ' + code + (d.durationMs != null ? ' · ' + (d.durationMs / 1000).toFixed(2) + ' s' : '');
    }
    function line(text, ts) {
      if (empty.parentNode) empty.parentNode.removeChild(empty);
      list.appendChild(h('div', { class: 'act-line muted' }, h('span', { class: 't' }, time(ts)), ' ', text));
      stick();
    }
    function onEvent(ev) {
      var d = ev.data || {};
      if (ev.type === 'command.started') { pending.push(entry(d, ev.timestamp)); poll(); return; }
      if (ev.type === 'command.finished') {
        var i = -1;
        for (var k = 0; k < pending.length; k++) {
          if (pending[k].cmd === d.command && (!pending[k].id || !d.commandId || pending[k].id === d.commandId)) { i = k; break; }
        }
        var e = i >= 0 ? pending.splice(i, 1)[0] : entry(d, ev.timestamp);
        if (e.id || d.commandId) { e.id = e.id || d.commandId; fetchLogs(e).then(function () { finish(e, d); }); } else finish(e, d);
        return;
      }
      var names = { 'sandbox.ready': 'sandbox ready', 'sandbox.archived': 'stopped', 'sandbox.resumed': 'resumed', 'sandbox.forked': 'forked', 'sandbox.error': 'error' };
      if (names[ev.type]) line(names[ev.type], ev.timestamp);
    }
    function fetchLogs(e) {
      var base = '/sandboxes/' + enc(sid) + '/command-history/' + enc(e.id) + '/logs';
      return Promise.all(['stdout', 'stderr'].map(function (stream) {
        return api('GET', base + qs({ stream: stream, offset: e.off[stream], limit: 65536 })).then(function (l) {
          if (l.data) write(e, l.data, stream === 'stderr');
          if (typeof l.nextOffset === 'number') e.off[stream] = l.nextOffset;
        }).catch(function () { /* not there yet */ });
      }));
    }
    function tick() {
      if (busy) return;
      if (!pending.length || !sid) { clearInterval(timer); timer = null; return; }
      busy = true;
      api('GET', '/sandboxes/' + enc(sid) + '/command-history' + qs({ limit: 20 })).then(function (r) {
        var recs = r.commands || [];
        var work = [];
        pending.slice().forEach(function (e) {
          var rec = null;
          for (var k = 0; k < recs.length; k++) {
            var x = recs[k];
            if (e.id ? x.commandId === e.id : (x.command === e.cmd && x.status === 'running' && !pending.some(function (o) { return o.id === x.commandId; }))) { rec = x; break; }
          }
          if (!rec) { if (++e.misses > 15) { pending.splice(pending.indexOf(e), 1); finish(e, {}); } return; }
          e.id = rec.commandId;
          work.push(fetchLogs(e).then(function () {
            if (rec.status !== 'running' && pending.indexOf(e) >= 0 && rec.mode === 'detached') {
              pending.splice(pending.indexOf(e), 1);
              finish(e, { exitCode: rec.exitCode });
            }
          }));
        });
        return Promise.all(work);
      }).catch(function () { /* retry next tick */ }).then(function () { busy = false; });
    }
    function poll() { if (!timer) timer = setInterval(tick, 700); }
    function detach() {
      if (stop) stop();
      stop = null;
      clearInterval(timer); timer = null; pending = [];
    }
    function attach(id) {
      detach();
      sid = id;
      replace(list, empty);
      stop = followEvents('/sandboxes/' + enc(id) + '/events' + qs({ follow: 1 }), ctx, sink, statusEl, function (ev) {
        while (sink.childNodes.length > 50) sink.removeChild(sink.firstChild);
        onEvent(ev);
      });
    }
    return { el: el, attach: attach, detach: detach };
  }

  function viewPlay(root, ctx) {
    var cleanups = [];
    var sandboxes = [];
    var current = null;
    var mode = 'desktop';
    var session = null; // open terminal
    var creating = false;

    var status = h('span', { class: 'muted' });
    var createBtn = h('button', { class: 'primary big', type: 'button', onclick: create }, 'Create sandbox');
    var chips = h('div', { class: 'chips' });
    var viewer = h('div');
    var act = activityPanel(ctx);
    var known = null, mine = {};
    var follow = h('input', { type: 'checkbox', checked: true });

    function cur() { return sandboxes.filter(function (s) { return s.id === current; })[0] || null; }

    function load() {
      return api('GET', '/sandboxes').then(function (r) {
        if (!ctx.alive()) return;
        sandboxes = (r.sandboxes || []).filter(function (s) { return !s.deleted && s.state !== 'deleted'; });
        if (known && follow.checked) {
          // A sandbox that appeared without this page creating it: most likely your agent's.
          var fresh = sandboxes.filter(function (s) { return !known[s.id] && !mine[s.id]; });
          if (fresh.length) select(fresh[0].id);
        }
        known = {};
        sandboxes.forEach(function (s) { known[s.id] = true; });
        if (current && !cur()) { current = null; closeSession(); act.detach(); }
        if (!current) {
          var live = sandboxes.filter(function (s) { return isLive(s.state); })[0];
          if (live) select(live.id); else drawViewer();
        }
        drawChips();
        drawHead();
        var c = cur();
        if (c && isLive(c.state) !== shownLive) show(); // became ready, or stopped elsewhere
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) status.textContent = errMsg(e); });
    }

    function drawChips() {
      replace(chips, sandboxes.map(function (s) {
        return h('button', { type: 'button', class: 'chip-sb' + (s.id === current ? ' active' : ''), onclick: function () { select(s.id); } },
          dot(s.state), s.name || s.id);
      }));
    }

    function create() {
      if (creating) return;
      creating = true; createBtn.disabled = true;
      var t0 = Date.now();
      status.textContent = 'Creating...';
      api('POST', '/sandboxes?wait=1', {}).then(function (r) {
        var s = r.sandbox || r;
        mine[s.id] = true;
        status.textContent = 'Ready in ' + ((Date.now() - t0) / 1000).toFixed(2) + ' s';
        sandboxes.unshift(s);
        select(s.id);
        load();
      }).catch(function (e) { status.textContent = 'Create failed: ' + errMsg(e); })
        .then(function () { creating = false; createBtn.disabled = false; });
    }

    function closeSession() { if (session) { try { session.close(); } catch (e) { /* ignore */ } session = null; } }

    function select(id) {
      if (id === current) return;
      current = id;
      closeSession();
      drawChips();
      drawViewer();
    }

    var head = h('div', { class: 'viewer-head' });
    var body = h('div', { class: 'viewer-body' });

    function tabBtn(name, label) {
      return h('button', { type: 'button', class: mode === name ? 'on' : '', onclick: function () { if (mode !== name) { mode = name; drawHead(true); show(); } } }, label);
    }

    function lifecycle(what) {
      var id = current;
      var p = what === 'delete' ? api('DELETE', '/sandboxes/' + enc(id), undefined, { headers: { 'X-Ship-Confirm-Delete': id } }) : api('POST', '/sandboxes/' + enc(id) + '/' + what + (what === 'resume' ? '?wait=1' : ''), {});
      status.textContent = what === 'delete' ? 'Deleting...' : what === 'stop' ? 'Stopping...' : 'Resuming...';
      if (what !== 'resume') closeSession();
      return p.then(function () {
        status.textContent = '';
        if (what === 'delete') { current = null; sandboxes = sandboxes.filter(function (s) { return s.id !== id; }); drawChips(); drawViewer(); }
        return load().then(function () { if (what === 'resume' && current === id) show(); });
      }).catch(function (e) { status.textContent = errMsg(e); });
    }

    var headKey = '';
    function drawHead(force) {
      var s = cur();
      if (!s) return;
      var key = s.id + '|' + s.state + '|' + (s.name || '');
      if (!force && key === headKey && head.firstChild) return; // unchanged: keep buttons stable under the pointer
      headKey = key;
      var live = isLive(s.state);
      var del = h('button', { type: 'button', class: 'small danger', onclick: function () {
        if (del.textContent !== 'Sure?') { del.textContent = 'Sure?'; setTimeout(function () { del.textContent = 'Delete'; }, 3000); return; }
        lifecycle('delete');
      } }, 'Delete');
      replace(head, dot(s.state), h('span', { class: 'name' }, s.name || s.id), h('span', { class: 'muted' }, s.state),
        h('span', { class: 'spacer' }),
        h('div', { class: 'tabs' }, tabBtn('desktop', 'Desktop'), tabBtn('terminal', 'Terminal')),
        live ? h('button', { type: 'button', class: 'small', onclick: function () { lifecycle('stop'); } }, 'Stop')
          : s.state === 'archived' ? h('button', { type: 'button', class: 'small', onclick: function () { lifecycle('resume'); } }, 'Resume') : null,
        live ? shareBtn(s.id) : null,
        link('/logs/' + enc(s.id), 'Logs', 'btn small'),
        del);
    }

    // Share: a view-only link to the live desktop that anyone with the link can watch.
    function shareBtn(id) {
      var b = h('button', { type: 'button', class: 'small', title: 'Copy a view-only link to the live desktop' }, 'Share stream');
      b.addEventListener('click', function () {
        action(b, function () {
          return api('POST', '/sandboxes/' + enc(id) + '/desktop', { viewOnly: true, publicAccess: true }).then(function (r) {
            var u = safeURL(r.desktopUrl);
            if (!u) { toast(r.message || 'The desktop is still starting, try again in a few seconds.', true); return; }
            if (navigator.clipboard) navigator.clipboard.writeText(u).then(function () { toast('View-only link copied. Anyone with it can watch.'); });
            status.replaceChildren ? status.replaceChildren('Watch link: ', extLink(u, u.length > 60 ? u.slice(0, 60) + '...' : u)) : (status.textContent = u);
          });
        });
      });
      return b;
    }

    function msg(text) { replace(body, h('div', { class: 'msg' }, text)); }

    var desktopTry = 0;
    var shownLive = false; // whether the viewer shows a live machine (else a waiting message)
    function show() {
      closeSession();
      var s = cur();
      if (!s) return;
      shownLive = isLive(s.state);
      if (!isLive(s.state)) {
        msg(s.state === 'archived' ? 'Stopped. Resume it to use it.'
          : s.state === 'error' ? 'Could not start: ' + (s.error || 'unknown error') + (/capacity/.test(s.error || '') ? '. The server is full: stop or delete a sandbox, then create a new one.' : '')
          : 'Starting...');
        return;
      }
      var id = s.id;
      if (mode === 'terminal') {
        var wrap = h('div', { class: 'term-wrap' });
        replace(body, wrap);
        session = openTerminal(wrap, id, function () { session = null; });
        return;
      }
      msg('Starting the desktop...');
      desktopTry = 0;
      (function attempt() {
        api('POST', '/sandboxes/' + enc(id) + '/desktop', {}).then(function (r) {
          if (!ctx.alive() || current !== id || mode !== 'desktop') return;
          var u = safeURL(r.desktopUrl);
          if (!u || (r.provisioning && desktopTry < 30)) {
            if (++desktopTry > 30) { msg(r.message || 'The desktop did not start. Use the terminal.'); return; }
            setTimeout(attempt, 2000);
            return;
          }
          replace(body, h('iframe', { src: u, title: 'Desktop of ' + id, allow: 'clipboard-read; clipboard-write; fullscreen; autoplay; keyboard-map; pointer-lock', allowfullscreen: 'true', referrerpolicy: 'no-referrer' }));
        }).catch(function (e) { if (ctx.alive() && current === id) msg(errMsg(e) + '. Use the terminal.'); });
      })();
    }

    function drawViewer() {
      var s = cur();
      if (!s) { replace(viewer, null); act.detach(); return; }
      drawHead(true);
      replace(viewer, h('div', { class: 'viewer' }, head, h('div', { class: 'viewer-split' }, body, act.el)));
      act.attach(s.id);
      show();
    }

    // Agent access: a key and a prompt.
    var promptPre = h('pre', null, agentPrompt(''));
    var keyNote = h('span', { class: 'muted' }, 'No key in the prompt yet.');
    var copyBtn = h('button', { type: 'button', class: 'small primary', onclick: function () { copyText(copyBtn, promptPre.textContent); } }, 'Copy prompt');
    var keyBtn = h('button', { type: 'button', onclick: function () {
      action(keyBtn, function () {
        var name = 'agent ' + new Date().toISOString().slice(0, 16).replace('T', ' ');
        return api('POST', '/api-keys/scoped', { name: name, preset: 'ci' }).then(function (r) {
          promptPre.textContent = agentPrompt(r.secret);
          keyNote.textContent = 'Key "' + name + '" is in the prompt. It is shown only once: copy the prompt now.';
          keyBtn.textContent = 'Create another key';
          loadKeys();
        });
      });
    } }, 'Create API key');

    var keysBox = h('div', { class: 'keys' });
    function loadKeys() {
      return api('GET', '/api-keys').then(function (r) {
        if (!ctx.alive()) return;
        var keys = (r.apiKeys || []).filter(function (k) { return !k.sandboxId; });
        if (!keys.length) { replace(keysBox, null); return; }
        replace(keysBox, h('h2', null, 'Keys'), keys.map(function (k) {
          var rev = h('button', { type: 'button', class: 'small danger', onclick: function () {
            if (rev.textContent !== 'Sure?') { rev.textContent = 'Sure?'; setTimeout(function () { rev.textContent = 'Revoke'; }, 3000); return; }
            action(rev, function () { return api('DELETE', '/api-keys/' + enc(k.id)).then(loadKeys); });
          } }, 'Revoke');
          return h('div', { class: 'k' }, h('span', { class: 'n' }, k.name || '(unnamed)'),
            h('span', { class: 'muted mono' }, (k.keyPrefix || '') + '...' + (k.keyLastFour || '')),
            h('span', { class: 'muted' }, k.lastUsedAt ? ['used ', ago(k.lastUsedAt)] : 'never used'), rev);
        }));
      }).catch(function () { /* keys need a full session; the prompt still works */ });
    }
    loadKeys();

    replace(root,
      h('div', { class: 'play-top' }, createBtn, h('label', { class: 'check muted', title: 'Switch to sandboxes your agent creates' }, follow, 'Follow my agent'), status),
      chips,
      viewer,
      h('section', { class: 'agent' },
        h('h2', null, 'Give it to your agent'),
        h('p', null, 'Create an API key and paste the prompt into Claude Code, Codex, Cursor or any agent. It can then create and use sandboxes on its own.'),
        h('div', { class: 'row' }, keyBtn, keyNote),
        h('div', { class: 'prompt-box' }, h('div', { class: 'head' }, h('span', null, 'Prompt for your agent'), copyBtn), promptPre),
        keysBox));

    load();
    var timer = setInterval(function () { if (!document.hidden) load(); }, 2000);
    cleanups.push(function () { clearInterval(timer); closeSession(); act.detach(); });
    return function () { cleanups.forEach(function (f) { try { f(); } catch (e) { /* ignore */ } }); };
  }

  // ---------- Logs ----------

  function viewLogs(root, ctx) {
    var list = h('tbody');
    api('GET', '/sandboxes').then(function (r) {
      if (!ctx.alive()) return;
      var sbs = r.sandboxes || [];
      if (!sbs.length) { replace(list, h('tr', null, h('td', { colspan: 4, class: 'empty' }, 'No sandboxes yet. Create one in the ', link('/playground', 'Playground'), '.'))); return; }
      replace(list, sbs.map(function (s) {
        return h('tr', { class: 'clickable', onclick: function () { go('/logs/' + enc(s.id)); } },
          h('td', null, h('span', { class: 'row' }, dot(s.state), link('/logs/' + enc(s.id), s.name || s.id))),
          h('td', { class: 'muted' }, s.state || ''),
          h('td', { class: 'muted' }, ago(s.createdAt)),
          h('td', { class: 'muted mono' }, dollars(s.cost)));
      }));
    }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(list, h('tr', null, h('td', { colspan: 4, class: 'empty' }, errMsg(e)))); });
    replace(root, h('h1', null, 'Logs'),
      h('table', null, thead(['Sandbox', 'State', 'Created', 'Cost']), list));
  }

  function viewLog(root, ctx) {
    var id = ctx.params[0];
    var base = '/sandboxes/' + enc(id);
    var cleanups = [];
    var title = h('h1', null, id);
    var cmds = h('div');

    api('GET', base).then(function (r) {
      if (!ctx.alive()) return;
      var s = r.sandbox || {};
      replace(title, s.name || s.id, ' ', h('span', { class: 'muted', style: 'font-size:16px;font-weight:400' }, s.state || ''));
    }).catch(function () { /* the logs below still load */ });

    function output(c, box) {
      var parts = [];
      ['stdout', 'stderr'].forEach(function (stream) {
        if (!(c[stream + 'Bytes'] > 0)) return;
        parts.push(api('GET', base + '/command-history/' + enc(c.commandId) + '/logs' + qs({ stream: stream, limit: 262144 })).then(function (l) {
          return h('pre', { class: stream === 'stderr' ? 'stderr' : '' }, l.data || '');
        }).catch(function (e) { return h('pre', { class: 'stderr' }, errMsg(e)); }));
      });
      if (!parts.length) { replace(box, h('p', { class: 'muted' }, 'No output.')); return; }
      Promise.all(parts).then(function (els) { replace(box, els); });
    }

    function loadCmds() {
      return api('GET', base + '/command-history' + qs({ limit: 100 })).then(function (r) {
        if (!ctx.alive()) return;
        var list = r.commands || [];
        if (!list.length) { replace(cmds, h('p', { class: 'muted' }, 'No commands yet.')); return; }
        replace(cmds, list.map(function (c) {
          var box = h('div', null, h('p', { class: 'muted' }, 'Loading...'));
          var ok = c.status === 'exited' && c.exitCode === 0;
          var d = h('details', { class: 'cmd' },
            h('summary', null, h('span', { class: 'dot ' + (ok ? 'ok' : c.status === 'running' ? 'warn' : 'err') }), h('span', { class: 'c' }, c.command || ''),
              h('span', { class: 'muted mono' }, c.exitCode == null ? c.status : 'exit ' + c.exitCode), h('span', { class: 'muted' }, ago(c.startedAt))),
            box);
          var loaded = false;
          d.addEventListener('toggle', function () { if (d.open && !loaded) { loaded = true; output(c, box); } });
          return d;
        }));
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(cmds, h('p', { class: 'err-text' }, errMsg(e))); });
    }

    var eventsBox = h('div', { class: 'events' });
    var eventsStatus = h('span', { class: 'muted' }, 'connecting');
    cleanups.push(followEvents(base + '/events' + qs({ follow: 1 }), ctx, eventsBox, eventsStatus));

    replace(root,
      h('div', { class: 'row muted', style: 'margin-bottom:8px' }, link('/logs', 'Logs'), '/', mono(id)),
      title,
      h('div', { class: 'row between' }, h('h2', null, 'Commands'), h('button', { class: 'small', type: 'button', onclick: loadCmds }, 'Refresh')),
      cmds,
      h('div', { class: 'row between', style: 'margin-top:32px' }, h('h2', null, 'Events'), eventsStatus),
      eventsBox);
    loadCmds();
    return function () { cleanups.forEach(function (f) { try { f(); } catch (e) { /* ignore */ } }); };
  }

  render();
})();
